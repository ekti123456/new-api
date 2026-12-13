package middleware

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/setting"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/go-redis/redis/v8"
	"github.com/stretchr/testify/require"
)

type admissionBody struct {
	io.ReadCloser
	ready chan struct{}
	once  sync.Once
}

func (b *admissionBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.once.Do(func() { close(b.ready) })
	}
	return n, err
}

type admissionRedisHook struct {
	scripts            atomic.Int32
	cancelAfterAcquire context.CancelFunc
}

func (h *admissionRedisHook) BeforeProcess(ctx context.Context, cmd redis.Cmder) (context.Context, error) {
	if cmd.Name() == "eval" || cmd.Name() == "evalsha" {
		h.scripts.Add(1)
	}
	return ctx, nil
}
func (h *admissionRedisHook) AfterProcess(_ context.Context, cmd redis.Cmder) error {
	if h.cancelAfterAcquire != nil && (cmd.Name() == "eval" || cmd.Name() == "evalsha") && cmd.Err() == nil {
		h.cancelAfterAcquire()
	}
	return nil
}
func (*admissionRedisHook) BeforeProcessPipeline(ctx context.Context, _ []redis.Cmder) (context.Context, error) {
	return ctx, nil
}
func (*admissionRedisHook) AfterProcessPipeline(context.Context, []redis.Cmder) error { return nil }

func TestAdmissionDisconnectsAndRealRedisErrors(t *testing.T) {
	require.NoError(t, i18n.Init())
	s := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: s.Addr()})
	oldRedis, oldClient, oldLimit, oldCooldown := common.RedisEnabled, common.RDB, setting.ModelRequestConcurrencyLimitEnabled, setting.UserConcurrencyCooldownSeconds
	common.RedisEnabled, common.RDB, setting.ModelRequestConcurrencyLimitEnabled, setting.UserConcurrencyCooldownSeconds = true, client, true, 30
	t.Cleanup(func() {
		common.RedisEnabled, common.RDB, setting.ModelRequestConcurrencyLimitEnabled, setting.UserConcurrencyCooldownSeconds = oldRedis, oldClient, oldLimit, oldCooldown
		_ = client.Close()
	})
	t.Setenv("CODEX2API_POLICY_IP_BLOCK_ENABLED", "true")
	hook := &admissionRedisHook{}
	client.AddHook(hook)
	require.NoError(t, client.Ping(t.Context()).Err())

	const chat = "/v1/chat/completions"
	const responses = "/v1/responses"
	newRouter := func(before gin.HandlerFunc) *gin.Engine {
		g := gin.New()
		g.Use(RequestId(), func(c *gin.Context) {
			c.Set("id", 15)
			common.SetContextKey(c, constant.ContextKeyUserConcurrencyLimit, 1)
			defer common.CleanupBodyStorage(c)
			c.Next()
		}, before, ModelRequestConcurrencyLimit())
		for _, path := range []string{chat, responses} {
			g.POST(path, func(c *gin.Context) { c.Status(http.StatusNoContent) })
		}
		return g
	}
	for _, path := range []string{chat, responses} {
		t.Run("interrupted upload "+path, func(t *testing.T) {
			ready := make(chan struct{})
			status := make(chan int, 1)
			g := newRouter(func(c *gin.Context) {
				c.Request.Body = &admissionBody{ReadCloser: c.Request.Body, ready: ready}
				defer func() { status <- c.Writer.Status() }()
				if !enforceCodexPolicyDeviceBlock(c) {
					c.Next()
				}
			})
			server := httptest.NewServer(g)
			defer server.Close()
			pr, pw := io.Pipe()
			defer pw.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "POST", server.URL+path, pr)
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			done := make(chan error, 1)
			go func() {
				resp, err := server.Client().Do(req)
				if resp != nil {
					_ = resp.Body.Close()
				}
				done <- err
			}()
			go func() { _, _ = io.WriteString(pw, `{"model":"test","input":"partial`) }()
			select {
			case <-ready:
			case <-time.After(3 * time.Second):
				t.Fatal("upload never started")
			}
			cancel()
			select {
			case got := <-status:
				require.Equal(t, 499, got)
			case <-time.After(3 * time.Second):
				t.Fatal("aborted upload not released")
			}
			_ = pw.Close()
			require.ErrorIs(t, <-done, context.Canceled)
			require.Zero(t, hook.scripts.Load())
		})
	}
	serve := func(ctx context.Context, body io.Reader) *httptest.ResponseRecorder {
		g := newRouter(func(c *gin.Context) { c.Next() })
		if body == nil {
			body = strings.NewReader(`{"model":"test","messages":[]}`)
		}
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, chat, body)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	require.Equal(t, 499, serve(canceled, nil).Code)
	require.Equal(t, http.StatusRequestTimeout, serve(t.Context(), iotest.ErrReader(os.ErrDeadlineExceeded)).Code)
	require.Equal(t, http.StatusRequestEntityTooLarge, serve(t.Context(), iotest.ErrReader(common.ErrRequestBodyTooLarge)).Code)
	require.Equal(t, http.StatusBadRequest, serve(t.Context(), iotest.ErrReader(io.ErrUnexpectedEOF)).Code)
	require.Zero(t, hook.scripts.Load())

	// Cancellation after the Redis script executed must release both the
	// active slot and the normal post-request cooldown.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hook.cancelAfterAcquire = cancel
	require.Equal(t, 499, serve(ctx, nil).Code)
	hook.cancelAfterAcquire = nil
	require.Positive(t, hook.scripts.Load())
	current, err := GetTotalCurrentConcurrency(t.Context())
	require.NoError(t, err)
	require.Zero(t, current)
	occupied, err := GetUserOccupiedConcurrency(t.Context(), 15)
	require.NoError(t, err)
	require.Zero(t, occupied)
	ok, err := acquireUserConcurrency(t.Context(), 15, 1, "held")
	require.NoError(t, err)
	require.True(t, ok)
	full := serve(t.Context(), nil)
	require.Equal(t, http.StatusTooManyRequests, full.Code)
	require.Equal(t, "1", full.Header().Get("Retry-After"))
	releaseUserConcurrency(15, "held", 0)
	require.NoError(t, client.Close())
	unavailable := serve(t.Context(), nil)
	require.Equal(t, http.StatusServiceUnavailable, unavailable.Code)
	require.NotContains(t, unavailable.Body.String(), "redis:")
}

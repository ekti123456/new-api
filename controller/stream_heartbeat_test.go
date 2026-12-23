package controller

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

type delayedStreamFailure struct{}

func (delayedStreamFailure) RoundTrip(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	time.Sleep(12 * time.Second)
	return &http.Response{Request: req, StatusCode: http.StatusServiceUnavailable, Header: make(http.Header), Body: http.NoBody}, nil
}

func TestDelayedStreamHeadersKeepRetryAvailable(t *testing.T) {
	settings := operation_setting.GetGeneralSetting()
	enabled, interval := settings.PingIntervalEnabled, settings.PingIntervalSeconds
	settings.PingIntervalEnabled, settings.PingIntervalSeconds = true, 10
	t.Cleanup(func() {
		settings.PingIntervalEnabled, settings.PingIntervalSeconds = enabled, interval
	})
	// Use an isolated transport policy, leaving http.DefaultClient untouched.
	policy := dto.ChannelSettings{HTTPProtocol: dto.HTTPProtocolHTTP1}
	client, err := service.GetHttpClientWithProxySettings("", policy)
	require.NoError(t, err)
	previous := client.Transport
	client.Transport = delayedStreamFailure{}
	t.Cleanup(func() { client.Transport = previous })
	for _, format := range []types.RelayFormat{types.RelayFormatOpenAI, types.RelayFormatOpenAIResponses} {
		t.Run(string(format), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				path := "/v1/chat/completions"
				if format == types.RelayFormatOpenAIResponses {
					path = "/v1/responses"
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
				info := &relaycommon.RelayInfo{IsStream: true, RelayFormat: format, ChannelMeta: &relaycommon.ChannelMeta{ChannelSetting: policy}}
				req, err := http.NewRequest(http.MethodPost, "https://upstream.invalid"+path, strings.NewReader("{}"))
				require.NoError(t, err)
				resp, err := channel.DoRequest(c, req, info)
				require.NoError(t, err)
				defer resp.Body.Close()
				assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
				assert.False(t, c.Writer.Written())
				assert.Empty(t, rec.Body.String())
				failure := types.NewErrorWithStatusCode(errors.New("temporarily unavailable"), types.ErrorCodeBadResponseStatusCode, resp.StatusCode)
				assert.True(t, shouldRetry(c, failure, 1))
				_, err = io.WriteString(c.Writer, "data: first\n\n")
				require.NoError(t, err)
				assert.False(t, shouldRetry(c, failure, 1), "never replay visible output")
			})
		})
	}
}

func TestEmptyChatStreamAttempt(t *testing.T) {
	t.Run("retry uses successful receipt and turn only", func(t *testing.T) {
		checkEmptyChatStream(t, 1)
	})
	t.Run("final failure discards stale turn", func(t *testing.T) {
		checkEmptyChatStream(t, 0)
	})
}

func checkEmptyChatStream(t *testing.T, retryBudget int) {
	t.Helper()
	f := newResponsesWSBillingTest(t, `tier("base", p * 2)`, nil)
	retries := common.RetryTimes
	common.RetryTimes = retryBudget
	t.Cleanup(func() { common.RetryTimes = retries })
	var attempts atomic.Int32
	f.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		if attempts.Add(1) == 1 {
			w.Header().Set("OpenAI-Model", "failed-model")
			w.Header().Set("X-Codex-Turn-State", "failed-turn")
			w.Header().Set("X-Models-Etag", "failed-version")
			_, _ = io.WriteString(w, ": keepalive\n\n")
			return
		}
		w.Header().Set("OpenAI-Model", "successful-model")
		w.Header().Set("X-Codex-Turn-State", "successful-turn")
		const final = `{"id":"success","choices":[{"index":0,"delta":{"content":"recovered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":5,"total_tokens":105,"prompt_tokens_details":{"cached_tokens":90}}}`
		_, _ = io.WriteString(w, "data: "+final+"\n\ndata: [DONE]\n\n")
	}
	engine := gin.New()
	engine.POST("/v1/chat/completions", middleware.RequestId(), middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		Relay(c, types.RelayFormatOpenAI)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"ws-billing","messages":[{"role":"user","content":"test"}],"stream":true,"stream_options":{"include_usage":true}}`))
	req.Header.Set("Authorization", "Bearer sk-"+f.token.Key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	response := rec.Result()
	defer response.Body.Close()
	if retryBudget == 0 {
		require.EqualValues(t, 1, attempts.Load())
		assert.Equal(t, http.StatusBadGateway, response.StatusCode)
		assert.Contains(t, response.Header.Get("Content-Type"), "application/json")
		assert.Empty(t, response.Header.Values("X-Codex-Turn-State"))
		assert.Empty(t, response.Header.Values("OpenAI-Model"))
		assert.Empty(t, response.Header.Values("X-Models-Etag"))
		return
	}
	require.Equal(t, http.StatusOK, response.StatusCode)
	require.EqualValues(t, 2, attempts.Load())
	assert.Equal(t, []string{"successful-model"}, response.Header.Values("OpenAI-Model"))
	assert.Equal(t, []string{"successful-turn"}, response.Header.Values("X-Codex-Turn-State"))
	assert.Empty(t, response.Header.Values("X-Models-Etag"))
	assert.Equal(t, 1, strings.Count(rec.Body.String(), "recovered"))
	assert.Equal(t, 1, strings.Count(rec.Body.String(), "[DONE]"))
	assert.Contains(t, rec.Body.String(), `"cached_tokens":90`)
	entry := assertResponsesWSAccounting(t, f, []int{100})[0]
	assert.Equal(t, 100, entry.PromptTokens)
	assert.Equal(t, 5, entry.CompletionTokens)
	assert.EqualValues(t, 90, gjson.Get(entry.Other, "cache_tokens").Int())
	assert.False(t, gjson.Get(entry.Other, "usage_pending_review").Bool())
}

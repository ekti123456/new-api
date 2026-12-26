package middleware

import (
	"errors"
	"io"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

var errResponsesUploadTimeout = errors.New("responses upload deadline reached")

func uploadSeconds(key string) time.Duration {
	seconds := common.GetEnvOrDefault(key, 0)
	if seconds <= 0 || int64(seconds) > math.MaxInt64/int64(time.Second) {
		return 0
	}
	return time.Duration(seconds) * time.Second
}

// ResponsesUploadTimeout is opt-in. Leave room at the outer proxy for
// the 408 and its body to reach the client. Both settings are in seconds.
func ResponsesUploadTimeout() gin.HandlerFunc {
	timeout := uploadSeconds("RESPONSES_UPLOAD_TIMEOUT")
	grace := uploadSeconds("RESPONSES_UPLOAD_GRACE")
	return func(c *gin.Context) {
		if timeout <= 0 || c.Request.Method != http.MethodPost || c.FullPath() != "/v1/responses" ||
			c.Request.Body == nil || c.Request.Body == http.NoBody {
			c.Next()
			return
		}
		body := &responsesUploadBody{
			ReadCloser:  c.Request.Body,
			timeout:     timeout,
			grace:       grace,
			setDeadline: http.NewResponseController(c.Writer).SetReadDeadline,
		}
		c.Request.Body = body
		defer body.clear()
		c.Next()
	}
}

// Count raw bytes before decompression, without holding the request or a
// pooled gin.Context. Close may run concurrently with a blocked Read.
type responsesUploadBody struct {
	io.ReadCloser
	timeout, grace  time.Duration
	mu              sync.Mutex
	setDeadline     func(time.Time) error
	deadline, limit time.Time
	progress        int
}

func (b *responsesUploadBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.setDeadline != nil && b.deadline.IsZero() {
		d := time.Now().Add(b.timeout)
		if err := b.setDeadline(d); err != nil {
			// A response writer without deadline support keeps its original behavior.
			b.setDeadline = nil
		} else {
			b.deadline = d
			b.limit = d.Add(b.grace)
		}
	}
	b.mu.Unlock()

	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		b.clear()
	} else if err != nil && common.IsRequestBodyTimeout(err) {
		b.mu.Lock()
		if b.setDeadline != nil && !time.Now().Before(b.deadline) {
			err = errors.Join(errResponsesUploadTimeout, err)
		}
		b.mu.Unlock()
	} else if err == nil && n > 0 && b.grace > 0 {
		b.extend(time.Now(), n)
	}
	return n, err
}

// Grant at most five seconds at a time, only after another KiB has arrived
// near the deadline. A few bytes, an idle socket, or a late read cannot
// buy the entire grace period or revive an expired request.
func (b *responsesUploadBody) extend(now time.Time, n int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	window := min(5*time.Second, b.timeout/2)
	if b.setDeadline == nil || !b.deadline.Before(b.limit) || !now.Before(b.deadline) ||
		now.Before(b.deadline.Add(-window)) {
		return
	}
	b.progress += n
	next := now.Add(window)
	if next.After(b.limit) {
		next = b.limit
	}
	if b.progress < 1024 || (next.Before(b.limit) && next.Sub(b.deadline) < window/4) {
		return
	}
	if err := b.setDeadline(next); err == nil {
		b.deadline = next
		b.progress = 0
	}
}

func (b *responsesUploadBody) clear() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.setDeadline != nil && !b.deadline.IsZero() {
		_ = b.setDeadline(time.Time{})
	}
	b.setDeadline = nil
}

func (b *responsesUploadBody) Close() error {
	// net/http may drain a partial HTTP/1 body in Close. Keep the read
	// deadline armed until then, and never apply it to the subsequent stream.
	err := b.ReadCloser.Close()
	b.clear()
	return err
}

func abortResponsesUploadTimeout(c *gin.Context) {
	if c.Request.ProtoMajor == 1 {
		c.Header("Connection", "close")
	}
	abortWithOpenAiMessage(c, http.StatusRequestTimeout,
		common.TranslateMessage(c, i18n.MsgResponsesUploadTimeout),
		types.ErrorCode("request_timeout"))
}

package common

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	requestBodyReadErrorKey = "request_body_read_error"
	slowBodyRead            = 30 * time.Second
)

// RequestBodyReadError retains the first failure when more than one middleware
// looks up the model. The original body is already closed at that point.
func RequestBodyReadError(c *gin.Context) error {
	value, _ := c.Get(requestBodyReadErrorKey)
	err, _ := value.(error)
	return err
}

func IsRequestBodyTimeout(err error) bool {
	var timeout net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout())
}

func bodyReadOutcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return "complete"
	case IsRequestBodyTooLargeError(err):
		return "too_large"
	case IsRequestBodyTimeout(err), errors.Is(ctx.Err(), context.DeadlineExceeded):
		// A server read deadline can cancel the HTTP context as well.
		return "timeout"
	case errors.Is(err, context.Canceled), errors.Is(ctx.Err(), context.Canceled):
		return "client_gone"
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "unexpected_eof"
	default:
		return "read_error"
	}
}

// Only retain counters and an internally generated ID. The slow-read timer
// never holds the body, a header, a URL or a pooled gin.Context.
type bodyReadProgress struct {
	requestID   string
	expected    int64
	start       time.Time
	mu          sync.Mutex
	first, last time.Time
	received    int64
	done        bool
}

func (p *bodyReadProgress) Write(b []byte) (int, error) {
	if len(b) > 0 {
		p.mu.Lock()
		p.last = time.Now()
		if p.received == 0 {
			p.first = p.last
		}
		p.received += int64(len(b))
		p.mu.Unlock()
	}
	return len(b), nil
}

func (p *bodyReadProgress) report(outcome string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return
	}
	p.done = outcome != "reading"
	now := time.Now()
	if outcome == "complete" && now.Sub(p.start) < slowBodyRead {
		return
	}
	firstMS, idle := int64(-1), now.Sub(p.start)
	if p.received > 0 {
		firstMS, idle = p.first.Sub(p.start).Milliseconds(), now.Sub(p.last)
	}
	SysLog(fmt.Sprintf("request_body_read request_id=%q outcome=%s bytes_read=%d content_length=%d elapsed_ms=%d first_byte_ms=%d idle_ms=%d",
		p.requestID, outcome, p.received, p.expected, now.Sub(p.start).Milliseconds(), firstMS, idle.Milliseconds()))
}

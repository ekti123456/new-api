package common

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBodyReadProgressPreservesFailuresAndExcludesPayload(t *testing.T) {
	var logs bytes.Buffer
	LogWriterMu.Lock()
	original := gin.DefaultWriter
	gin.DefaultWriter = &logs
	LogWriterMu.Unlock()
	t.Cleanup(func() {
		LogWriterMu.Lock()
		gin.DefaultWriter = original
		LogWriterMu.Unlock()
	})
	for _, tc := range []struct {
		cause   error
		outcome string
		cancel  bool
	}{
		{os.ErrDeadlineExceeded, "timeout", true},
		{context.DeadlineExceeded, "timeout", false},
		{io.ErrUnexpectedEOF, "unexpected_eof", false},
		{io.ErrUnexpectedEOF, "client_gone", true},
		{ErrRequestBodyTooLarge, "too_large", false},
		{errors.New("sensitive raw error"), "read_error", false},
	} {
		t.Run(tc.outcome, func(t *testing.T) {
			logs.Reset()
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Set(RequestIdKey, "body-fixture")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			reader := io.MultiReader(strings.NewReader("private-text"), iotest.ErrReader(tc.cause))
			c.Request = httptest.NewRequestWithContext(ctx, "POST", "/v1/responses?token=secret", reader)
			c.Request.Header.Set("Authorization", "private-header")
			c.Request.ContentLength = 512
			for i := 0; i < 2; i++ {
				_, err := GetBodyStorage(c)
				require.ErrorIs(t, err, tc.cause)
				require.ErrorIs(t, RequestBodyReadError(c), tc.cause)
			}
			message := logs.String()
			assert.Equal(t, 1, strings.Count(message, "request_body_read"))
			for _, field := range []string{"body-fixture", "outcome=" + tc.outcome, "bytes_read=12", "content_length=512", "elapsed_ms=", "first_byte_ms=", "idle_ms="} {
				assert.Contains(t, message, field)
			}
			for _, field := range []string{"private-text", "private-header", "sensitive raw error", "secret"} {
				assert.NotContains(t, message, field)
			}
		})
	}
	logs.Reset()
	p := &bodyReadProgress{start: time.Now().Add(-slowBodyRead), expected: -1}
	p.report("reading")
	_, err := p.Write([]byte("private"))
	require.NoError(t, err)
	p.report("complete")
	p.report("reading")
	assert.Equal(t, 2, strings.Count(logs.String(), "request_body_read"))
	assert.Contains(t, logs.String(), "bytes_read=0 content_length=-1")
	assert.Contains(t, logs.String(), "first_byte_ms=-1")
	assert.Contains(t, logs.String(), "outcome=complete bytes_read=7")
	assert.NotContains(t, logs.String(), "private")
}

func TestFastRequestBodyRemainsReusable(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader("example"))
	defer CleanupBodyStorage(c)
	for i := 0; i < 2; i++ {
		s, err := GetBodyStorage(c)
		require.NoError(t, err)
		data, err := io.ReadAll(s)
		require.NoError(t, err)
		assert.Equal(t, "example", string(data))
		assert.NoError(t, RequestBodyReadError(c))
	}
}

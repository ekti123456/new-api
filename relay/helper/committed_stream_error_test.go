package helper

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommittedStreamErrorUsesClientProtocol(t *testing.T) {
	failure := types.WithOpenAIError(types.OpenAIError{Code: "upstream_stream_break", Message: "Backend disconnected"}, http.StatusBadGateway)
	for _, format := range []types.RelayFormat{types.RelayFormatOpenAI, types.RelayFormatOpenAIResponses, types.RelayFormatClaude, types.RelayFormatGemini} {
		t.Run(string(format), func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			SetEventStreamHeaders(c)
			require.NoError(t, StringData(c, `{"progress":true}`))
			recorder.Body.Reset()
			require.NoError(t, WriteCommittedStreamError(c, format, failure))
			var message map[string]any
			var events []string
			for _, line := range strings.Split(recorder.Body.String(), "\n") {
				switch {
				case line == "":
				case strings.HasPrefix(line, "event: "):
					events = append(events, strings.TrimPrefix(line, "event: "))
				case strings.HasPrefix(line, "data: "):
					require.Nil(t, message, "exactly one failure frame")
					require.NoError(t, common.UnmarshalJsonStr(strings.TrimPrefix(line, "data: "), &message))
				default:
					t.Fatalf("unexpected SSE line %q", line)
				}
			}
			require.NotNil(t, message)
			switch format {
			case types.RelayFormatOpenAIResponses:
				assert.Equal(t, []string{"response.failed"}, events)
				assert.Equal(t, "response.failed", message["type"])
				response := message["response"].(map[string]any)
				assert.Equal(t, "failed", response["status"])
				assert.Equal(t, "upstream_stream_break", response["error"].(map[string]any)["code"])
			case types.RelayFormatClaude:
				assert.Equal(t, []string{"error"}, events)
				assert.Equal(t, "error", message["type"])
				assert.Equal(t, "Backend disconnected", message["error"].(map[string]any)["message"])
			case types.RelayFormatGemini:
				assert.Empty(t, events)
				assert.Equal(t, float64(http.StatusBadGateway), message["error"].(map[string]any)["code"])
			default:
				assert.Empty(t, events)
				assert.Equal(t, "upstream_stream_break", message["error"].(map[string]any)["code"])
			}
			recorder.Body.Reset()
			ctx, cancel := context.WithCancel(c.Request.Context())
			cancel()
			c.Request = c.Request.WithContext(ctx)
			require.NoError(t, WriteCommittedStreamError(c, format, failure))
			assert.Empty(t, recorder.Body.String())
		})
	}
}

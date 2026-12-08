package controller

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exercise conversion through the public controller: a handler-level error
// must not be followed by another upstream attempt or by non-SSE JSON.
func TestChatViaResponsesReportsFailureOnceAfterReasoning(t *testing.T) {
	const failed = `{"type":"response.failed","response":{"status":"failed","error":{"type":"upstream_error","code":"stream_failure","message":"upstream interrupted"}}}`
	t.Run("explicit failure refunds reservation", func(t *testing.T) {
		checkChatViaResponsesInterruptedBilling(t, failed, "stream_failure", nil)
	})
	t.Run("EOF settles delivered reasoning", func(t *testing.T) {
		checkChatViaResponsesInterruptedBilling(t, "", "upstream_stream_break", []int{service.EstimateTokenByModel("gpt-4o", "Thinking")})
	})
}

func checkChatViaResponsesInterruptedBilling(t *testing.T, terminal, code string, quotas []int) {
	t.Helper()
	const progress = `{"type":"response.reasoning_summary_text.delta","delta":"Thinking"}`
	fixture := newResponsesWSBillingTest(t, `tier("base", c * 2)`, nil)
	policy := &model_setting.GetGlobalSettings().ChatCompletionsToResponsesPolicy
	oldPolicy, oldRetries := *policy, common.RetryTimes
	*policy = model_setting.ChatCompletionsToResponsesPolicy{Enabled: true, AllChannels: true, ModelPatterns: []string{"^ws-billing$"}}
	common.RetryTimes = 1
	t.Cleanup(func() { *policy, common.RetryTimes = oldPolicy, oldRetries })

	var calls atomic.Int32
	fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, "/v1/responses", r.URL.Path)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", progress)
		w.(http.Flusher).Flush()
		if terminal != "" {
			fmt.Fprintf(w, "data: %s\n\n", terminal)
		}
	}
	engine := gin.New()
	engine.POST("/v1/chat/completions", middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		Relay(c, types.RelayFormatOpenAI)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
		`{"model":"ws-billing","messages":[{"role":"user","content":"test"}],"stream":true}`))
	req.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	engine.ServeHTTP(rec, req)
	resp := rec.Result()
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	require.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")
	var errorsSeen int
	var reasoningSeen bool
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		require.True(t, strings.HasPrefix(line, "data:"), "unexpected bytes outside SSE: %s", line)
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			require.Equal(t, 1, errorsSeen, "stream closed before reporting its error")
			continue
		}
		var chunk struct {
			Error *struct {
				Code string `json:"code"`
			} `json:"error"`
			Choices []struct {
				Delta struct {
					Reasoning string `json:"reasoning_content"`
				} `json:"delta"`
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
		}
		require.NoError(t, common.UnmarshalJsonStr(data, &chunk))
		if chunk.Error != nil {
			require.True(t, reasoningSeen)
			assert.Equal(t, code, chunk.Error.Code)
			errorsSeen++
		}
		for _, choice := range chunk.Choices {
			assert.Nil(t, choice.FinishReason, "failed stream included a successful finish")
			if choice.Delta.Reasoning == "Thinking" {
				reasoningSeen = true
			}
		}
	}
	assert.Equal(t, int32(1), calls.Load())
	assert.Equal(t, 1, errorsSeen)
	assertResponsesWSAccounting(t, fixture, quotas)
}

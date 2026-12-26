package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type responsesDeliveryBody struct {
	io.ReadCloser
	closed chan struct{}
	once   sync.Once
}

func TestResponsesKeepaliveTimeoutPreservesDeliveryAndUsage(t *testing.T) {
	previous := constant.StreamingTimeout
	constant.StreamingTimeout = 300
	t.Cleanup(func() { constant.StreamingTimeout = previous })
	for _, tc := range []struct {
		name, first string
	}{
		{"uncommitted", ""},
		{"after reasoning", `{"type":"response.reasoning_summary_text.delta","delta":"thinking"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, rec, resp, info := newResponsesChatTestContext(t, "", true)
				reader, upstream := io.Pipe()
				defer upstream.Close()
				resp.Body = reader
				info.SetEstimatePromptTokens(42_000)
				go func() {
					if tc.first != "" {
						_, err := io.WriteString(upstream, "data: "+tc.first+"\n\n")
						if !assert.NoError(t, err) {
							return
						}
					}
					time.Sleep(4 * time.Minute)
					_, err := io.WriteString(upstream, ": keepalive\n\n")
					assert.NoError(t, err)
				}()
				start := time.Now()
				usage, apiErr := OaiResponsesStreamHandler(c, info, resp)
				require.Equal(t, 5*time.Minute, time.Since(start))
				require.Equal(t, relaycommon.StreamEndReasonTimeout, info.StreamStatus.EndReason)
				if tc.first == "" {
					require.NotNil(t, apiErr)
					assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode)
					assert.False(t, c.Writer.Written())
					assert.Nil(t, usage)
					return
				}
				require.Nil(t, apiErr)
				assert.Contains(t, rec.Body.String(), "thinking")
				assert.Contains(t, rec.Body.String(), "response.failed")
				assert.Contains(t, rec.Body.String(), "upstream_stream_break")
				assert.NotContains(t, rec.Body.String(), "response.completed")
				require.NotNil(t, usage)
				assert.Zero(t, usage.TotalTokens)
				assert.True(t, info.UsagePendingReview)
			})
		})
	}
}

func TestAgentTaskUnavailableMarksStreamErrorWithoutEstimatingTokens(t *testing.T) {
	originalTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = originalTimeout })
	service.InitTokenEncoders()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
	info := &relaycommon.RelayInfo{IsStream: true, DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-6.3-astra"}}
	info.SetEstimatePromptTokens(12000)
	const terminal = `{"type":"response.incomplete","response":{"id":"resp_agent","status":"incomplete","incomplete_details":{"reason":"agent_task_unavailable"},"usage":{"input_tokens":0,"output_tokens":0,"total_tokens":0}}}`
	body := "data: " + `{"type":"response.created","response":{"id":"resp_agent"}}` + "\n\ndata: " + `{"type":"response.output_text.delta","delta":"Task unavailable"}` + "\n\ndata: " + terminal + "\n\n"
	usage, apiErr := OaiResponsesStreamHandler(ctx, info, &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))})
	require.Nil(t, apiErr)
	require.NotNil(t, usage)
	assert.Zero(t, usage.TotalTokens)
	assert.False(t, info.UsagePendingReview)
	assert.Contains(t, w.Body.String(), "agent_task_unavailable")
	other := service.GenerateTextOtherInfo(ctx, info, 1, 1, 1, 0, 1, 0, 1)
	status := other["stream_status"].(map[string]any)
	delivery := status["delivery"].(relaycommon.StreamDeliveryStatus)
	assert.Equal(t, "error", status["status"])
	assert.Equal(t, "agent_task_unavailable", delivery.IncompleteReason)
	assert.Equal(t, "flushed", delivery.TerminalWrite)
	assert.Equal(t, "upstream", delivery.UsageSource)
}

func TestResponsesTerminalUsageSourceAndExplicitZero(test *testing.T) {
	service.InitTokenEncoders()
	gin.SetMode(gin.TestMode)
	originalTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	test.Cleanup(func() { constant.StreamingTimeout = originalTimeout })
	for _, scenario := range []struct {
		name       string
		usageJSON  string
		wantSource string
		wantTotal  int
	}{
		{name: "explicit zero is authoritative", usageJSON: `{"input_tokens":0,"output_tokens":0,"total_tokens":0}`, wantSource: "upstream", wantTotal: 0},
		{name: "incomplete usage is retained", usageJSON: `{"input_tokens":11,"output_tokens":7,"total_tokens":18}`, wantSource: "upstream", wantTotal: 18},
		{name: "incomplete with no receipt stays pending", usageJSON: `null`, wantSource: "missing", wantTotal: 0},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			body := "data: " + `{"type":"response.output_text.delta","delta":"hello"}` + "\n\n" +
				"data: " + `{"type":"response.incomplete","response":{"status":"incomplete","usage":` + scenario.usageJSON + `}}` + "\n\n"
			ginContext, _ := gin.CreateTestContext(httptest.NewRecorder())
			ginContext.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			info := &relaycommon.RelayInfo{OriginModelName: "gpt-5.6-sol", DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-5.6-sol"}}
			usage, apiErr := OaiResponsesStreamHandler(ginContext, info, &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))})
			require.Nil(test, apiErr)
			require.NotNil(test, usage)
			assert.Equal(test, scenario.wantTotal, usage.TotalTokens)
			assert.Equal(test, scenario.wantSource == "missing", info.UsagePendingReview)
			assert.Equal(test, scenario.wantSource, info.StreamStatus.DeliverySnapshot().UsageSource)
		})
	}
}

func TestResponsesTerminalSuccessfulOmissionStillUsesCompatibilityEstimate(t *testing.T) {
	service.InitTokenEncoders()
	originalTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = originalTimeout })
	for _, kind := range []string{"response.completed", "response.done"} {
		body := "data: " + `{"type":"response.output_text.delta","delta":"normal completion"}` + "\n\n" +
			"data: " + `{"type":"` + kind + `","response":{"status":"completed"}}` + "\n\n"
		c, _, resp, info := newResponsesChatTestContext(t, body, true)
		info.SetEstimatePromptTokens(321)
		usage, failure := OaiResponsesStreamHandler(c, info, resp)
		require.Nil(t, failure)
		require.NotNil(t, usage)
		assert.Equal(t, 321, usage.PromptTokens)
		assert.Positive(t, usage.CompletionTokens)
		assert.False(t, info.UsagePendingReview)
		assert.Equal(t, "estimated", info.StreamStatus.DeliverySnapshot().UsageSource)
	}
}

func (body *responsesDeliveryBody) Close() error {
	closeErr := body.ReadCloser.Close()
	body.once.Do(func() { close(body.closed) })
	return closeErr
}

type responsesCancelAfterFlushWriter struct {
	gin.ResponseWriter
	cancel         context.CancelFunc
	upstreamClosed <-chan struct{}
}

func (writer *responsesCancelAfterFlushWriter) Flush() {
	writer.ResponseWriter.Flush()
	writer.cancel()
	<-writer.upstreamClosed
}

func TestResponsesTerminalFlushBeforeCancellationPreservesUsageAndCompletion(test *testing.T) {
	gin.SetMode(gin.TestMode)
	originalTimeout := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	test.Cleanup(func() { constant.StreamingTimeout = originalTimeout })
	for _, status := range []string{"completed", "done", "incomplete"} {
		test.Run(status, func(test *testing.T) {
			reader, pipeWriter := io.Pipe()
			body := &responsesDeliveryBody{ReadCloser: reader, closed: make(chan struct{})}
			test.Cleanup(func() { _ = body.Close(); _ = pipeWriter.Close() })
			recorder := httptest.NewRecorder()
			ginContext, _ := gin.CreateTestContext(recorder)
			requestContext, cancel := context.WithCancel(context.Background())
			test.Cleanup(cancel)
			ginContext.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil).WithContext(requestContext)
			ginContext.Writer = &responsesCancelAfterFlushWriter{ResponseWriter: ginContext.Writer, cancel: cancel, upstreamClosed: body.closed}
			info := &relaycommon.RelayInfo{OriginModelName: "gpt-5.6-sol", DisablePing: true, ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-5.6-sol"}}
			response := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: body}
			finished := make(chan struct{})
			var usage *dto.Usage
			var apiErrorPresent bool
			go func() {
				handlerUsage, apiError := OaiResponsesStreamHandler(ginContext, info, response)
				usage, apiErrorPresent = handlerUsage, apiError != nil
				close(finished)
			}()
			eventType := "response." + status
			responseStatus := status
			if status == "done" {
				responseStatus = "completed"
			}
			_, writeErr := io.WriteString(pipeWriter, `data: {"type":"`+eventType+`","response":{"status":"`+responseStatus+`","incomplete_details":{"reason":"max_output_tokens"},"output":[],"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18,"input_tokens_details":{"cached_tokens":5}}}}`+"\n\n")
			require.NoError(test, writeErr)
			select {
			case <-finished:
			case <-time.After(3 * time.Second):
				test.Fatal("handler did not finish after downstream cancellation")
			}
			require.False(test, apiErrorPresent)
			require.NotNil(test, usage)
			assert.Equal(test, 11, usage.PromptTokens)
			assert.Equal(test, 7, usage.CompletionTokens)
			assert.Equal(test, 5, usage.PromptTokensDetails.CachedTokens)
			expectedEvent := "response." + responseStatus
			assert.Contains(test, recorder.Body.String(), `"type":"`+expectedEvent+`"`)
			require.NotNil(test, info.StreamStatus)
			assert.Equal(test, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
			assert.False(test, info.StreamStatus.HasErrors())
			delivery := info.StreamStatus.DeliverySnapshot()
			assert.Equal(test, expectedEvent, delivery.TerminalEvent)
			assert.Equal(test, responseStatus, delivery.ResponseStatus)
			assert.Equal(test, "flushed", delivery.TerminalWrite)
			assert.Equal(test, "upstream", delivery.UsageSource)
			assert.Positive(test, delivery.ClientCanceledAt)
		})
	}
}

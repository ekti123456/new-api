package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResetStatusCode(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name             string
		statusCode       int
		statusCodeConfig string
		expectedCode     int
	}{
		{
			name:             "map string value",
			statusCode:       429,
			statusCodeConfig: `{"429":"503"}`,
			expectedCode:     503,
		},
		{
			name:             "map int value",
			statusCode:       429,
			statusCodeConfig: `{"429":503}`,
			expectedCode:     503,
		},
		{
			name:             "skip invalid string value",
			statusCode:       429,
			statusCodeConfig: `{"429":"bad-code"}`,
			expectedCode:     429,
		},
		{
			name:             "skip status code 200",
			statusCode:       200,
			statusCodeConfig: `{"200":503}`,
			expectedCode:     200,
		},
	}

	for _, tc := range testCases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			newAPIError := &types.NewAPIError{
				StatusCode: tc.statusCode,
			}
			ResetStatusCode(newAPIError, tc.statusCodeConfig)
			require.Equal(t, tc.expectedCode, newAPIError.StatusCode)
		})
	}
}

func TestRelayErrorHandlerTruncatesInvalidJSONBodyInLog(t *testing.T) {
	withDebugEnabled(t, false)

	body := strings.Repeat("b", common.LocalLogContentLimit+256)
	var logBuffer bytes.Buffer

	common.LogWriterMu.Lock()
	oldWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = oldWriter
		common.LogWriterMu.Unlock()
	})

	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, "bad response status code 500", newAPIError.Error())
	require.Contains(t, logBuffer.String(), "[truncated")
	require.Contains(t, logBuffer.String(), fmt.Sprintf("original_length=%d", len(body)))
	require.NotContains(t, logBuffer.String(), strings.Repeat("b", common.LocalLogContentLimit+1))
}

func TestRelayErrorHandlerKeepsStructuredErrorMessage(t *testing.T) {
	message := strings.Repeat("c", common.LocalLogContentLimit+256)
	body := `{"message":"` + message + `"}`
	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, message, newAPIError.Error())
}

func TestRelayErrorHandlerKeepsOpenAIErrorMessage(t *testing.T) {
	message := strings.Repeat("d", common.LocalLogContentLimit+256)
	body := `{"error":{"message":"` + message + `","type":"server_error","code":"server_error"}}`
	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, message, newAPIError.Error())
}

func TestRelayErrorHandlerSkipsRetryForFullCodex2APISessionWindow(t *testing.T) {
	const message = "当前时间内创建窗口已达到上限，请复用已有会话。最近一个窗口预计于 2026-09-06 12:01:30 UTC 恢复（约 1 分 30 秒后）"
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Header: http.Header{
			"X-Codex2api-Session-Limit":          []string{"3"},
			"X-Codex2api-Session-Used":           []string{"3"},
			"X-Codex2api-Session-Window-Seconds": []string{"4800"},
		},
		Body: io.NopCloser(strings.NewReader(`{"error":{"message":"` + message + `","type":"invalid_request_error","code":"session_creation_limit_exceeded"}}`)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, http.StatusBadRequest, newAPIError.StatusCode)
	require.Equal(t, message, newAPIError.Error())
	require.Equal(t, types.ErrorCode("session_creation_limit_exceeded"), newAPIError.GetErrorCode())
	require.True(t, types.IsSkipRetryError(newAPIError))
}

func TestRelayErrorHandlerStopsUnassociatedBackgroundRequests(test *testing.T) {
	for _, code := range []string{"codex_background_root_unavailable", "codex_root_account_wait_timeout"} {
		response := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"主会话不可用，未选择其他账号","type":"invalid_request_error","code":"` + code + `"}}`))}
		result := RelayErrorHandler(test.Context(), response, false)
		require.Equal(test, http.StatusBadRequest, result.StatusCode)
		require.Equal(test, types.ErrorCode(code), result.GetErrorCode())
		require.True(test, types.IsSkipRetryError(result))
		require.Equal(test, "主会话不可用，未选择其他账号", result.Error())
	}
}

func TestRelayErrorHandlerDoesNotTrustSessionLimitCodeWithoutFullWindowHeaders(t *testing.T) {
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited","type":"invalid_request_error","code":"session_creation_limit_exceeded"}}`)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, http.StatusTooManyRequests, newAPIError.StatusCode)
	require.False(t, types.IsSkipRetryError(newAPIError))
}

func TestRelayErrorHandlerKeepsAccountSessionCapacityMessage(t *testing.T) {
	const message = "上游账号的模型活跃会话容量已满，请使用其他模型，或者扩容窗口"
	resp := &http.Response{
		StatusCode: http.StatusTooManyRequests,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"` + message + `","type":"invalid_request_error","code":"account_session_capacity_exceeded"}}`)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.Equal(t, http.StatusBadRequest, newAPIError.StatusCode)
	require.Equal(t, message, newAPIError.Error())
	require.Equal(t, types.ErrorCode("account_session_capacity_exceeded"), newAPIError.GetErrorCode())
	require.True(t, types.IsSkipRetryError(newAPIError))
}

func TestRelayErrorHandlerKeepsSessionModelUnavailableMessage(test *testing.T) {
	const message = "当前对话无法继续使用 gpt-6-astra。可尝试切换至 gpt-5.6-sol 继续当前任务；如需使用 gpt-6-astra，请新建对话后重试。"
	response := &http.Response{
		StatusCode: http.StatusBadRequest,
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"` + message + `","type":"invalid_request_error","code":"session_model_unavailable"}}`)),
	}
	requestError := RelayErrorHandler(test.Context(), response, false)
	require.NotNil(test, requestError)
	require.Equal(test, http.StatusBadRequest, requestError.StatusCode)
	require.Equal(test, message, requestError.Error())
	require.Equal(test, types.ErrorCode("session_model_unavailable"), requestError.GetErrorCode())
	require.True(test, types.IsSkipRetryError(requestError))
}

func TestCodexSessionOwnerConflictPreservesOnlyTerminalStatus(t *testing.T) {
	for _, tc := range []struct {
		code         string
		status, want int
		stop         bool
	}{
		{"codex_session_continuity_owner_conflict", 400, 400, true},
		{"codex_session_failover_context_required", 400, 400, true},
		{"session_creation_limit_exceeded", 400, 400, true},
		{"account_session_capacity_exceeded", 400, 400, true},
		{"native_compaction_required", 400, 400, true},
		{"codex_session_failover_context_required", 503, 503, false},
		{"session_creation_limit_exceeded", 503, 503, false},
		{"codex_session_continuity_ownership_unavailable", 503, 503, false},
		{"codex_session_continuity_owner_conflict", 503, 503, false},
		{"invalid_request", 400, 503, false},
	} {
		t.Run(fmt.Sprintf("%s_%d", tc.code, tc.status), func(t *testing.T) {
			body, err := common.Marshal(gin.H{"error": gin.H{"message": "test", "code": tc.code, "type": "invalid_request_error"}})
			require.NoError(t, err)
			resp := &http.Response{StatusCode: tc.status, Body: io.NopCloser(bytes.NewReader(body))}
			failure := RelayErrorHandler(t.Context(), resp, false)
			require.NotNil(t, failure)
			assert.Equal(t, tc.stop, types.IsSkipRetryError(failure))
			ResetStatusCode(failure, `{"400":"503"}`)
			assert.Equal(t, tc.want, failure.StatusCode)
			c, _ := gin.CreateTestContext(nil)
			assert.Equal(t, !tc.stop, ShouldRetryRelayError(c, failure, 2))
		})
	}
}

func TestNativeCompactionRejectionCannotBecomeRetryableServerError(t *testing.T) {
	const message = "当前压缩请求不兼容，请联系管理员调整账号压缩设置。"
	response := &http.Response{StatusCode: http.StatusBadRequest, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"` + message + `","type":"invalid_request_error","code":"native_compaction_required"}}`))}
	failure := RelayErrorHandler(t.Context(), response, false)
	require.Equal(t, message, failure.Error())
	require.Equal(t, types.ErrorCode("native_compaction_required"), failure.GetErrorCode())
	require.True(t, types.IsSkipRetryError(failure))
	ResetStatusCode(failure, `{"400":"500"}`)
	require.Equal(t, http.StatusBadRequest, failure.StatusCode)
}

func TestRelayErrorHandlerKeepsInvalidJSONBodyInDebugLog(t *testing.T) {
	withDebugEnabled(t, true)

	body := strings.Repeat("e", common.LocalLogContentLimit+256)
	var logBuffer bytes.Buffer

	common.LogWriterMu.Lock()
	oldWriter := gin.DefaultErrorWriter
	gin.DefaultErrorWriter = &logBuffer
	common.LogWriterMu.Unlock()
	t.Cleanup(func() {
		common.LogWriterMu.Lock()
		gin.DefaultErrorWriter = oldWriter
		common.LogWriterMu.Unlock()
	})

	resp := &http.Response{
		StatusCode: http.StatusInternalServerError,
		Body:       io.NopCloser(strings.NewReader(body)),
	}

	newAPIError := RelayErrorHandler(context.Background(), resp, false)

	require.NotNil(t, newAPIError)
	require.NotContains(t, logBuffer.String(), "[truncated")
	require.Contains(t, logBuffer.String(), body)
}

func withDebugEnabled(t *testing.T, enabled bool) {
	t.Helper()

	oldDebug := common.DebugEnabled
	common.DebugEnabled = enabled
	t.Cleanup(func() {
		common.DebugEnabled = oldDebug
	})
}

func TestCompletedInvalidCompactionDoesNotRotateChannel(t *testing.T) {
	c, _ := gin.CreateTestContext(nil)
	c.Request, _ = http.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", nil)
	response := &http.Response{StatusCode: http.StatusBadGateway, Body: io.NopCloser(strings.NewReader(`{"error":{"type":"upstream_error","code":"invalid_compaction_result","message":"invalid checkpoint"}}`))}
	failure := RelayErrorHandler(t.Context(), response, false)
	require.Equal(t, http.StatusBadGateway, failure.StatusCode)
	require.Equal(t, types.ErrorCode("invalid_compaction_result"), failure.GetErrorCode())
	require.False(t, ShouldRetryRelayError(c, failure, 3))
}

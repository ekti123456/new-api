package controller

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCodexDispatchRetryRequiresCurrentTrustedDiagnostic(test *testing.T) {
	for _, scenario := range []struct {
		name      string
		requestID string
		channelID int
		status    int
		advice    string
		cleared   bool
		retry     bool
	}{
		{"stop", "current", 7, 503, "stop", false, false},
		{"temporary_preserves_route", "current", 7, 503, "backoff_same_route", false, false},
		{"incomplete", "current", 7, 503, "default", false, true},
		{"previous_request", "previous", 7, 503, "stop", false, true},
		{"previous_channel", "current", 8, 503, "stop", false, true},
		{"different_failure", "current", 7, 502, "stop", false, true},
		{"new_attempt", "current", 7, 503, "stop", true, true},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
			ctx.Set(common.RequestIdKey, "current")
			ctx.Set("channel_id", 7)
			attempt := common.CodexDispatchAttemptForContext(ctx)
			if scenario.cleared {
				common.ClearCodexDispatchDiagnostic(ctx)
			}
			attempt.Record(common.CodexDispatchDiagnostic{RequestID: scenario.requestID, ChannelID: scenario.channelID, Status: scenario.status, Retry: scenario.advice})
			apiError := types.NewErrorWithStatusCode(errors.New("temporarily unavailable"), types.ErrorCodeBadResponseStatusCode, 503)
			assert.Equal(test, scenario.retry, shouldRetry(ctx, apiError, 2))
		})
	}
}

func TestCodexSessionPolicyErrorsNeverRetry(test *testing.T) {
	previousRanges := operation_setting.AutomaticRetryStatusCodeRanges
	operation_setting.AutomaticRetryStatusCodeRanges = []operation_setting.StatusCodeRange{{Start: 400, End: 599}}
	test.Cleanup(func() { operation_setting.AutomaticRetryStatusCodeRanges = previousRanges })
	for _, code := range []types.ErrorCode{
		"codex_root_account_wait_timeout", "codex_background_root_unavailable", "session_model_unavailable",
		"codex_root_already_named", "window_billing_refresh_required", "native_compaction_required",
		"codex_session_continuity_owner_conflict", "codex_session_failover_context_required", "session_creation_limit_exceeded", "account_session_capacity_exceeded",
	} {
		requestContext, _ := gin.CreateTestContext(httptest.NewRecorder())
		requestError := types.NewErrorWithStatusCode(errors.New("background root unavailable"), code, 400)
		require.False(test, shouldRetry(requestContext, requestError, 5), string(code))
	}
}

func TestCodexOwnerConflictStopsAtResponsesGateway(t *testing.T) {
	for _, code := range []string{"codex_session_continuity_owner_conflict", "codex_session_failover_context_required", "session_creation_limit_exceeded", "account_session_capacity_exceeded", "native_compaction_required"} {
		t.Run(code, func(t *testing.T) { checkTerminalResponsesRejection(t, code) })
	}
}

func checkTerminalResponsesRejection(t *testing.T, code string) {
	t.Helper()
	f := newResponsesWSBillingTest(t, `tier("base", c * 2)`, nil)
	require.NoError(t, model.DB.Model(f.channel).Update("status_code_mapping", `{"400":"503"}`).Error)
	previousRanges, previousRetries := operation_setting.AutomaticRetryStatusCodeRanges, common.RetryTimes
	operation_setting.AutomaticRetryStatusCodeRanges = []operation_setting.StatusCodeRange{{Start: 400, End: 599}}
	common.RetryTimes = 2
	t.Cleanup(func() {
		operation_setting.AutomaticRetryStatusCodeRanges, common.RetryTimes = previousRanges, previousRetries
	})
	var attempts atomic.Int32
	body, err := common.Marshal(gin.H{"error": gin.H{"message": "当前请求无法重试", "type": "invalid_request_error", "code": code, "details": gin.H{"retry": "stop", "retryable": false}}})
	require.NoError(t, err)
	f.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Should-Retry", "false")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write(body)
	}
	g := gin.New()
	g.POST("/v1/responses", middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		Relay(c, types.RelayFormatOpenAIResponses)
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hello","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-"+f.token.Key)
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "false", rec.Header().Get("X-Should-Retry"))
	assert.Equal(t, code, gjson.GetBytes(rec.Body.Bytes(), "error.code").Str)
	assert.Contains(t, gjson.GetBytes(rec.Body.Bytes(), "error.message").Str, "当前请求无法重试")
	assert.EqualValues(t, 1, attempts.Load())
	assertResponsesWSAccounting(t, f, nil)
}

func TestResponsesUnpricedModelStopsWithoutDispatch(t *testing.T) {
	f := newResponsesWSBillingTest(t, `tier("base", c * 2)`, nil)
	// Drop the test model's only price. The fixture restores both settings.
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		"billing_setting.billing_mode": "{}", "billing_setting.billing_expr": "{}",
	}))
	var attempts atomic.Int32
	f.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}
	g := gin.New()
	g.POST("/v1/responses", middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		Relay(c, types.RelayFormatOpenAIResponses)
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"ws-billing","input":"hello","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-"+f.token.Key)
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	assert.Equal(t, "false", rec.Header().Get("X-Should-Retry"))
	assert.Equal(t, string(types.ErrorCodeModelPriceError), gjson.GetBytes(rec.Body.Bytes(), "error.code").Str)
	assert.Contains(t, rec.Body.String(), "ws-billing")
	assert.Zero(t, attempts.Load())
	assertResponsesWSAccounting(t, f, nil)
}

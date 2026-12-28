package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/common"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
)

func MidjourneyErrorWrapper(code int, desc string) *taskdto.MidjourneyResponse {
	return &taskdto.MidjourneyResponse{
		Code:        code,
		Description: desc,
	}
}

func MidjourneyErrorWithStatusCodeWrapper(code int, desc string, statusCode int) *taskdto.MidjourneyResponseWithStatusCode {
	return &taskdto.MidjourneyResponseWithStatusCode{
		StatusCode: statusCode,
		Response:   *MidjourneyErrorWrapper(code, desc),
	}
}

//// OpenAIErrorWrapper wraps an error into an OpenAIErrorWithStatusCode
//func OpenAIErrorWrapper(err error, code string, statusCode int) *dto.OpenAIErrorWithStatusCode {
//	text := err.Error()
//	lowerText := strings.ToLower(text)
//	if !strings.HasPrefix(lowerText, "get file base64 from url") && !strings.HasPrefix(lowerText, "mime type is not supported") {
//		if strings.Contains(lowerText, "post") || strings.Contains(lowerText, "dial") || strings.Contains(lowerText, "http") {
//			common.SysLog(fmt.Sprintf("error: %s", text))
//			text = "请求上游地址失败"
//		}
//	}
//	openAIError := dto.OpenAIError{
//		Message: text,
//		Type:    "new_api_error",
//		Code:    code,
//	}
//	return &dto.OpenAIErrorWithStatusCode{
//		Error:      openAIError,
//		StatusCode: statusCode,
//	}
//}
//
//func OpenAIErrorWrapperLocal(err error, code string, statusCode int) *dto.OpenAIErrorWithStatusCode {
//	openaiErr := OpenAIErrorWrapper(err, code, statusCode)
//	openaiErr.LocalError = true
//	return openaiErr
//}

func ClaudeErrorWrapper(err error, code string, statusCode int) *dto.ClaudeErrorWithStatusCode {
	text := err.Error()
	lowerText := strings.ToLower(text)
	if !strings.HasPrefix(lowerText, "get file base64 from url") {
		if strings.Contains(lowerText, "post") || strings.Contains(lowerText, "dial") || strings.Contains(lowerText, "http") {
			common.SysLog(fmt.Sprintf("error: %s", text))
			text = "请求上游地址失败"
		}
	}
	claudeError := types.ClaudeError{
		Message: text,
		Type:    "new_api_error",
	}
	return &dto.ClaudeErrorWithStatusCode{
		Error:      claudeError,
		StatusCode: statusCode,
	}
}

func ClaudeErrorWrapperLocal(err error, code string, statusCode int) *dto.ClaudeErrorWithStatusCode {
	claudeErr := ClaudeErrorWrapper(err, code, statusCode)
	claudeErr.LocalError = true
	return claudeErr
}

func RelayErrorHandler(ctx context.Context, resp *http.Response, showBodyWhenFail bool) (newApiErr *types.NewAPIError) {
	options := codex2APIPolicyErrorOptions(resp)
	newApiErr = types.InitOpenAIError(types.ErrorCodeBadResponseStatusCode, resp.StatusCode, options...)

	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return
	}
	CloseResponseBodyGracefully(resp)
	var errResponse dto.GeneralErrorResponse
	responseBodyText := string(responseBody)
	responseBodyPreview := common.LocalLogPreview(responseBodyText)
	buildErrWithBody := func(message string) error {
		if message == "" {
			return fmt.Errorf("bad response status code %d, body: %s", resp.StatusCode, responseBodyText)
		}
		return fmt.Errorf("bad response status code %d, message: %s, body: %s", resp.StatusCode, message, responseBodyText)
	}

	err = common.Unmarshal(responseBody, &errResponse)
	if err != nil {
		if showBodyWhenFail {
			newApiErr.Err = buildErrWithBody("")
		} else {
			logger.LogError(ctx, fmt.Sprintf("bad response status code %d, body: %s", resp.StatusCode, responseBodyPreview))
			newApiErr.Err = fmt.Errorf("bad response status code %d", resp.StatusCode)
		}
		return
	}

	if common.GetJsonType(errResponse.Error) == "object" {
		// General format error (OpenAI, Anthropic, Gemini, etc.)
		oaiError := errResponse.TryToOpenAIError()
		if oaiError != nil {
			statusCode := resp.StatusCode
			if isCodex2APINonRetryableSessionError(resp, oaiError) {
				options = append(options, types.ErrOptionWithSkipRetry())
				// Codex clients retry every HTTP 429 themselves and eventually replace
				// the structured upstream message with a generic "exceeded retry
				// limit" error. A full session window is deterministic and
				// cannot be fixed by retrying, so expose it as a non-retryable request
				// error while preserving the original code and message.
				statusCode = http.StatusBadRequest
			}
			newApiErr = types.WithOpenAIError(*oaiError, statusCode, options...)
			if showBodyWhenFail {
				newApiErr.Err = buildErrWithBody(newApiErr.Error())
			}
			return
		}
	}
	message := errResponse.ToMessage()
	if message == "" {
		// The body parsed as JSON but carried no usable error message; log the
		// raw body so the upstream failure remains diagnosable.
		logger.LogError(ctx, fmt.Sprintf("bad response status code %d with empty error message, body: %s", resp.StatusCode, responseBodyPreview))
	}
	newApiErr = types.NewOpenAIError(errors.New(message), types.ErrorCodeBadResponseStatusCode, resp.StatusCode, options...)
	if showBodyWhenFail {
		newApiErr.Err = buildErrWithBody(newApiErr.Error())
	}
	return
}

type codex2APIPolicyViolationContextKey struct{}

func MarkCodex2APIPolicyViolation(resp *http.Response) {
	if resp == nil || resp.Request == nil {
		return
	}
	resp.Request = resp.Request.WithContext(context.WithValue(resp.Request.Context(), codex2APIPolicyViolationContextKey{}, true))
}

func codex2APIPolicyErrorOptions(resp *http.Response) []types.NewAPIErrorOptions {
	if resp == nil || resp.Request == nil {
		return nil
	}
	verified, _ := resp.Request.Context().Value(codex2APIPolicyViolationContextKey{}).(bool)
	if !verified {
		return nil
	}
	return []types.NewAPIErrorOptions{types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog()}
}

const (
	codexOwnerConflict   = "codex_session_continuity_owner_conflict"
	codexContextRequired = "codex_session_failover_context_required"
)

// IsTerminalCodexSessionError keeps deterministic client rejections intact
// through channel mapping and retry selection. A transient ownership-store
// error or a renewable billing reservation must retain its own policy.
func IsTerminalCodexSessionError(failure *types.NewAPIError) bool {
	if failure == nil || failure.StatusCode != http.StatusBadRequest {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(string(failure.GetErrorCode()))) {
	case codexOwnerConflict, codexContextRequired, "native_compaction_required",
		"session_creation_limit_exceeded", "account_session_capacity_exceeded":
		return true
	default:
		return false
	}
}

func isCodex2APINonRetryableSessionError(resp *http.Response, openAIError *types.OpenAIError) bool {
	if resp == nil || openAIError == nil {
		return false
	}
	code, ok := openAIError.Code.(string)
	if !ok {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "session_model_unavailable", "codex_background_root_unavailable", "codex_root_account_wait_timeout", "codex_root_already_named", "window_billing_refresh_required", "native_compaction_required", codexOwnerConflict, codexContextRequired:
		return resp.StatusCode == http.StatusBadRequest
	case "account_session_capacity_exceeded":
		return resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusTooManyRequests
	case "session_creation_limit_exceeded":
		// Older Codex2API versions report this deterministic limit as 429. The
		// signed capacity headers distinguish it from an ordinary rate limit.
		if resp.StatusCode != http.StatusTooManyRequests {
			return resp.StatusCode == http.StatusBadRequest
		}
	default:
		return false
	}
	limit, limitErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Codex2API-Session-Limit")))
	used, usedErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Codex2API-Session-Used")))
	windowSeconds, windowErr := strconv.Atoi(strings.TrimSpace(resp.Header.Get("X-Codex2API-Session-Window-Seconds")))
	if limitErr != nil || usedErr != nil || windowErr != nil || limit <= 0 || used < limit || windowSeconds <= 0 {
		return false
	}
	return true
}

func ResetStatusCode(newApiErr *types.NewAPIError, statusCodeMappingStr string) {
	if newApiErr == nil {
		return
	}
	// These protocol rejections cannot be recovered by changing channels.
	// Keep 400 even when a channel maps general client errors to retryable 5xx.
	if IsTerminalCodexSessionError(newApiErr) {
		return
	}
	if statusCodeMappingStr == "" || statusCodeMappingStr == "{}" {
		return
	}
	statusCodeMapping := make(map[string]any)
	err := common.Unmarshal([]byte(statusCodeMappingStr), &statusCodeMapping)
	if err != nil {
		return
	}
	if newApiErr.StatusCode == http.StatusOK {
		return
	}
	codeStr := strconv.Itoa(newApiErr.StatusCode)
	if value, ok := statusCodeMapping[codeStr]; ok {
		intCode, ok := parseStatusCodeMappingValue(value)
		if !ok {
			return
		}
		newApiErr.StatusCode = intCode
	}
}

func parseStatusCodeMappingValue(value any) (int, bool) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return 0, false
		}
		statusCode, err := strconv.Atoi(v)
		if err != nil {
			return 0, false
		}
		return statusCode, true
	case float64:
		if v != math.Trunc(v) {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	case json.Number:
		statusCode, err := strconv.Atoi(v.String())
		if err != nil {
			return 0, false
		}
		return statusCode, true
	default:
		return 0, false
	}
}

func TaskErrorWrapperLocal(err error, code string, statusCode int) *taskdto.TaskError {
	openaiErr := TaskErrorWrapper(err, code, statusCode)
	openaiErr.LocalError = true
	return openaiErr
}

func TaskErrorWrapper(err error, code string, statusCode int) *taskdto.TaskError {
	text := err.Error()
	lowerText := strings.ToLower(text)
	if strings.Contains(lowerText, "post") || strings.Contains(lowerText, "dial") || strings.Contains(lowerText, "http") {
		common.SysLog(fmt.Sprintf("error: %s", text))
		//text = "请求上游地址失败"
		text = common.MaskSensitiveInfo(text)
	}
	//避免暴露内部错误
	taskError := &taskdto.TaskError{
		Code:       code,
		Message:    text,
		StatusCode: statusCode,
		Error:      err,
	}

	return taskError
}

// TaskErrorFromAPIError 将 PreConsumeBilling 返回的 NewAPIError 转换为 TaskError。
func TaskErrorFromAPIError(apiErr *types.NewAPIError) *taskdto.TaskError {
	if apiErr == nil {
		return nil
	}
	return &taskdto.TaskError{
		Code:       string(apiErr.GetErrorCode()),
		Message:    apiErr.Err.Error(),
		StatusCode: apiErr.StatusCode,
		Error:      apiErr.Err,
	}
}

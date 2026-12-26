package middleware

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
)

// Keep client-side cancellations out of backend error statistics. A read
// deadline takes precedence because net/http can also cancel the request
// context when the socket read times out.
func abortInterruptedAdmission(c *gin.Context, stage string) bool {
	readErr := common.RequestBodyReadError(c)
	ctxErr := c.Request.Context().Err()
	if readErr == nil && ctxErr == nil {
		return false
	}
	switch {
	case common.IsRequestBodyTooLargeError(readErr):
		abortWithOpenAiMessage(c, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body exceeds %d MB", common.RequestBodyLimitMiB(c.Request.Context())))
	case errors.Is(readErr, errResponsesUploadTimeout):
		abortResponsesUploadTimeout(c)
	case common.IsRequestBodyTimeout(readErr), errors.Is(ctxErr, context.DeadlineExceeded):
		abortWithOpenAiMessage(c, http.StatusRequestTimeout, "Request timed out", types.ErrorCode("request_timeout"))
	case errors.Is(ctxErr, context.Canceled), errors.Is(readErr, context.Canceled):
		logger.LogWarn(c, "request canceled before relay stage="+stage)
		c.AbortWithStatus(499) // Client Closed Request. No JSON to a closed connection.
	default:
		abortWithOpenAiMessage(c, http.StatusBadRequest, "Unable to read request body")
	}
	return true
}

func abortWithOpenAiMessage(c *gin.Context, statusCode int, message string, code ...types.ErrorCode) {
	codeStr := ""
	if len(code) > 0 {
		codeStr = string(code[0])
	}
	userId := c.GetInt("id")
	if c.GetString(common.RequestIdKey) == "" {
		requestID := common.NewRequestId()
		c.Set(common.RequestIdKey, requestID)
		c.Header(common.RequestIdKey, requestID)
	}
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"message": common.MessageWithRequestId(message, c.GetString(common.RequestIdKey)),
			"type":    "new_api_error",
			"code":    codeStr,
		},
	})
	c.Abort()
	if userId > 0 && c.GetString(RouteTagKey) == "relay" && (statusCode == http.StatusTooManyRequests || codeStr == "user_error_rate_temporarily_locked" || c.GetString("relay_admission_route_stage") != "" || codeStr == "codex_background_root_unavailable") {
		recordRelayAdmissionError(c, statusCode, codeStr, message)
	} else {
		logger.LogError(c, fmt.Sprintf("user %d | status=%d code=%s | %s", userId, statusCode, codeStr, common.LocalLogPreview(message)))
	}
}

func abortWithMidjourneyMessage(c *gin.Context, statusCode int, code int, description string) {
	c.JSON(statusCode, gin.H{
		"description": description,
		"type":        "new_api_error",
		"code":        code,
	})
	c.Abort()
	logger.LogError(c.Request.Context(), description)
}

// invalidRequestStatus is the status of a request whose body could not be
// read or parsed: 413 when the body exceeds MAX_REQUEST_BODY_MB, else 400.
func invalidRequestStatus(err error) int {
	if common.IsRequestBodyTooLargeError(err) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

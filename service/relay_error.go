package service

import (
	"fmt"
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/bytedance/gopkg/util/gopool"
	"github.com/gin-gonic/gin"
	"slices"
	"time"
)

func ShouldRetryRelayError(c *gin.Context, openaiErr *types.NewAPIError, retryTimes int) bool {
	if _, bound := common.GetContextKey(c, constant.ContextKeyResponseFile); bound {
		return false
	}
	if c.GetBool("window_billing_pinned") {
		return false
	}
	if openaiErr == nil || IsTerminalCodexSessionError(openaiErr) {
		return false
	}
	if diagnostic, ok := common.GetCodexDispatchDiagnostic(c, c.GetInt("channel_id"), openaiErr.StatusCode); ok && (diagnostic.Retry == "stop" || diagnostic.Retry == "backoff_same_route" || diagnostic.Stream) {
		return false
	}
	if ShouldSkipRetryAfterChannelAffinityFailure(c) {
		return false
	}
	if types.IsChannelError(openaiErr) {
		return true
	}
	if types.IsSkipRetryError(openaiErr) {
		return false
	}
	if retryTimes <= 0 {
		return false
	}
	if _, ok := c.Get("specific_channel_id"); ok {
		return false
	}
	code := openaiErr.StatusCode
	if code >= 200 && code < 300 {
		return false
	}
	if code < 100 || code > 599 {
		return true
	}
	if operation_setting.IsAlwaysSkipRetryCode(openaiErr.GetErrorCode()) {
		return false
	}
	return operation_setting.ShouldRetryByStatusCode(code)
}

func ProcessChannelError(c *gin.Context, channelError types.ChannelError, err *types.NewAPIError) {
	logger.LogError(c, fmt.Sprintf("channel error (channel #%d, status code: %d): %s", channelError.ChannelId, err.StatusCode, common.LocalLogPreview(err.Error())))
	// 不要使用context获取渠道信息，异步处理时可能会出现渠道信息不一致的情况
	// do not use context to get channel info, there may be inconsistent channel info when processing asynchronously
	if ShouldDisableChannel(err) && channelError.AutoBan {
		gopool.Go(func() {
			DisableChannel(channelError, err.ErrorWithStatusCode())
		})
	}

	RecordRelayErrorLog(c, channelError.ChannelId, err, nil)
}

// RecordRelayErrorLog records a failed request without changing a channel's health.
func RecordRelayErrorLog(c *gin.Context, channelId int, err *types.NewAPIError, info *relaycommon.RelayInfo) {
	if err == nil {
		return
	}
	if constant.ErrorLogEnabled && types.IsRecordErrorLog(err) {
		// 保存错误日志到mysql中
		userId := c.GetInt("id")
		tokenName := c.GetString("token_name")
		modelName := c.GetString("original_model")
		tokenId := c.GetInt("token_id")
		userGroup := c.GetString("group")

		other := make(map[string]interface{})
		if c.Request != nil && c.Request.URL != nil {
			other["request_path"] = c.Request.URL.Path
		}
		other["error_type"] = err.GetErrorType()
		other["error_code"] = err.GetErrorCode()
		other["status_code"] = err.StatusCode
		other["channel_id"] = channelId
		other["channel_name"] = c.GetString("channel_name")
		other["channel_type"] = c.GetInt("channel_type")
		adminInfo := make(map[string]interface{})
		if renewal := common.WindowRenewalForRequest(c); renewal != nil {
			adminInfo["window_renewal"] = *renewal
		}
		adminInfo["use_channel"] = c.GetStringSlice("use_channel")
		isMultiKey := common.GetContextKeyBool(c, constant.ContextKeyChannelIsMultiKey)
		if isMultiKey {
			adminInfo["is_multi_key"] = true
			adminInfo["multi_key_index"] = common.GetContextKeyInt(c, constant.ContextKeyChannelMultiKeyIndex)
		}
		AppendChannelAffinityAdminInfo(c, adminInfo)
		if diagnostic, ok := common.GetUpstreamTransportError(c, channelId); ok && err.GetErrorCode() == types.ErrorCodeDoRequestFailed {
			adminInfo["upstream_error"] = diagnostic
		}
		if info != nil && len(info.RequestPluginSteps) > 0 {
			adminInfo["request_plugins"] = info.RequestPluginSteps
		}
		if info != nil && len(info.RequestPluginRecord) > 0 {
			other["request_plugins"] = relaycommon.CapRequestPluginRecord(slices.Clone(info.RequestPluginRecord))
		}
		other["admin_info"] = adminInfo
		startTime := common.GetContextKeyTime(c, constant.ContextKeyRequestStartTime)
		if startTime.IsZero() {
			startTime = time.Now()
		}
		useTimeSeconds := int(time.Since(startTime).Seconds())
		model.RecordErrorLog(c, userId, channelId, modelName, tokenName, err.MaskSensitiveErrorWithStatusCode(), tokenId, useTimeSeconds, common.GetContextKeyBool(c, constant.ContextKeyIsStream), userGroup, other)
	}

}

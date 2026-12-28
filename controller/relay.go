package controller

import (
	"errors"
	"fmt"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	taskdto "github.com/QuantumNous/new-api/dto"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	"github.com/QuantumNous/new-api/relay"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/mediainput"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/bytedance/gopkg/util/gopool"
	"github.com/samber/lo"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func relayHandler(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	var err *types.NewAPIError
	switch info.RelayMode {
	case relayconstant.RelayModeImagesGenerations, relayconstant.RelayModeImagesEdits:
		err = relay.ImageHelper(c, info)
	case relayconstant.RelayModeAudioSpeech:
		fallthrough
	case relayconstant.RelayModeAudioTranslation:
		fallthrough
	case relayconstant.RelayModeAudioTranscription:
		err = relay.AudioHelper(c, info)
	case relayconstant.RelayModeRerank:
		err = relay.RerankHelper(c, info)
	case relayconstant.RelayModeEmbeddings:
		err = relay.EmbeddingHelper(c, info)
	case relayconstant.RelayModeResponses, relayconstant.RelayModeResponsesCompact:
		err = relay.ResponsesHelper(c, info)
	case relayconstant.RelayModeAlphaSearch:
		err = relay.AlphaSearchHelper(c, info)
	default:
		err = relay.TextHelper(c, info)
	}
	return err
}

func geminiRelayHandler(c *gin.Context, info *relaycommon.RelayInfo) *types.NewAPIError {
	var err *types.NewAPIError
	if strings.Contains(c.Request.URL.Path, "embed") {
		err = relay.GeminiEmbeddingHandler(c, info)
	} else {
		err = relay.GeminiHelper(c, info)
	}
	return err
}

func Relay(c *gin.Context, relayFormat types.RelayFormat) {

	requestId := c.GetString(common.RequestIdKey)
	//group := common.GetContextKeyString(c, constant.ContextKeyUsingGroup)
	//originalModel := common.GetContextKeyString(c, constant.ContextKeyOriginalModel)

	var (
		newAPIError *types.NewAPIError
		ws          *websocket.Conn
	)

	if relayFormat == types.RelayFormatOpenAIRealtime {
		var err error
		ws, err = upgrader.Upgrade(c.Writer, c.Request, nil)
		if err != nil {
			helper.WssError(c, ws, types.NewError(err, types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry()).ToOpenAIError())
			return
		}
		defer ws.Close()
	}

	defer func() {
		if d := common.WindowRenewalForRequest(c); d != nil {
			if newAPIError == nil {
				d.Result = "completed_without_renewal"
				if d.Renewals > 0 {
					d.Result = "completed_after_renewal"
				}
			} else {
				d.FinalCode, d.FinalStatus = string(newAPIError.GetErrorCode()), newAPIError.StatusCode
				if d.Result == "retry_sent" {
					d.Result = "retry_failed"
				}
			}
			if encoded, err := common.Marshal(d); err == nil {
				logger.LogInfo(c, "window renewal: "+string(encoded))
			}
		}
		if newAPIError != nil {
			var unpriced helper.UnpricedModelError
			if !c.Writer.Written() && (service.IsTerminalCodexSessionError(newAPIError) ||
				newAPIError.StatusCode == http.StatusBadRequest && errors.As(newAPIError, &unpriced)) {
				c.Header("X-Should-Retry", "false")
			}
			logger.LogError(c, fmt.Sprintf("relay error: %s", common.LocalLogPreview(newAPIError.Error())))
			newAPIError.SetMessage(common.MessageWithRequestId(newAPIError.Error(), requestId))
			if c.Request.Context().Err() != nil {
				return
			}
			if relayFormat != types.RelayFormatOpenAIRealtime && c.Writer.Written() && strings.HasPrefix(c.Writer.Header().Get("Content-Type"), "text/event-stream") {
				if err := helper.WriteCommittedStreamError(c, relayFormat, newAPIError); err != nil {
					logger.LogError(c, fmt.Sprintf("failed to send stream error: %s", common.LocalLogPreview(err.Error())))
				}
				return
			}
			if !c.Writer.Written() && c.GetBool("event_stream_headers_set") {
				helper.ClearCodexSSEHeaders(c)
				c.Header("Content-Type", "application/json; charset=utf-8")
			}
			switch relayFormat {
			case types.RelayFormatOpenAIRealtime:
				helper.WssError(c, ws, newAPIError.ToOpenAIError())
			case types.RelayFormatClaude:
				c.JSON(newAPIError.StatusCode, gin.H{
					"type":  "error",
					"error": newAPIError.ToClaudeError(),
				})
			default:
				c.JSON(newAPIError.StatusCode, gin.H{
					"error": newAPIError.ToOpenAIError(),
				})
			}
		}
	}()

	var relayInfo *relaycommon.RelayInfo
	var ingressSteps []relaycommon.RequestPluginStep
	var ingressRecord []relaycommon.RequestPluginRecord
	defer func() { requestplugin.Report(c, relayFormat, relayInfo, ingressRecord, newAPIError) }()
	if relayFormat == types.RelayFormatOpenAIRealtime {
		requestplugin.StartRealtime(c)
	} else {
		ingressSteps, ingressRecord, newAPIError = requestplugin.Ingress(c, relayFormat)
		if newAPIError != nil {
			rejected := &relaycommon.RelayInfo{}
			rejected.SetRequestPluginIngress(ingressSteps, ingressRecord)
			service.RecordRelayErrorLog(c, 0, newAPIError, rejected)
			return
		}
	}
	// Ingress plugins can replace the body after distribution.
	if newAPIError = mediainput.Check(c); newAPIError != nil {
		return
	}
	request, err := helper.GetAndValidateRequest(c, relayFormat)
	if err != nil {
		// Map "request body too large" to 413 so clients can handle it correctly
		if common.IsRequestBodyTooLargeError(err) || errors.Is(err, common.ErrRequestBodyTooLarge) {
			newAPIError = types.NewErrorWithStatusCode(err, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge, types.ErrOptionWithSkipRetry())
		} else {
			newAPIError = types.NewError(err, types.ErrorCodeInvalidRequest)
		}
		return
	}

	relayInfo, err = relaycommon.GenRelayInfo(c, relayFormat, request, ws)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeGenRelayInfoFailed)
		return
	}
	relayInfo.SetRequestPluginIngress(ingressSteps, ingressRecord)
	if relayInfo.IsStream && ws == nil {
		defer helper.TrackHTTPStream(c, relayInfo)()
	}

	needSensitiveCheck := setting.ShouldCheckPromptSensitive()
	needCountToken := constant.CountToken
	// Avoid building huge CombineText (strings.Join) when token counting and sensitive check are both disabled.
	var meta *types.TokenCountMeta
	if needSensitiveCheck || needCountToken {
		meta = request.GetTokenCountMeta()
	} else {
		meta = fastTokenCountMetaForPricing(request)
	}

	if needSensitiveCheck && meta != nil {
		contains, words := service.CheckSensitiveText(meta.CombineText)
		if contains {
			logger.LogWarn(c, fmt.Sprintf("user sensitive words detected: %s", strings.Join(words, ", ")))
			newAPIError = types.NewError(err, types.ErrorCodeSensitiveWordsDetected)
			return
		}
	}

	tokens, err := service.EstimateRequestToken(c, meta, relayInfo)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeCountTokenFailed)
		return
	}

	relayInfo.SetEstimatePromptTokens(tokens)
	finishWindowBilling, windowErr := relaychannel.PrepareWindowBilling(c, relayInfo)
	if windowErr != nil {
		var denied *relaychannel.WindowAdmissionDenied
		if errors.As(windowErr, &denied) {
			newAPIError = types.NewErrorWithStatusCode(windowErr, types.ErrorCode("session_creation_limit_exceeded"), http.StatusBadRequest, types.ErrOptionWithSkipRetry(), types.ErrOptionWithNoRecordErrorLog())
		} else {
			newAPIError = types.NewErrorWithStatusCode(windowErr, types.ErrorCode("window_service_unavailable"), http.StatusServiceUnavailable, types.ErrOptionWithSkipRetry())
		}
		return
	}
	defer func() {
		if finishWindowBilling != nil {
			finishWindowBilling(newAPIError == nil)
		}
	}()

	priceData, err := helper.ModelPriceHelper(c, relayInfo, tokens, meta)
	if err != nil {
		newAPIError = types.NewError(err, types.ErrorCodeModelPriceError, types.ErrOptionWithStatusCode(http.StatusBadRequest))
		return
	}

	// common.SetContextKey(c, constant.ContextKeyTokenCountMeta, meta)

	if priceData.FreeModel {
		logger.LogInfo(c, fmt.Sprintf("模型 %s 免费，跳过预扣费", relayInfo.OriginModelName))
	} else {
		newAPIError = service.PreConsumeBilling(c, priceData.QuotaToPreConsume, relayInfo)
		if newAPIError != nil {
			return
		}
	}

	defer func() {
		// Only return quota if downstream failed and quota was actually pre-consumed
		if newAPIError != nil {
			newAPIError = service.NormalizeViolationFeeError(newAPIError)
			if relayInfo.Billing != nil {
				relayInfo.Billing.Refund(c)
			}
			service.ChargeViolationFeeIfNeeded(c, relayInfo, newAPIError)
		}
	}()

	retryParam := &service.RetryParam{
		Ctx:         c,
		TokenGroup:  relayInfo.TokenGroup,
		ModelName:   relayInfo.OriginModelName,
		RequestPath: c.Request.URL.Path,
		Retry:       common.GetPointer(0),
	}
	relayInfo.RetryIndex = 0
	relayInfo.LastError = nil
	windowRenewed := false

	for ; retryParam.GetRetry() <= common.RetryTimes; retryParam.IncreaseRetry() {
		common.BeginUpstreamResponseModel(c)
		common.ClearCodexDispatchDiagnostic(c)
		common.ClearCodexUpstreamError(c)
		common.ClearUpstreamTransportError(c)
		relayInfo.RetryIndex = retryParam.GetRetry()
		channel, channelErr := getChannel(c, relayInfo, retryParam)
		if channelErr != nil {
			logger.LogError(c, channelErr.Error())
			newAPIError = channelErr
			break
		}
		addUsedChannel(c, channel.Id)
		if billingErr := service.PrepareTieredBillingForSelectedGroup(c, relayInfo); billingErr != nil {
			newAPIError = billingErr
			break
		}

		bodyStorage, bodyErr := common.GetBodyStorage(c)
		if bodyErr != nil {
			// Ensure consistent 413 for oversized bodies even when error occurs later (e.g., retry path)
			if common.IsRequestBodyTooLargeError(bodyErr) || errors.Is(bodyErr, common.ErrRequestBodyTooLarge) {
				newAPIError = types.NewErrorWithStatusCode(bodyErr, types.ErrorCodeReadRequestBodyFailed, http.StatusRequestEntityTooLarge, types.ErrOptionWithSkipRetry())
			} else {
				newAPIError = types.NewErrorWithStatusCode(bodyErr, types.ErrorCodeReadRequestBodyFailed, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
			}
			break
		}
		c.Request.Body = io.NopCloser(bodyStorage)

		// Cross-group retries can restart the numeric retry counter at zero.
		if relayInfo.StreamStatus != nil && relayInfo.IsOpenAIEventStream() && !c.Writer.Written() {
			helper.ClearCodexSSEHeaders(c)
			relayInfo.ResetUncommittedStream()
		}
		finishReply := requestplugin.Reply(c, relayFormat, relayInfo)

		switch relayFormat {
		case types.RelayFormatOpenAIRealtime:
			newAPIError = relay.WssHelper(c, relayInfo)
		case types.RelayFormatClaude:
			newAPIError = relay.ClaudeHelper(c, relayInfo)
		case types.RelayFormatGemini:
			newAPIError = geminiRelayHandler(c, relayInfo)
		default:
			newAPIError = relayHandler(c, relayInfo)
		}
		finishReply()

		if newAPIError == nil {
			if diagnostic, ok := common.GetCodexDispatchDiagnostic(c, relayInfo.ChannelId, http.StatusServiceUnavailable); ok && diagnostic.Stream {
				perfmetrics.RecordRelayError(c, relayInfo, types.NewErrorWithStatusCode(errors.New("Request temporarily unavailable"), types.ErrorCodeBadResponseStatusCode, http.StatusServiceUnavailable))
			} else if c.Request.URL.Path == "/v1/chat/completions" && !relayInfo.EmptyUpstreamResponse && !relayInfo.UsagePendingReview &&
				(!relayInfo.IsStream || relayInfo.StreamStatus.CompletedChatTurn()) {
				// A stream may have already committed HTTP 200 before an error.
				// Only a completed relay can corroborate a later desktop thread.
				c.Set(common.CodexChatTurnCompletedKey, true)
			}
			relayInfo.LastError = nil
			return
		}

		newAPIError = service.NormalizeViolationFeeError(newAPIError)
		if newAPIError.GetErrorCode() == types.ErrorCode("window_billing_refresh_required") {
			d := common.BeginWindowRenewalDiagnostic(c, relayInfo.ChannelId)
			switch {
			case windowRenewed:
				d.Result = "renewal_limit_reached"
			case c.Writer.Written():
				d.Result = "response_already_started"
			case !c.GetBool("window_billing_checked"):
				d.Result = "authorization_not_checked"
			}
		}
		if !windowRenewed && c.GetBool("window_billing_checked") && !c.Writer.Written() && newAPIError.StatusCode == http.StatusBadRequest && newAPIError.GetErrorCode() == types.ErrorCode("window_billing_refresh_required") {
			windowRenewed = true
			renewal := common.BeginWindowRenewalDiagnostic(c, relayInfo.ChannelId)
			renewal.Renewals, renewal.Result = 1, "renewing"
			refreshedFinish, refreshErr := relaychannel.RefreshWindowBilling(c, relayInfo)
			if refreshErr != nil {
				renewal.Result = "renewal_failed"
				statusCode := http.StatusServiceUnavailable
				code := types.ErrorCode("window_service_unavailable")
				var denied *relaychannel.WindowAdmissionDenied
				if errors.As(refreshErr, &denied) {
					statusCode, code = http.StatusBadRequest, types.ErrorCode("session_creation_limit_exceeded")
				}
				newAPIError = types.NewErrorWithStatusCode(refreshErr, code, statusCode, types.ErrOptionWithSkipRetry())
				break
			}
			finishWindowBilling = refreshedFinish
			renewal.Result = "renewed"
			priceData, err = helper.ModelPriceHelper(c, relayInfo, tokens, meta)
			if err != nil {
				newAPIError = types.NewErrorWithStatusCode(err, types.ErrorCodeModelPriceError, http.StatusBadRequest, types.ErrOptionWithSkipRetry())
				break
			}
			if !priceData.FreeModel {
				if relayInfo.Billing == nil {
					newAPIError = service.PreConsumeBilling(c, priceData.QuotaToPreConsume, relayInfo)
				} else if reserveErr := relayInfo.Billing.Reserve(priceData.QuotaToPreConsume); reserveErr != nil {
					newAPIError = types.NewError(reserveErr, types.ErrorCodeUpdateDataError, types.ErrOptionWithSkipRetry())
				} else {
					newAPIError = nil
				}
				if newAPIError != nil {
					break
				}
			}
			c.Set("window_billing_retry_request_id", common.NewRequestId())
			renewal.RetryRequestID, renewal.Result = c.GetString("window_billing_retry_request_id"), "retry_sent"
			relayInfo.LastError = nil
			retryParam.ResetRetryNextTry()
			continue
		}
		relayInfo.LastError = newAPIError

		processChannelError(c, *types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey, common.GetContextKeyString(c, constant.ContextKeyChannelKey), channel.GetAutoBan()), newAPIError)

		if !shouldRetry(c, newAPIError, common.RetryTimes-retryParam.GetRetry()) {
			break
		}
	}

	useChannel := c.GetStringSlice("use_channel")
	if len(useChannel) > 1 {
		retryLogStr := fmt.Sprintf("重试：%s", strings.Trim(strings.Join(strings.Fields(fmt.Sprint(useChannel)), "->"), "[]"))
		logger.LogInfo(c, retryLogStr)
	}
	if newAPIError != nil {
		// Keep a dedicated administrator-visible event in sync with the failed
		// performance sample, even when ERROR_LOG_ENABLED is disabled.
		perfmetrics.RecordRelayError(c, relayInfo, newAPIError)
		gopool.Go(func() {
			// Keep existing model/group success-rate metrics, but do not attach a
			// user identity: user anomaly errors come only from explicit stream
			// status failures recorded on consume logs.
			perfmetrics.RecordRelaySample(relayInfo, false, 0, nil)
		})
	}
}

var upgrader = websocket.Upgrader{
	Subprotocols: []string{"realtime"}, // WS 握手支持的协议，如果有使用 Sec-WebSocket-Protocol，则必须在此声明对应的 Protocol TODO add other protocol
	CheckOrigin: func(r *http.Request) bool {
		return true // 允许跨域
	},
}

func addUsedChannel(c *gin.Context, channelId int) {
	useChannel := c.GetStringSlice("use_channel")
	useChannel = append(useChannel, fmt.Sprintf("%d", channelId))
	c.Set("use_channel", useChannel)
}

func fastTokenCountMetaForPricing(request dto.Request) *types.TokenCountMeta {
	if request == nil {
		return &types.TokenCountMeta{}
	}
	meta := &types.TokenCountMeta{
		TokenType: types.TokenTypeTokenizer,
	}
	switch r := request.(type) {
	case *dto.GeneralOpenAIRequest:
		maxCompletionTokens := lo.FromPtrOr(r.MaxCompletionTokens, uint(0))
		maxTokens := lo.FromPtrOr(r.MaxTokens, uint(0))
		if maxCompletionTokens > maxTokens {
			meta.MaxTokens = int(maxCompletionTokens)
		} else {
			meta.MaxTokens = int(maxTokens)
		}
	case *dto.OpenAIResponsesRequest:
		meta.MaxTokens = int(lo.FromPtrOr(r.MaxOutputTokens, uint(0)))
	case *dto.ClaudeRequest:
		meta.MaxTokens = int(lo.FromPtr(r.MaxTokens))
	case *dto.ImageRequest:
		// Pricing for image requests depends on ImagePriceRatio; safe to compute even when CountToken is disabled.
		return r.GetTokenCountMeta()
	default:
		// Best-effort: leave CombineText empty to avoid large allocations.
	}
	return meta
}

func getChannel(c *gin.Context, info *relaycommon.RelayInfo, retryParam *service.RetryParam) (*model.Channel, *types.NewAPIError) {
	if info.ChannelMeta == nil {
		autoBan := c.GetBool("auto_ban")
		autoBanInt := 1
		if !autoBan {
			autoBanInt = 0
		}
		return &model.Channel{
			Id:      c.GetInt("channel_id"),
			Type:    c.GetInt("channel_type"),
			Name:    c.GetString("channel_name"),
			AutoBan: &autoBanInt,
		}, nil
	}
	channel, selectGroup, err := service.CacheGetRandomSatisfiedChannel(retryParam)
	if err != nil {
		return nil, types.NewError(fmt.Errorf("获取分组 %s 下模型 %s 的可用渠道失败（retry）: %s", selectGroup, info.OriginModelName, err.Error()), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}
	if channel == nil {
		return nil, types.NewError(fmt.Errorf("分组 %s 下模型 %s 的可用渠道不存在（retry）", selectGroup, info.OriginModelName), types.ErrorCodeGetChannelFailed, types.ErrOptionWithSkipRetry())
	}

	info.PriceData.GroupRatioInfo = helper.HandleGroupRatio(c, info)

	newAPIError := middleware.SetupContextForSelectedChannel(c, channel, info.OriginModelName)
	if newAPIError != nil {
		return nil, newAPIError
	}
	return channel, nil
}

func shouldRetry(c *gin.Context, err *types.NewAPIError, retryTimes int) bool {
	if (c.Request != nil && c.Request.Context().Err() != nil) || (c.Writer.Written() && strings.HasPrefix(c.Writer.Header().Get("Content-Type"), "text/event-stream")) {
		return false
	}
	return service.ShouldRetryRelayError(c, err, retryTimes)
}

func processChannelError(c *gin.Context, channelError types.ChannelError, err *types.NewAPIError) {
	service.ProcessChannelError(c, channelError, err)
}

func RelayMidjourney(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatMjProxy, nil, nil)

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"description": fmt.Sprintf("failed to generate relay info: %s", err.Error()),
			"type":        "upstream_error",
			"code":        4,
		})
		return
	}

	var mjErr *taskdto.MidjourneyResponse
	switch relayInfo.RelayMode {
	case relayconstant.RelayModeMidjourneyNotify:
		mjErr = relay.RelayMidjourneyNotify(c)
	case relayconstant.RelayModeMidjourneyTaskFetch, relayconstant.RelayModeMidjourneyTaskFetchByCondition:
		mjErr = relay.RelayMidjourneyTask(c, relayInfo.RelayMode)
	case relayconstant.RelayModeMidjourneyTaskImageSeed:
		mjErr = relay.RelayMidjourneyTaskImageSeed(c)
	default:
		_, steps, record, pluginErr := requestplugin.SubmitIngress(c, types.RelayFormatMjProxy, common.GetContextKeyString(c, constant.ContextKeyOriginalModel))
		relayInfo.SetRequestPluginIngress(steps, record)
		channelID := 0
		if pluginErr == nil {
			relayInfo.InitChannelMeta(c)
			channelID = relayInfo.ChannelId
			_, pluginErr = requestplugin.TaskAttempt(c, relayInfo)
		}
		defer func() { requestplugin.Report(c, types.RelayFormatMjProxy, relayInfo, record, pluginErr) }()
		if pluginErr != nil {
			service.RecordRelayErrorLog(c, channelID, pluginErr, relayInfo)
			c.JSON(pluginErr.StatusCode, gin.H{"description": pluginErr.MaskSensitiveErrorWithStatusCode(), "type": pluginErr.GetErrorCode(), "code": 4})
			return
		}
		if relayInfo.RelayMode == relayconstant.RelayModeSwapFace {
			mjErr = relay.RelaySwapFace(c, relayInfo)
		} else {
			mjErr = relay.RelayMidjourneySubmit(c, relayInfo)
		}
		if mjErr != nil {
			pluginErr = types.NewErrorWithStatusCode(errors.New(mjErr.Description), types.ErrorCodeBadResponse, http.StatusBadRequest)
		}
	}
	//err = relayMidjourneySubmit(c, relayMode)
	log.Println(mjErr)
	if mjErr != nil {
		statusCode := http.StatusBadRequest
		if mjErr.Code == 30 {
			mjErr.Result = "当前分组负载已饱和，请稍后再试，或升级账户以提升服务质量。"
			statusCode = http.StatusTooManyRequests
		}
		c.JSON(statusCode, gin.H{
			"description": fmt.Sprintf("%s %s", mjErr.Description, mjErr.Result),
			"type":        "upstream_error",
			"code":        mjErr.Code,
		})
		channelId := c.GetInt("channel_id")
		logger.LogError(c, fmt.Sprintf("relay error (channel #%d, status code %d): %s", channelId, statusCode, fmt.Sprintf("%s %s", mjErr.Description, mjErr.Result)))
	}
}

func RelayNotImplemented(c *gin.Context) {
	err := types.OpenAIError{
		Message: "API not implemented",
		Type:    "new_api_error",
		Param:   "",
		Code:    "api_not_implemented",
	}
	c.JSON(http.StatusNotImplemented, gin.H{
		"error": err,
	})
}

func RelayNotFound(c *gin.Context) {
	err := types.OpenAIError{
		Message: fmt.Sprintf("Invalid URL (%s %s)", c.Request.Method, c.Request.URL.Path),
		Type:    "invalid_request_error",
		Param:   "",
		Code:    "",
	}
	c.JSON(http.StatusNotFound, gin.H{
		"error": err,
	})
}

func RelayTaskFetch(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, &taskdto.TaskError{
			Code:       "gen_relay_info_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}
	if taskErr := relay.RelayTaskFetch(c, relayInfo.RelayMode); taskErr != nil {
		respondTaskError(c, taskErr)
	}
}

func RelayTask(c *gin.Context) {
	relayInfo, err := relaycommon.GenRelayInfo(c, types.RelayFormatTask, nil, nil)
	if err != nil {
		c.JSON(http.StatusInternalServerError, &taskdto.TaskError{
			Code:       "gen_relay_info_failed",
			Message:    err.Error(),
			StatusCode: http.StatusInternalServerError,
		})
		return
	}

	if taskErr := relay.ResolveOriginTask(c, relayInfo); taskErr != nil {
		respondTaskError(c, taskErr)
		return
	}

	outcome, taskErr := executeTaskSubmission(c, relayInfo)
	if taskErr != nil {
		if !c.Writer.Written() {
			respondTaskError(c, taskErr)
		}
		return
	}
	if outcome.Result.Plugin != nil && !c.Writer.Written() {
		presentBoundPluginTask(c, outcome.Task)
	}
}

type taskSubmissionOutcome struct {
	Result    *relay.TaskSubmitResult
	Task      *model.Task
	RelayInfo *relaycommon.RelayInfo
}

func executeTaskSubmission(c *gin.Context, relayInfo *relaycommon.RelayInfo) (outcome *taskSubmissionOutcome, taskErr *taskdto.TaskError) {
	durable := false
	var result *relay.TaskSubmitResult
	format := types.RelayFormat(types.RelayFormatTask)
	if pinned, ok := common.GetContextKeyType[jsplugin.PinnedEndpoint](c, jsplugin.ContextKeyPinnedEndpoint); ok && (pinned.Protocol == string(types.RelayFormatOpenAIResponses) || pinned.Protocol == jsplugin.ProtocolOpenAIImage) {
		format = types.RelayFormat(pinned.Protocol)
	}
	ingressModel := relayInfo.OriginModelName
	if ingressModel == "" {
		ingressModel = common.GetContextKeyString(c, constant.ContextKeyOriginalModel)
	}
	changed, steps, record, ingressErr := requestplugin.SubmitIngress(c, format, ingressModel)
	relayInfo.SetRequestPluginIngress(steps, record)
	defer func() { requestplugin.Report(c, format, relayInfo, record, taskReportError(taskErr)) }()
	if ingressErr != nil {
		service.RecordRelayErrorLog(c, 0, ingressErr, relayInfo)
		return nil, requestplugin.TaskError(ingressErr)
	}
	if changed {
		if taskErr = middleware.RefreshTaskPluginRequest(c); taskErr != nil {
			return nil, taskErr
		}
	}
	defer func() {
		if !c.Writer.Written() && !durable && taskErr != nil && relayInfo.Billing != nil {
			relayInfo.Billing.Refund(c)
		}
	}()

	retryParam := &service.RetryParam{
		Ctx:         c,
		TokenGroup:  relayInfo.TokenGroup,
		ModelName:   relayInfo.OriginModelName,
		RequestPath: c.Request.URL.Path,
		Retry:       common.GetPointer(0),
	}

	for ; retryParam.GetRetry() <= common.RetryTimes; retryParam.IncreaseRetry() {
		common.ClearCodexDispatchDiagnostic(c)
		common.ClearCodexUpstreamError(c)
		common.ClearUpstreamTransportError(c)
		var channel *model.Channel

		if lockedCh, ok := relayInfo.LockedChannel.(*model.Channel); ok && lockedCh != nil {
			channel = lockedCh
			if retryParam.GetRetry() > 0 {
				if setupErr := middleware.SetupContextForSelectedChannel(c, channel, relayInfo.OriginModelName); setupErr != nil {
					if setupErr.GetErrorCode() == mediainput.DisabledCode {
						return nil, requestplugin.TaskError(setupErr)
					}
					taskErr = service.TaskErrorWrapperLocal(setupErr.Err, "setup_locked_channel_failed", http.StatusInternalServerError)
					break
				}
			}
		} else {
			var channelErr *types.NewAPIError
			channel, channelErr = getChannel(c, relayInfo, retryParam)
			if channelErr != nil {
				if channelErr.GetErrorCode() == mediainput.DisabledCode {
					return nil, requestplugin.TaskError(channelErr)
				}
				logger.LogError(c, channelErr.Error())
				taskErr = service.TaskErrorWrapperLocal(channelErr.Err, "get_channel_failed", http.StatusInternalServerError)
				break
			}
		}

		addUsedChannel(c, channel.Id)
		bodyStorage, bodyErr := common.GetBodyStorage(c)
		if bodyErr != nil {
			if common.IsRequestBodyTooLargeError(bodyErr) || errors.Is(bodyErr, common.ErrRequestBodyTooLarge) {
				taskErr = service.TaskErrorWrapperLocal(bodyErr, "read_request_body_failed", http.StatusRequestEntityTooLarge)
			} else {
				taskErr = service.TaskErrorWrapperLocal(bodyErr, "read_request_body_failed", http.StatusBadRequest)
			}
			break
		}
		c.Request.Body = io.NopCloser(bodyStorage)

		if err := mediainput.Check(c); err != nil {
			return nil, requestplugin.TaskError(err)
		}
		result, taskErr = relay.RelayTaskSubmit(c, relayInfo)
		if taskErr == nil {
			break
		}

		if requestplugin.Stopped(taskErr) {
			service.RecordRelayErrorLog(c, channel.Id, taskReportError(taskErr), relayInfo)
			break
		}
		if !taskErr.LocalError {
			processChannelError(c,
				*types.NewChannelError(channel.Id, channel.Type, channel.Name, channel.ChannelInfo.IsMultiKey,
					common.GetContextKeyString(c, constant.ContextKeyChannelKey), channel.GetAutoBan()),
				types.NewOpenAIError(taskErr.Error, types.ErrorCodeBadResponseStatusCode, taskErr.StatusCode))
		}

		if !shouldRetryTaskRelay(c, channel.Id, taskErr, common.RetryTimes-retryParam.GetRetry()) {
			break
		}
	}

	useChannel := c.GetStringSlice("use_channel")
	if len(useChannel) > 1 {
		retryLogStr := fmt.Sprintf("重试：%s", strings.Trim(strings.Join(strings.Fields(fmt.Sprint(useChannel)), "->"), "[]"))
		logger.LogInfo(c, retryLogStr)
	}

	// ── 成功：结算 + 日志 + 插入任务 ──
	if taskErr == nil {
		if result.Plugin == nil {
			if settleErr := service.SettleBilling(c, relayInfo, result.Quota); settleErr != nil {
				common.SysError("settle task billing error: " + settleErr.Error())
			}
			service.LogTaskConsumption(c, relayInfo)
		}

		task := model.InitTask(result.Platform, relayInfo)
		task.PrivateData.UpstreamTaskID = result.UpstreamTaskID
		task.PrivateData.BillingSource = relayInfo.BillingSource
		task.PrivateData.SubscriptionId = relayInfo.SubscriptionId
		task.PrivateData.TokenId = relayInfo.TokenId
		task.PrivateData.NodeName = common.NodeName
		task.PrivateData.BillingContext = &model.TaskBillingContext{
			ModelPrice:      relayInfo.PriceData.ModelPrice,
			GroupRatio:      relayInfo.PriceData.GroupRatioInfo.GroupRatio,
			ModelRatio:      relayInfo.PriceData.ModelRatio,
			OtherRatios:     relayInfo.PriceData.OtherRatios(),
			OriginModelName: relayInfo.OriginModelName,
			PerCallBilling:  common.StringsContains(constant.TaskPricePatches, relayInfo.OriginModelName) || relayInfo.PriceData.UsePrice,
		}
		task.Quota = result.Quota
		task.Data = result.TaskData
		task.Action = relayInfo.Action
		task.PrivateData.RequestPlugins = requestplugin.TaskReport(c, relayInfo)
		if plugin := result.Plugin; plugin != nil {
			task.PrivateData.BillingContext.TaskUsageSnapshot = relayInfo.TieredBillingSnapshot
			_, sourceHash := plugin.SourceSnapshot()
			task.PrivateData.Execution = &model.TaskExecutionSnapshot{RequestID: c.GetString(common.RequestIdKey), RequestPath: c.Request.URL.Path, TaskPlugin: &model.TaskPluginSnapshot{SourceHash: sourceHash, Key: plugin.Meta.Key, Name: plugin.Meta.Name, Version: plugin.Meta.Version, APIVersion: plugin.Meta.APIVersion}}
			task.PrivateData.PluginState = plugin.Receipt.PluginState
			if credential, ok := jsplugin.ParseCredential(relayInfo.ApiKey); ok {
				task.PrivateData.CredentialAccount = credential.AccountID
			} else {
				task.PrivateData.Key = relayInfo.ApiKey
			}
			if immediate := plugin.Receipt.Immediate; immediate != nil {
				task.Status = model.TaskStatus(immediate.Status)
				task.Progress = immediate.Progress
				task.PrivateData.ResultURL = immediate.Url
				task.FailReason = immediate.Reason
				if task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure {
					task.FinishTime = time.Now().Unix()
					task.Progress = "100%"
				}
			}
		}
		if insertErr := task.Insert(); insertErr != nil {
			common.SysError("insert task error: " + insertErr.Error())
			if result.Plugin != nil {
				if c.Writer.Written() {
					if err := service.SettleBilling(c, relayInfo, result.Quota); err != nil {
						common.SysError("settle streamed task: " + err.Error())
					} else {
						service.LogTaskConsumption(c, relayInfo)
					}
				}
				taskErr = service.TaskErrorWrapperLocal(errors.New("could not persist plugin task"), "task_insert_failed", http.StatusInternalServerError)
				return nil, taskErr
			}
		}
		durable = true
		requestplugin.TaskCreated(c)
		if result.Plugin != nil {
			if task.Status == model.TaskStatusSuccess || task.Status == model.TaskStatusFailure {
				defer requestplugin.ReportTask(task)
			}
			if settleErr := service.SettleBilling(c, relayInfo, result.Quota); settleErr != nil {
				common.SysError("settle plugin task billing: " + settleErr.Error())
				return nil, service.TaskErrorWrapperLocal(errors.New("failed to settle task billing"), "task_settlement_failed", http.StatusInternalServerError)
			}
			service.LogTaskConsumption(c, relayInfo)
			if task.Status == model.TaskStatusFailure {
				service.RefundTaskQuota(c, task, task.FailReason)
			}

		}
		return &taskSubmissionOutcome{Result: result, Task: task, RelayInfo: relayInfo}, nil
	}
	return nil, taskErr
}

// respondTaskError 统一输出 Task 错误响应（含 429 限流提示改写）
func respondTaskError(c *gin.Context, taskErr *taskdto.TaskError) {
	if taskErr.StatusCode == http.StatusTooManyRequests {
		taskErr.Message = "当前分组上游负载已饱和，请稍后再试"
	}
	c.JSON(taskErr.StatusCode, taskErr)
}

func shouldRetryTaskRelay(c *gin.Context, channelId int, taskErr *taskdto.TaskError, retryTimes int) bool {
	if taskErr == nil || taskErr.NoRetry || c.Writer.Written() {
		return false
	}
	if service.ShouldSkipRetryAfterChannelAffinityFailure(c) {
		return false
	}
	if retryTimes <= 0 {
		return false
	}
	if _, ok := c.Get("specific_channel_id"); ok {
		return false
	}
	if taskErr.StatusCode == http.StatusTooManyRequests {
		return true
	}
	if taskErr.StatusCode == 307 {
		return true
	}
	if taskErr.StatusCode/100 == 5 {
		// 超时不重试
		if operation_setting.IsAlwaysSkipRetryStatusCode(taskErr.StatusCode) {
			return false
		}
		return true
	}
	if taskErr.StatusCode == http.StatusBadRequest {
		return false
	}
	if taskErr.StatusCode == 408 {
		// azure处理超时不重试
		return false
	}
	if taskErr.LocalError {
		return false
	}
	if taskErr.StatusCode/100 == 2 {
		return false
	}
	return true
}

// RelayTaskPluginEndpoint keeps unclaimed shared-endpoint traffic on its
// existing handler while claimed requests enter the generation-pinned
// host-owned protocol bridge.
func RelayTaskPluginEndpoint(c *gin.Context, fallback gin.HandlerFunc) {
	if _, ok := c.Get(jsplugin.ContextKeyPinnedEndpoint); ok {
		middleware.PrepareTaskPluginEndpoint()(c)
		if c.IsAborted() {
			return
		}
	}
	pinnedValue, exists := c.Get(jsplugin.ContextKeyPinnedEndpoint)
	if !exists {
		fallback(c)
		return
	}
	pinned, ok := pinnedValue.(jsplugin.PinnedEndpoint)
	if !ok || pinned.Plugin == nil || pinned.Generation == nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": gin.H{
				"message": "Task protocol request failed",
				"type":    "new_api_error",
				"code":    "task_protocol_error",
			},
		})
		return
	}
	switch pinned.Protocol {
	case "openai_responses":
		serveTaskPluginProtocol(c, pinned, defaultPluginProtocolBridgeDeps())
	case jsplugin.ProtocolOpenAIImage:
		serveTaskPluginImageProtocol(c, pinned, defaultPluginProtocolBridgeDeps())
	default:
		fallback(c)
	}
}

// taskReportError is the error a task submission's client received, as the
// request plugins' report record shows it; nil when it succeeded.
func taskReportError(taskErr *taskdto.TaskError) *types.NewAPIError {
	if taskErr == nil {
		return nil
	}
	err := taskErr.Error
	if err == nil {
		err = errors.New(taskErr.Message)
	}
	return types.NewErrorWithStatusCode(err, types.ErrorCode(taskErr.Code), taskErr.StatusCode)
}

// taskSubmissionAPIError adapts a task error for the shared relay error paths.
// TaskError.Error is nil for many local rejections, so fall back to the message.
func taskSubmissionAPIError(taskErr *taskdto.TaskError) *types.NewAPIError {
	err := taskErr.Error
	if err == nil {
		err = errors.New(taskErr.Message)
	}
	return types.NewOpenAIError(err, types.ErrorCodeBadResponseStatusCode, taskErr.StatusCode)
}

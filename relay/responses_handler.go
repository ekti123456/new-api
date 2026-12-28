package relay

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func ResponsesHelper(c *gin.Context, info *relaycommon.RelayInfo) (newAPIError *types.NewAPIError) {
	info.InitChannelMeta(c)
	info.RuntimeHeadersOverride = nil
	info.ResponsesHistory = nil
	info.CodexCacheCompaction = false
	info.UseRuntimeHeadersOverride = false
	if info.RelayMode == relayconstant.RelayModeResponsesCompact &&
		!common.IsResponsesCompactAPIType(info.ApiType) {
		return types.NewErrorWithStatusCode(
			fmt.Errorf("unsupported endpoint %q for api type %d", "/v1/responses/compact", info.ApiType),
			types.ErrorCodeInvalidRequest,
			http.StatusBadRequest,
			types.ErrOptionWithSkipRetry(),
		)
	}

	var responsesReq *dto.OpenAIResponsesRequest
	switch req := info.Request.(type) {
	case *dto.OpenAIResponsesRequest:
		responsesReq = req
	case *dto.OpenAIResponsesCompactionRequest:
		// Only fields documented for POST /v1/responses/compact are forwarded:
		// model, input, image, instructions, previous_response_id, prompt_cache_key,
		// prompt_cache_options, prompt_cache_retention, service_tier. Codex
		// client_metadata is also preserved as transport metadata so downstream
		// session affinity remains consistent.
		// Undocumented Codex-parity fields (tools, reasoning, text) are parsed
		// for client compatibility but intentionally not sent upstream.
		clientMetadata := req.ClientMetadata
		if !relaychannel.IsCodex2APIPolicyDestination(info.ChannelBaseUrl, info.ApiKey) {
			clientMetadata = nil
		}
		responsesReq = &dto.OpenAIResponsesRequest{
			Model:                req.Model,
			Input:                req.Input,
			Image:                req.Image,
			Instructions:         req.Instructions,
			PreviousResponseID:   req.PreviousResponseID,
			ParallelToolCalls:    req.ParallelToolCalls,
			ServiceTier:          req.ServiceTier,
			PromptCacheKey:       req.PromptCacheKey,
			PromptCacheOptions:   req.PromptCacheOptions,
			PromptCacheRetention: req.PromptCacheRetention,
			ClientMetadata:       clientMetadata,
		}
	default:
		return types.NewErrorWithStatusCode(
			fmt.Errorf("invalid request type, expected dto.OpenAIResponsesRequest or dto.OpenAIResponsesCompactionRequest, got %T", info.Request),
			types.ErrorCodeInvalidRequest,
			http.StatusBadRequest,
			types.ErrOptionWithSkipRetry(),
		)
	}

	request, err := common.DeepCopy(responsesReq)
	if err != nil {
		return types.NewError(fmt.Errorf("failed to copy request to GeneralOpenAIRequest: %w", err), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}

	err = helper.ModelMappedHelper(c, info, request)
	if err != nil {
		return types.NewError(err, types.ErrorCodeChannelModelMappedError, types.ErrOptionWithSkipRetry())
	}

	adaptor := GetAdaptor(info.ApiType)
	if adaptor == nil {
		return types.NewError(fmt.Errorf("invalid api type: %d", info.ApiType), types.ErrorCodeInvalidApiType, types.ErrOptionWithSkipRetry())
	}
	adaptor.Init(info)
	var requestBody io.Reader
	trackHistory := relaychannel.IsCodex2APIPolicyDestination(info.ChannelBaseUrl, info.ApiKey)
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.PassThroughBodyEnabled {
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			return types.NewError(err, types.ErrorCodeReadRequestBodyFailed, types.ErrOptionWithSkipRetry())
		}
		switch info.ChannelType {
		case constant.ChannelTypeOpenAI, constant.ChannelTypeNewAPI, constant.ChannelTypeSub2API:
			if len(info.ParamOverride) != 0 {
				if err := relaycommon.ApplyRawProtocolHeaderPassthrough(info, operation_setting.CodexCLIRequestHeaders(), storage.Bytes); err != nil {
					return newAPIErrorFromParamOverride(err)
				}
			}
		}
		body, closer, pluginErr := responsesPassThroughBody(c, info, storage)
		if pluginErr != nil {
			return pluginErr
		}
		defer closer.Close()
		if trackHistory {
			info.ResponsesHistory = responsesHistoryCounts(responsesReq.Input, nil, true)
			// Inspect the already parsed fields. Do not read, seek or rebuild
			// the signed passthrough body for cache statistics.
			info.CodexCacheCompaction = responsesInputCompaction(responsesReq.Input, responsesReq.ClientMetadata)
		}
		requestBody = body
	} else {
		convertedRequest, err := adaptor.ConvertOpenAIResponsesRequest(c, info, *request)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}
		relaycommon.AppendRequestConversionFromRequest(info, convertedRequest)
		jsonData, err := common.Marshal(convertedRequest)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}

		// remove disabled fields for OpenAI Responses API
		jsonData, err = relaycommon.RemoveDisabledFields(jsonData, info.ChannelOtherSettings, info.ChannelSetting.PassThroughBodyEnabled)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}

		jsonData, pluginErr := requestplugin.OutboundWithImageScope(c, info, jsonData, relaychannel.Codex2ImageScope)
		if pluginErr != nil {
			return pluginErr
		}
		if len(info.ParamOverride) > 0 {
			jsonData, err = applyResponsesHTTPParamOverrides(jsonData, convertedRequest, info)
			if err != nil {
				return newAPIErrorFromParamOverride(err)
			}
		}
		if pluginErr := requestplugin.Egress(c, info, jsonData); pluginErr != nil {
			return pluginErr
		}

		if trackHistory {
			info.ResponsesHistory = responsesHistoryCounts(responsesReq.Input, jsonData, false)
			info.CodexCacheCompaction = responsesWireCompaction(jsonData)
		}
		logger.LogDebug(c, "requestBody: %s", jsonData)
		body, size, closer, err := relaycommon.NewOutboundJSONBody(jsonData)
		if err != nil {
			return types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
		}
		defer closer.Close()
		jsonData = nil
		info.UpstreamRequestBodySize = size
		requestBody = body
	}

	var httpResp *http.Response
	resp, err := adaptor.DoRequest(c, info, requestBody)
	if err != nil {
		if errors.Is(err, relaychannel.ErrSWDeliveryClaimed) {
			return types.NewErrorWithStatusCode(relaychannel.ErrSWDeliveryClaimed, types.ErrorCodeInvalidRequest, http.StatusConflict, types.ErrOptionWithSkipRetry())
		}
		return types.NewOpenAIError(err, types.ErrorCodeDoRequestFailed, http.StatusInternalServerError)
	}

	statusCodeMappingStr := c.GetString("status_code_mapping")

	if resp != nil {
		httpResp = resp.(*http.Response)
		if trackHistory && httpResp.Request != nil && !info.CodexCacheCompaction {
			// Use the effective header after channel overrides, not a header
			// the client supplied but the selected channel removed.
			info.CodexCacheCompaction = responsesTurnCompaction(httpResp.Request.Header.Get("X-Codex-Turn-Metadata"))
		}

		if relaychannel.SWDeliveryUnconfirmed(httpResp) {
			_ = httpResp.Body.Close()
			return types.NewErrorWithStatusCode(errors.New("response delivery confirmation unavailable"), types.ErrorCodeBadResponse, http.StatusBadGateway, types.ErrOptionWithSkipRetry())
		}
		if httpResp.StatusCode != http.StatusOK {
			newAPIError = service.RelayErrorHandler(c.Request.Context(), httpResp, false)
			// reset status code 重置状态码
			service.ResetStatusCode(newAPIError, statusCodeMappingStr)
			return newAPIError
		}
	}

	settled := false
	defer func() { relaychannel.FinishSWDelivery(c, info, httpResp, settled) }()
	usage, newAPIError := adaptor.DoResponse(c, httpResp, info)
	if newAPIError != nil {
		// reset status code 重置状态码
		service.ResetStatusCode(newAPIError, statusCodeMappingStr)
		return newAPIError
	}

	if relaychannel.SWDeliveryRestored(httpResp) {
		// The first attempt settled its confirmed usage. Do not record the
		// same usage, tool charges, or cache metrics a second time.
		if info.Billing != nil {
			info.Billing.Refund(c)
		}
		logger.LogInfo(c, "Codex2 response redelivered without a new generation")
		return nil
	}
	usageDto := usage.(*dto.Usage)
	if info.RelayMode == relayconstant.RelayModeResponsesCompact {
		originModelName := info.OriginModelName
		originPriceData := info.PriceData

		_, err := helper.ModelPriceHelper(c, info, info.GetEstimatePromptTokens(), &types.TokenCountMeta{})
		if err != nil {
			info.OriginModelName = originModelName
			info.PriceData = originPriceData
			return types.NewError(err, types.ErrorCodeModelPriceError, types.ErrOptionWithSkipRetry(), types.ErrOptionWithStatusCode(http.StatusBadRequest))
		}
		service.PostTextConsumeQuota(c, info, usageDto, nil)

		info.OriginModelName = originModelName
		info.PriceData = originPriceData
		return nil
	}

	if strings.HasPrefix(info.OriginModelName, "gpt-4o-audio") {
		service.PostAudioConsumeQuota(c, info, usageDto, "")
	} else {
		service.PostTextConsumeQuota(c, info, usageDto, nil)
		settled = true
	}
	return nil
}

// A downstream gateway may translate this HTTP request to a shared WebSocket.
// Keep the client's choice of operation through channel overrides on that hop.
func applyResponsesHTTPParamOverrides(body []byte, converted any, info *relaycommon.RelayInfo) ([]byte, error) {
	out, err := relaycommon.ApplyParamOverrideWithRelayInfo(body, info)
	if err != nil || info.RelayMode != relayconstant.RelayModeResponses {
		return out, err
	}
	if _, explicit := info.ParamOverride["generate"]; !explicit && info.ParamOverride["operations"] == nil {
		return out, nil
	}
	var generate *bool
	switch r := converted.(type) {
	case dto.OpenAIResponsesRequest:
		generate = r.Generate
	case *dto.OpenAIResponsesRequest:
		generate = r.Generate
	default:
		return out, nil // The adaptor produced another provider's request schema.
	}
	if generate == nil {
		if !bytes.Contains(out, []byte(`"generate"`)) {
			return out, nil
		}
		return sjson.DeleteBytes(out, "generate")
	}
	v := gjson.GetBytes(out, "generate")
	if v.Type == gjson.True && *generate || v.Type == gjson.False && !*generate {
		return out, nil
	}
	return sjson.SetBytes(out, "generate", *generate)
}

func ConsumeResponsesQuota(c *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage) {
	if strings.HasPrefix(info.OriginModelName, "gpt-4o-audio") {
		service.PostAudioConsumeQuota(c, info, usage, "")
		return
	}
	service.PostTextConsumeQuota(c, info, usage, nil)
}

// Count arrays in place. A raw passthrough never needs a second body read.
func responsesHistoryCounts(input, wire []byte, pass bool) *relaycommon.ResponsesHistoryCounts {
	if len(input) == 0 {
		return nil
	}
	count := gjson.GetBytes(input, "#")
	if count.Type != gjson.Number {
		return nil
	}
	received := int(count.Int())
	sent := received
	if !pass {
		actual := gjson.GetBytes(wire, "input.#")
		if actual.Type != gjson.Number {
			return nil
		}
		sent = int(actual.Int())
	}
	return &relaycommon.ResponsesHistoryCounts{Received: received, Forwarded: sent, PassThrough: pass}
}

package relay

import (
	"fmt"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
)

// PrepareResponsesRequest applies the same model, conversion and channel rules
// for HTTP and WebSocket requests. The caller closes closer after the attempt;
// passthrough bodies remain owned by the incoming request's BodyStorage.
// The returned adaptor retains route/conversion state for DoRequest/DoResponse.
func PrepareResponsesRequest(c *gin.Context, info *relaycommon.RelayInfo, req *dto.OpenAIResponsesRequest) (relaychannel.Adaptor, io.Reader, io.Closer, *types.NewAPIError) {
	info.InitChannelMeta(c)
	// Header operations belong to one attempt. A retry must use the newly
	// selected channel's overrides, not the previous attempt's resolved map.
	info.RuntimeHeadersOverride = nil
	info.UseRuntimeHeadersOverride = false
	var forwardedHeaders []string
	if info.ChannelType == constant.ChannelTypeOpenAI || info.ChannelType == constant.ChannelTypeNewAPI || info.ChannelType == constant.ChannelTypeSub2API {
		forwardedHeaders = operation_setting.CodexCLIRequestHeaders()
	}
	if c.GetBool("responses_websocket") {
		// Responses WS feature negotiation belongs to the new upstream handshake.
		// Do not forward hop-by-hop Sec-WebSocket-* fields from the client socket.
		forwardedHeaders = append(forwardedHeaders, "OpenAI-Beta")
	}
	if len(forwardedHeaders) > 0 {
		// Seed the normal override pipeline so explicit channel overrides and
		// delete_header operations still win. This also runs for raw passthrough,
		// which intentionally bypasses body/affinity parameter transformations.
		headers := maps.Clone(info.HeadersOverride)
		if headers == nil {
			headers = make(map[string]any)
		}
		for _, name := range forwardedHeaders {
			if c.Request.Header.Get(name) == "" {
				continue
			}
			overridden := false
			for key := range headers {
				if strings.EqualFold(strings.TrimSpace(key), name) {
					overridden = true
					break
				}
			}
			if !overridden {
				headers[name] = "{client_header:" + name + "}"
			}
		}
		info.HeadersOverride = headers
	}
	if info.RelayMode == relayconstant.RelayModeResponsesCompact &&
		!common.IsResponsesCompactAPIType(info.ApiType) {
		return nil, nil, nil, types.NewErrorWithStatusCode(
			fmt.Errorf("unsupported endpoint %q for api type %d", "/v1/responses/compact", info.ApiType),
			types.ErrorCodeInvalidRequest,
			http.StatusBadRequest,
			types.ErrOptionWithSkipRetry(),
		)
	}

	request, err := common.DeepCopy(req)
	if err != nil {
		return nil, nil, nil, types.NewError(fmt.Errorf("failed to copy responses request: %w", err), types.ErrorCodeInvalidRequest, types.ErrOptionWithSkipRetry())
	}
	if err := helper.ModelMappedHelper(c, info, request); err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeChannelModelMappedError, types.ErrOptionWithSkipRetry())
	}

	adaptor := GetAdaptor(info.ApiType)
	if adaptor == nil {
		return nil, nil, nil, types.NewError(fmt.Errorf("invalid api type: %d", info.ApiType), types.ErrorCodeInvalidApiType, types.ErrOptionWithSkipRetry())
	}
	adaptor.Init(info)
	if model_setting.GetGlobalSettings().PassThroughRequestEnabled || info.ChannelSetting.PassThroughBodyEnabled {
		storage, err := common.GetBodyStorage(c)
		if err != nil {
			return nil, nil, nil, types.NewError(err, types.ErrorCodeReadRequestBodyFailed, types.ErrOptionWithSkipRetry())
		}
		body, closer, apiErr := responsesPassThroughBody(c, info, storage)
		if apiErr != nil {
			return nil, nil, nil, apiErr
		}
		return adaptor, body, closer, nil
	}

	convertedRequest, err := adaptor.ConvertOpenAIResponsesRequest(c, info, *request)
	if err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	relaycommon.AppendRequestConversionFromRequest(info, convertedRequest)
	jsonData, err := common.Marshal(convertedRequest)
	if err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	jsonData, err = relaycommon.RemoveDisabledFields(jsonData, info.ChannelOtherSettings, info.ChannelSetting.PassThroughBodyEnabled)
	if err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	jsonData, pluginErr := applyRelayRequestOverrides(c, info, jsonData)
	if pluginErr != nil {
		return nil, nil, nil, pluginErr
	}

	logger.LogDebug(c, "requestBody: %s", jsonData)
	body, size, closer, err := relaycommon.NewOutboundJSONBody(jsonData)
	if err != nil {
		return nil, nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	info.UpstreamRequestBodySize = size
	return adaptor, body, closer, nil
}

func responsesPassThroughBody(c *gin.Context, info *relaycommon.RelayInfo, storage common.BodyStorage) (io.Reader, io.Closer, *types.NewAPIError) {
	// Reset the previous attempt's length before signing a new channel's body.
	info.UpstreamRequestBodySize = storage.Size()
	flow := common.RequestTraffic(c)
	if flow != nil {
		flow.PendingCompression.Store(0)
	}
	changed, apiErr := requestplugin.ResponsesPassThrough(c, info, storage, relaychannel.Codex2ImageScope)
	if apiErr != nil {
		return nil, nil, apiErr
	}
	if changed == nil {
		body := common.ReaderOnly(storage)
		return body, io.NopCloser(body), nil
	}
	body, size, closer, err := relaycommon.NewOutboundJSONBody(changed)
	if err != nil {
		return nil, nil, types.NewError(err, types.ErrorCodeConvertRequestFailed, types.ErrOptionWithSkipRetry())
	}
	info.UpstreamRequestBodySize = size
	if flow != nil {
		flow.PendingCompression.Store(storage.Size() - size)
	}
	return body, closer, nil
}

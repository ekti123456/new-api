package openai

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
)

func OaiResponsesHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	// read response body
	var responsesResponse dto.OpenAIResponsesResponse
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	err = common.Unmarshal(responseBody, &responsesResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}
	if oaiError := responsesResponse.GetOpenAIError(); oaiError != nil && oaiError.Type != "" {
		return nil, types.WithOpenAIError(*oaiError, resp.StatusCode)
	}

	// 写入新的 response body
	service.IOCopyBytesGracefully(c, resp, responseBody)

	// compute usage
	usage := dto.Usage{}
	if responsesResponse.Usage != nil {
		usage.PromptTokens = responsesResponse.Usage.InputTokens
		usage.CompletionTokens = responsesResponse.Usage.OutputTokens
		usage.TotalTokens = responsesResponse.Usage.TotalTokens
		if responsesResponse.Usage.InputTokensDetails != nil {
			usage.PromptTokensDetails.CachedTokens = responsesResponse.Usage.InputTokensDetails.CachedTokens
			usage.PromptTokensDetails.CacheWriteTokens = responsesResponse.Usage.InputTokensDetails.CacheWriteTokens
		}
	}
	// Count actual tool invocations from Output (not tool declarations).
	for _, output := range responsesResponse.Output {
		switch output.Type {
		case dto.BuildInCallWebSearchCall:
			info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
		case dto.BuildInCallFileSearchCall:
			info.CountBillableToolCall(dto.BuildInCallFileSearchCall, "")
		case dto.BuildInCallFunctionCall:
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, output.Name)
		}
	}

	imageCounter := &relaycommon.ImageGenerationCallCounter{}
	if !relaycommon.IsNonBillableResponsesStatus(responsesResponse.Status) {
		for i := range responsesResponse.Output {
			idx := i
			imageCounter.Observe(&responsesResponse.Output[i], &idx)
		}
	}
	imageCounter.Commit(info)

	return &usage, nil
}

// Responses errors appear inside response.failed, inside error, or as the
// flat code/message payload on an error event.
func responsesStreamFailure(event *dto.ResponsesStreamResponse, data string) *types.NewAPIError {
	if event.Response != nil {
		if detail := event.Response.GetOpenAIError(); detail != nil && detail.Message != "" {
			return types.WithOpenAIError(*detail, http.StatusInternalServerError)
		}
	}
	var envelope struct {
		Error   *types.OpenAIError `json:"error"`
		Code    string             `json:"code"`
		Message string             `json:"message"`
	}
	if err := common.UnmarshalJsonStr(data, &envelope); err == nil {
		if envelope.Error != nil && envelope.Error.Message != "" {
			return types.WithOpenAIError(*envelope.Error, http.StatusInternalServerError)
		}
		if envelope.Message != "" {
			return types.WithOpenAIError(types.OpenAIError{Code: envelope.Code, Message: envelope.Message}, http.StatusInternalServerError)
		}
	}
	return types.NewOpenAIError(fmt.Errorf("upstream stream returned %s", event.Type), types.ErrorCodeBadResponse, http.StatusInternalServerError)
}

func interruptedResponsesStream() *types.NewAPIError {
	return types.WithOpenAIError(types.OpenAIError{
		Type: "upstream_error", Code: "upstream_stream_break",
		Message: "Upstream stream ended before the Responses terminal event",
	}, http.StatusBadGateway)
}

func OaiResponsesStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, "invalid response or response body")
		return nil, types.NewError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse)
	}

	defer service.CloseResponseBodyGracefully(resp)

	var usage = &dto.Usage{}
	upstreamUsageSeen := false
	usageSource := "missing"
	var responseTextBuilder strings.Builder
	imageCounter := &relaycommon.ImageGenerationCallCounter{}
	imageCommitted := false

	helper.StreamScannerHandler(c, resp, info, func(data string, sr *helper.StreamResult) {

		// 检查当前数据是否包含 completed 状态和 usage 信息
		var streamResponse dto.ResponsesStreamResponse
		if err := common.UnmarshalJsonStr(data, &streamResponse); err != nil {
			logger.LogError(c, "failed to unmarshal stream response: "+err.Error())
			sr.Error(err)
			return
		}
		terminal := false
		switch streamResponse.Type {
		case "response.completed", "response.done", "response.incomplete", "response.failed", "response.error", "error", "response.cancelled", "response.canceled":
			terminal = true
			responseStatus, incompleteReason := "", ""
			if streamResponse.Response != nil {
				_ = common.Unmarshal(streamResponse.Response.Status, &responseStatus)
				switch responseStatus {
				case "completed", "incomplete", "failed", "cancelled", "canceled":
				default:
					responseStatus = "unknown"
				}
				if streamResponse.Response.IncompleteDetails != nil {
					switch streamResponse.Response.IncompleteDetails.Reason {
					case "max_output_tokens", "content_filter":
						incompleteReason = streamResponse.Response.IncompleteDetails.Reason
					default:
						incompleteReason = "other"
					}
				}
				if streamResponse.Response.Usage != nil {
					upstreamUsageSeen = true
					usageSource = "upstream"
					if streamResponse.Response.Usage.InputTokens != 0 {
						usage.PromptTokens = streamResponse.Response.Usage.InputTokens
					}
					if streamResponse.Response.Usage.OutputTokens != 0 {
						usage.CompletionTokens = streamResponse.Response.Usage.OutputTokens
					}
					if streamResponse.Response.Usage.TotalTokens != 0 {
						usage.TotalTokens = streamResponse.Response.Usage.TotalTokens
					}
					if streamResponse.Response.Usage.InputTokensDetails != nil {
						usage.PromptTokensDetails.CachedTokens = streamResponse.Response.Usage.InputTokensDetails.CachedTokens
						usage.PromptTokensDetails.CacheWriteTokens = streamResponse.Response.Usage.InputTokensDetails.CacheWriteTokens
					}
				}
			}
			info.StreamStatus.ObserveTerminal(streamResponse.Type, responseStatus, incompleteReason)
		}
		switch streamResponse.Type {
		case "response.completed", "response.done":
			if streamResponse.Response != nil {
				if !imageCommitted {
					if relaycommon.IsNonBillableResponsesStatus(streamResponse.Response.Status) {
						imageCounter.Reset()
						imageCounter.Commit(info)
						imageCommitted = true
					} else {
						for i := range streamResponse.Response.Output {
							idx := i
							imageCounter.Observe(&streamResponse.Response.Output[i], &idx)
						}
						imageCounter.Commit(info)
						imageCommitted = true
					}
				}
			} else if !imageCommitted {
				imageCounter.Commit(info)
				imageCommitted = true
			}
		case "response.failed", "response.error", "error":
			if !imageCommitted {
				imageCounter.Reset()
				imageCounter.Commit(info)
				imageCommitted = true
			}
			failure := responsesStreamFailure(&streamResponse, data)
			sr.Stop(fmt.Errorf("upstream stream returned %s (%s): %s", streamResponse.Type, failure.GetErrorCode(), failure.Error()))
		case "response.incomplete", "response.cancelled", "response.canceled":
			if !imageCommitted {
				imageCounter.Reset()
				imageCounter.Commit(info)
				imageCommitted = true
			}
		case "response.output_text.delta":
			// 处理输出文本
			responseTextBuilder.WriteString(streamResponse.Delta)
		case dto.ResponsesOutputTypeItemDone:
			if streamResponse.Item != nil {
				switch streamResponse.Item.Type {
				case dto.BuildInCallWebSearchCall:
					info.CountBillableToolCall(dto.BuildInCallWebSearchCall, "")
				case dto.BuildInCallFileSearchCall:
					info.CountBillableToolCall(dto.BuildInCallFileSearchCall, "")
				case dto.BuildInCallFunctionCall:
					info.CountBillableToolCall(dto.BuildInCallFunctionCall, streamResponse.Item.Name)
				case dto.ResponsesOutputTypeImageGenerationCall:
					if !imageCommitted {
						imageCounter.Observe(streamResponse.Item, streamResponse.OutputIndex)
					}
				}
			}
		}

		writeErr := sendResponsesStreamData(c, streamResponse, data)
		if terminal {
			info.StreamStatus.RecordTerminalWrite(writeErr)
		}
		if writeErr != nil {
			sr.Stop(fmt.Errorf("failed to write responses stream event %s: %w", streamResponse.Type, writeErr))
			return
		}
		if terminal {
			sr.Done()
		}
	})

	// An SSE sentinel or a clean socket close does not prove the Responses
	// request finished. Keep any billable usage from a partially delivered reply.
	if info.StreamStatus.DeliverySnapshot().TerminalEvent == "" && c.Request.Context().Err() == nil {
		failure := interruptedResponsesStream()
		info.StreamStatus.RecordError(failure.Error())
		if !c.Writer.Written() {
			return nil, failure
		}
		if info.StreamStatus.EndReason != relaycommon.StreamEndReasonHandlerStop {
			if err := helper.WriteCommittedStreamError(c, types.RelayFormatOpenAIResponses, failure); err != nil {
				info.StreamStatus.RecordError(err.Error())
			}
		}
	}

	if !upstreamUsageSeen && usage.CompletionTokens == 0 {
		// 计算输出文本的 token 数量
		tempStr := responseTextBuilder.String()
		if len(tempStr) > 0 {
			// 非正常结束，使用输出文本的 token 数量
			completionTokens := service.CountTextToken(tempStr, info.UpstreamModelName)
			usage.CompletionTokens = completionTokens
			usageSource = "estimated"
		}
	}

	if !upstreamUsageSeen && usage.PromptTokens == 0 && usage.CompletionTokens != 0 {
		usage.PromptTokens = info.GetEstimatePromptTokens()
	}

	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	info.StreamStatus.SetUsageSource(usageSource)

	return usage, nil
}

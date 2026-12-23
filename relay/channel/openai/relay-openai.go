package openai

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/logger"
	"github.com/QuantumNous/new-api/relay/channel/openrouter"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func sendStreamData(c *gin.Context, info *relaycommon.RelayInfo, data string, forceFormat bool, thinkToContent bool) error {
	if data == "" {
		return nil
	}

	if !forceFormat && !thinkToContent {
		return helper.StringData(c, data)
	}

	var lastStreamResponse dto.ChatCompletionsStreamResponse
	if err := common.UnmarshalJsonStr(data, &lastStreamResponse); err != nil {
		return err
	}

	if !thinkToContent {
		return helper.ObjectData(c, lastStreamResponse)
	}

	hasThinkingContent := false
	hasContent := false
	var thinkingContent strings.Builder
	for _, choice := range lastStreamResponse.Choices {
		if len(choice.Delta.GetReasoningContent()) > 0 {
			hasThinkingContent = true
			thinkingContent.WriteString(choice.Delta.GetReasoningContent())
		}
		if len(choice.Delta.GetContentString()) > 0 {
			hasContent = true
		}
	}

	// Handle think to content conversion
	if info.ThinkingContentInfo.IsFirstThinkingContent {
		if hasThinkingContent {
			response := lastStreamResponse.Copy()
			for i := range response.Choices {
				// send `think` tag with thinking content
				response.Choices[i].Delta.SetContentString("<think>\n" + thinkingContent.String())
				response.Choices[i].Delta.ReasoningContent = nil
				response.Choices[i].Delta.Reasoning = nil
			}
			info.ThinkingContentInfo.IsFirstThinkingContent = false
			info.ThinkingContentInfo.HasSentThinkingContent = true
			return helper.ObjectData(c, response)
		}
	}

	if lastStreamResponse.Choices == nil || len(lastStreamResponse.Choices) == 0 {
		return helper.ObjectData(c, lastStreamResponse)
	}

	// Process each choice
	for i, choice := range lastStreamResponse.Choices {
		// Handle transition from thinking to content
		// only send `</think>` tag when previous thinking content has been sent
		if hasContent && !info.ThinkingContentInfo.SendLastThinkingContent && info.ThinkingContentInfo.HasSentThinkingContent {
			response := lastStreamResponse.Copy()
			for j := range response.Choices {
				response.Choices[j].Delta.SetContentString("\n</think>\n")
				response.Choices[j].Delta.ReasoningContent = nil
				response.Choices[j].Delta.Reasoning = nil
			}
			info.ThinkingContentInfo.SendLastThinkingContent = true
			helper.ObjectData(c, response)
		}

		// Convert reasoning content to regular content if any
		if len(choice.Delta.GetReasoningContent()) > 0 {
			lastStreamResponse.Choices[i].Delta.SetContentString(choice.Delta.GetReasoningContent())
			lastStreamResponse.Choices[i].Delta.ReasoningContent = nil
			lastStreamResponse.Choices[i].Delta.Reasoning = nil
		} else if !hasThinkingContent && !hasContent {
			// flush thinking content
			lastStreamResponse.Choices[i].Delta.ReasoningContent = nil
			lastStreamResponse.Choices[i].Delta.Reasoning = nil
		}
	}

	return helper.ObjectData(c, lastStreamResponse)
}

// Messages body passthrough skips request conversion, even though the OpenAI
// adaptor calls Chat Completions. Only a validated upstream receipt can resolve
// this ambiguity. Keep the client format and the outbound request untouched.
func recordChatReceiptFormat(c *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage) {
	if info.RelayFormat != types.RelayFormatClaude || info.GetChannelType() != constant.ChannelTypeOpenAI ||
		info.GetFinalRequestRelayFormat() != types.RelayFormatClaude || usage == nil ||
		info.UsagePendingReview || info.EmptyUpstreamResponse || common.GetContextKeyBool(c, constant.ContextKeyLocalCountTokens) {
		return
	}
	if usage.BillingUsage != nil || usage.UsageSemantic != "" || usage.UsageSource != "" ||
		usage.ClaudeCacheCreation5mTokens != 0 || usage.ClaudeCacheCreation1hTokens != 0 {
		return
	}
	info.FinalRequestRelayFormat = types.RelayFormatOpenAI
}

// Keep provider extensions and the original chunk identity when forwarding
// a verified Gemini Chat receipt. Change only the two placeholder counts.
func repairGeminiChatAliases(data []byte, usage *dto.Usage) ([]byte, error) {
	if usage == nil || usage.BillingUsage == nil || usage.BillingUsage.Source != dto.BillingUsageSourceGeminiChat {
		return data, nil
	}
	raw := gjson.GetBytes(data, "usage")
	if raw.Get("input_tokens").Raw != "0" || raw.Get("output_tokens").Raw != "0" {
		return data, nil
	}
	data, err := sjson.SetBytes(data, "usage.input_tokens", usage.PromptTokens)
	if err != nil {
		return nil, err
	}
	return sjson.SetBytes(data, "usage.output_tokens", usage.CompletionTokens)
}

func OaiStreamHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	if resp == nil || resp.Body == nil {
		logger.LogError(c, "invalid response or response body")
		return nil, types.NewOpenAIError(fmt.Errorf("invalid response"), types.ErrorCodeBadResponse, http.StatusInternalServerError)
	}

	defer service.CloseResponseBodyGracefully(resp)

	var text strings.Builder
	var tools int
	var last, receiptData string
	var created int64
	var fingerprint string
	model := info.UpstreamModelName
	final := chatReceipt{info: info}
	var messages *relayconvert.ResponseStreamState
	estimateMessages := false
	if info.RelayFormat == types.RelayFormatClaude {
		state, err := relayconvert.NewResponseStreamState(types.RelayFormatOpenAI, types.RelayFormatClaude, relayconvert.ResponseStreamOptions{Model: model})
		if err != nil {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponse, http.StatusInternalServerError)
		}
		messages = state
		estimateMessages = !requiresFinalUsage(info)
	}
	failure := scanOpenAIStream(c, resp, info, func(data string, sr *helper.StreamResult) {
		chunk := final.observe(data, false)
		if chunk == nil || final.failed {
			return
		}
		if chunk.Model != "" {
			model = chunk.Model
		}
		if chunk.Created != 0 {
			created = chunk.Created
		}
		if v := chunk.GetSystemFingerprint(); v != "" {
			fingerprint = v
		}
		if messages != nil {
			if len(chunk.Choices) == 0 {
				return
			}
			// Do not let a provisional count or finish_reason close Messages
			// before the scanner has checked the receipt and [DONE]. Deliver
			// every content delta now, including one on the finish frame.
			if estimateMessages {
				_ = ProcessStreamResponse(*chunk, &text, &tools)
			}
			if reason := chunk.Choices[0].FinishReason; reason != nil && *reason != "" {
				info.EnsureClaudeConvertInfo().FinishReason = *reason
				chunk.Choices[0].FinishReason = nil
			}
			chunk.Usage = nil
			events, err := relayconvert.ConvertStreamResponseChunk(c, info, messages, chunk)
			if err != nil {
				sr.Stop(err)
				return
			}
			if err := writeMessagesEvents(c, events); err != nil {
				info.StreamStatus.RecordTerminalWrite(err)
				sr.ClientGone(err)
			}
			return
		}
		if chunk.Usage != nil {
			if final.usage == chunk.Usage && len(chunk.Choices) == 0 {
				receiptData = data
			}
			if len(chunk.Choices) == 0 {
				return
			}
			// Forward the choice now. The final receipt is emitted once, after
			// checking the remaining tail, respecting include_usage=false.
			trimmed, err := sjson.Delete(data, "usage")
			if err != nil {
				final.reject("invalid chat usage envelope")
				return
			}
			data = trimmed
		}
		if info.RelayMode == relayconstant.RelayModeChatCompletions {
			_ = ProcessStreamResponse(*chunk, &text, &tools)
		} else if err := processTokenData(info.RelayMode, data, &text, &tools); err != nil {
			sr.Error(err)
			return
		}
		if info.RelayFormat != types.RelayFormatOpenAI {
			// Other format converters consume the final finish frame separately.
			data, last = last, data
			if data == "" {
				return
			}
		}
		if err := HandleStreamFormat(c, info, data, info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent); err != nil {
			info.StreamStatus.RecordTerminalWrite(err)
			sr.ClientGone(err)
		}
	}, final.readAfterCancel)
	if failure != nil {
		return nil, failure
	}

	usage, complete, gone := final.finish()
	// A verified receipt can survive a later EOF or a downstream disconnect.
	recordChatReceiptFormat(c, info, final.usage)
	if gone {
		return usage, nil
	}
	if !complete {
		return writeInterruptedChat(c, info, usage)
	}
	if usage == nil {
		usage = service.ResponseText2Usage(c, text.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		usage.CompletionTokens += tools * 7
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		info.StreamStatus.SetUsageSource("estimated")
	}
	defer helper.BeginStreamWrite(c)()
	if messages != nil {
		if !info.UsagePendingReview {
			info.EnsureClaudeConvertInfo().Usage = usage
		}
		events, err := relayconvert.FinalizeStreamResponse(c, info, messages)
		if err != nil || len(events) == 0 {
			info.StreamStatus.RecordError("missing Messages terminal")
			return writeInterruptedChat(c, info, usage)
		}
		info.StreamStatus.ObserveTerminal("chat.completion.done", "completed", "")
		writeErr := writeMessagesEvents(c, events)
		info.StreamStatus.RecordTerminalWrite(writeErr)
		if writeErr != nil && final.usage == nil {
			return service.PendingUsageReview(info), nil
		}
		return usage, nil
	}
	if info.RelayFormat != types.RelayFormatOpenAI {
		if last != "" {
			HandleFinalResponse(c, info, last, final.id, created, model, fingerprint, usage, final.usage != nil)
		}
		return usage, nil
	}
	info.StreamStatus.ObserveTerminal("chat.completion.done", "completed", "")
	var writeErr error
	if info.ShouldIncludeUsage && !info.UsagePendingReview {
		if receiptData != "" {
			payload, err := repairGeminiChatAliases(common.StringToByteSlice(receiptData), usage)
			if err != nil {
				return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
			}
			writeErr = sendStreamData(c, info, string(payload), info.ChannelSetting.ForceFormat, info.ChannelSetting.ThinkingToContent)
		} else {
			response := helper.GenerateFinalUsageResponse(final.id, created, model, *usage)
			response.SetSystemFingerprint(fingerprint)
			writeErr = helper.ObjectData(c, response)
		}
	}
	if writeErr == nil {
		writeErr = helper.StringData(c, "[DONE]")
	}
	info.StreamStatus.RecordTerminalWrite(writeErr)
	if writeErr != nil && final.usage == nil {
		return service.PendingUsageReview(info), nil
	}
	return usage, nil
}

func writeMessagesEvents(c *gin.Context, events []relayconvert.ResponseResult) error {
	for _, event := range events {
		msg, ok := event.Value.(*dto.ClaudeResponse)
		if !ok || msg == nil {
			return fmt.Errorf("unexpected Messages event %T", event.Value)
		}
		if err := helper.ClaudeData(c, *msg); err != nil {
			return err
		}
	}
	return nil
}

func OpenaiHandler(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response) (*dto.Usage, *types.NewAPIError) {
	defer service.CloseResponseBodyGracefully(resp)

	var simpleResponse dto.OpenAITextResponse
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeReadResponseBodyFailed, http.StatusInternalServerError)
	}
	logger.LogDebug(c, "upstream response body: %s", responseBody)
	// Unmarshal to simpleResponse
	if info.ChannelType == constant.ChannelTypeOpenRouter && info.ChannelOtherSettings.IsOpenRouterEnterprise() {
		// 尝试解析为 openrouter enterprise
		var enterpriseResponse openrouter.OpenRouterEnterpriseResponse
		err = common.Unmarshal(responseBody, &enterpriseResponse)
		if err != nil {
			return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
		if enterpriseResponse.Success {
			responseBody = enterpriseResponse.Data
		} else {
			logger.LogError(c, fmt.Sprintf("openrouter enterprise response success=false, data: %s", enterpriseResponse.Data))
			return nil, types.NewOpenAIError(fmt.Errorf("openrouter response success=false"), types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
		}
	}

	err = common.Unmarshal(responseBody, &simpleResponse)
	if err != nil {
		return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
	}

	if oaiError := simpleResponse.GetOpenAIError(); oaiError != nil && oaiError.Type != "" {
		return nil, types.WithOpenAIError(*oaiError, resp.StatusCode)
	}

	for _, choice := range simpleResponse.Choices {
		if choice.FinishReason == constant.FinishReasonContentFilter {
			common.SetContextKey(c, constant.ContextKeyAdminRejectReason, "openai_finish_reason=content_filter")
			break
		}
	}

	for _, choice := range simpleResponse.Choices {
		if choice.FinishReason == "length" || choice.FinishReason == constant.FinishReasonContentFilter {
			continue
		}
		for _, tc := range choice.Message.ParseToolCalls() {
			if !gjson.Valid(tc.Function.Arguments) {
				continue
			}
			info.CountBillableToolCall(dto.BuildInCallFunctionCall, tc.Function.Name)
		}
	}

	forceFormat := false
	if info.ChannelSetting.ForceFormat {
		forceFormat = true
	}

	usageModified := false
	rawUsage := gjson.GetBytes(responseBody, "usage")
	if !rawUsage.Exists() && !requiresFinalUsage(info) {
		var text strings.Builder
		for _, choice := range simpleResponse.Choices {
			text.WriteString(choice.Message.StringContent())
			text.WriteString(choice.Message.GetReasoningContent())
		}
		simpleResponse.Usage = *service.ResponseText2Usage(c, text.String(), info.UpstreamModelName, info.GetEstimatePromptTokens())
		usageModified = true
	} else if !service.NormalizeChatReceipt(rawUsage, &simpleResponse.Usage) {
		simpleResponse.Usage = *service.PendingUsageReview(info)
	} else {
		usageModified = !rawUsage.Get("prompt_tokens").Exists() || !rawUsage.Get("completion_tokens").Exists()
		applyUsagePostProcessing(info, &simpleResponse.Usage, responseBody)
		if simpleResponse.Usage.PromptTokensDetails.CachedTokens < 0 || simpleResponse.Usage.PromptTokensDetails.CachedTokens > simpleResponse.Usage.PromptTokens {
			simpleResponse.Usage = *service.PendingUsageReview(info)
		} else {
			recordChatReceiptFormat(c, info, &simpleResponse.Usage)
		}
	}

	switch info.RelayFormat {
	case types.RelayFormatOpenAI:
		if info.UsagePendingReview {
			responseBody, _ = sjson.DeleteBytes(responseBody, "usage")
		} else if usageModified {
			var bodyMap map[string]interface{}
			err = common.Unmarshal(responseBody, &bodyMap)
			if err != nil {
				return nil, types.NewOpenAIError(err, types.ErrorCodeBadResponseBody, http.StatusInternalServerError)
			}
			bodyMap["usage"] = simpleResponse.Usage
			responseBody, _ = common.Marshal(bodyMap)
		}
		if forceFormat && !info.UsagePendingReview {
			responseBody, err = common.Marshal(simpleResponse)
			if err != nil {
				return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
			}
		} else if !info.UsagePendingReview && !usageModified {
			responseBody, err = repairGeminiChatAliases(responseBody, &simpleResponse.Usage)
			if err != nil {
				return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
			}
		}
	case types.RelayFormatClaude:
		convertResult, err := relayconvert.ConvertResponse(c, info, types.RelayFormatClaude, &simpleResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		claudeRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = claudeRespStr
	case types.RelayFormatGemini:
		convertResult, err := relayconvert.ConvertResponse(c, info, types.RelayFormatGemini, &simpleResponse)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		geminiRespStr, err := common.Marshal(convertResult.Value)
		if err != nil {
			return nil, types.NewError(err, types.ErrorCodeBadResponseBody)
		}
		responseBody = geminiRespStr
	}

	service.IOCopyBytesGracefully(c, resp, responseBody)

	return &simpleResponse.Usage, nil
}

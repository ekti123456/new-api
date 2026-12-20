package oaichat

import (
	"strings"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/reasonmap"
	"github.com/QuantumNous/new-api/relaykit/relayconvert/convmeta"
	kitutil "github.com/QuantumNous/new-api/relaykit/relayconvert/kitutil"
	"github.com/samber/lo"
)

func generateStopBlock(index int) *dto.ClaudeResponse {
	return &dto.ClaudeResponse{
		Type:  "content_block_stop",
		Index: kitutil.GetPointer[int](index),
	}
}

func stopOpenBlocks(state *convmeta.ClaudeConvertInfo) []*dto.ClaudeResponse {
	if state == nil {
		return nil
	}
	switch state.LastMessagesType {
	case convmeta.LastMessageTypeText, convmeta.LastMessageTypeThinking:
		return []*dto.ClaudeResponse{generateStopBlock(state.Index)}
	case convmeta.LastMessageTypeTools:
		responses := make([]*dto.ClaudeResponse, 0, state.ToolCallMaxIndexOffset+1)
		for offset := 0; offset <= state.ToolCallMaxIndexOffset; offset++ {
			responses = append(responses, generateStopBlock(state.ToolCallBaseIndex+offset))
		}
		return responses
	default:
		return nil
	}
}

func buildClaudeUsageFromOpenAIUsage(oaiUsage *dto.Usage) *dto.ClaudeUsage {
	if oaiUsage == nil {
		return nil
	}
	if billingUsage := dto.CloneBillingUsage(oaiUsage.BillingUsage); billingUsage != nil && billingUsage.ClaudeUsage != nil {
		if billingUsage.Source == dto.BillingUsageSourceClaudeMessages || billingUsage.Semantic == dto.BillingUsageSemanticAnthropic {
			return billingUsage.ClaudeUsage
		}
	}
	billingUsage := dto.NewOpenAIChatBillingUsage(oaiUsage)
	if existingBillingUsage := dto.CloneBillingUsage(oaiUsage.BillingUsage); existingBillingUsage != nil && existingBillingUsage.OpenAIUsage != nil {
		if existingBillingUsage.Source == dto.BillingUsageSourceOAIChat ||
			existingBillingUsage.Source == dto.BillingUsageSourceOAIResponses ||
			existingBillingUsage.Semantic == dto.BillingUsageSemanticOpenAI {
			billingUsage = existingBillingUsage
		}
	}
	cacheCreation5m, cacheCreation1h := NormalizeCacheCreationSplit(
		oaiUsage.PromptTokensDetails.CachedCreationTokens,
		oaiUsage.ClaudeCacheCreation5mTokens,
		oaiUsage.ClaudeCacheCreation1hTokens,
	)
	cacheCreationTokens := oaiUsage.PromptTokensDetails.CacheCreationTokensTotal()
	inputTokens := oaiUsage.PromptTokens
	if oaiUsage.PromptTokensDetails.CacheWriteTokens > 0 {
		// OpenAI native cache-write usage counts cached and cache-write tokens
		// inside prompt_tokens, while Claude semantics reports input_tokens
		// excluding both. Both counts are unadjusted prefixes and may overlap,
		// so clamp a negative remainder at zero.
		inputTokens = oaiUsage.PromptTokens - oaiUsage.PromptTokensDetails.CachedTokens - cacheCreationTokens
		if inputTokens < 0 {
			inputTokens = 0
		}
	}
	usage := &dto.ClaudeUsage{
		InputTokens:              inputTokens,
		OutputTokens:             oaiUsage.CompletionTokens,
		CacheCreationInputTokens: cacheCreationTokens,
		CacheReadInputTokens:     oaiUsage.PromptTokensDetails.CachedTokens,
		BillingUsage:             billingUsage,
	}
	if cacheCreation5m > 0 || cacheCreation1h > 0 {
		usage.CacheCreation = &dto.ClaudeCacheCreationUsage{
			Ephemeral5mInputTokens: cacheCreation5m,
			Ephemeral1hInputTokens: cacheCreation1h,
		}
	}
	return usage
}

func NormalizeCacheCreationSplit(totalTokens int, tokens5m int, tokens1h int) (int, int) {
	remainder := lo.Max([]int{totalTokens - tokens5m - tokens1h, 0})
	return tokens5m + remainder, tokens1h
}

func StreamResponseOpenAI2Claude(openAIResponse *dto.ChatCompletionsStreamResponse, info convmeta.Meta) []*dto.ClaudeResponse {
	if info == nil {
		info = &convmeta.Values{}
	}
	state := info.EnsureClaudeConvertInfo()
	if state.Done {
		return nil
	}

	var claudeResponses []*dto.ClaudeResponse
	// stopOpenBlocks emits the required content_block_stop event(s) for the currently open block(s)
	// according to Anthropic's SSE streaming state machine:
	// content_block_start -> content_block_delta* -> content_block_stop (per index).
	//
	// For text/thinking, there is at most one open block at state.Index.
	// For tools, OpenAI tool_calls can stream multiple parallel tool_use blocks (indexed from 0),
	// so we may have multiple open blocks and must stop each one explicitly.
	appendStopOpenBlocks := func() {
		claudeResponses = append(claudeResponses, stopOpenBlocks(state)...)
	}
	// stopOpenBlocksAndAdvance closes the currently open block(s) and advances the content block index
	// to the next available slot for subsequent content_block_start events.
	//
	// This prevents invalid streams where a content_block_delta (e.g. thinking_delta) is emitted for an
	// index whose active content_block type is different (the typical cause of "Mismatched content block type").
	stopOpenBlocksAndAdvance := func() {
		if state.LastMessagesType == "" || state.LastMessagesType == convmeta.LastMessageTypeNone {
			return
		}
		appendStopOpenBlocks()
		switch state.LastMessagesType {
		case convmeta.LastMessageTypeTools:
			state.Index = state.ToolCallBaseIndex + state.ToolCallMaxIndexOffset + 1
			state.ToolCallBaseIndex = 0
			state.ToolCallMaxIndexOffset = 0
			state.ToolCallBlocks = nil
		default:
			state.Index++
		}
		state.LastMessagesType = convmeta.LastMessageTypeNone
	}
	if info.GetSendResponseCount() == 1 {
		msg := &dto.ClaudeMediaMessage{
			Id:    openAIResponse.Id,
			Model: openAIResponse.Model,
			Type:  "message",
			Role:  "assistant",
			Usage: &dto.ClaudeUsage{
				InputTokens:  info.GetEstimatePromptTokens(),
				OutputTokens: 0,
			},
		}
		msg.SetContent(make([]any, 0))
		claudeResponses = append(claudeResponses, &dto.ClaudeResponse{
			Type:    "message_start",
			Message: msg,
		})
	}

	// A first frame may contain a complete response or multiple parallel
	// calls. Only the message_start is special. Process its deltas exactly
	// like later frames and defer the terminal until usage is available.
	usage := openAIResponse.Usage
	if usage == nil {
		usage = state.Usage
	}
	if len(openAIResponse.Choices) == 0 {
		if usage == nil {
			return claudeResponses
		}
		return append(claudeResponses, finishClaudeMessage(state, usage)...)
	}

	choice := openAIResponse.Choices[0]
	reasoning, text := choice.Delta.GetReasoningContent(), choice.Delta.GetContentString()
	if reasoning != "" {
		if state.LastMessagesType != convmeta.LastMessageTypeThinking {
			stopOpenBlocksAndAdvance()
			state.LastMessagesType = convmeta.LastMessageTypeThinking
			claudeResponses = append(claudeResponses, &dto.ClaudeResponse{
				Type: "content_block_start", Index: kitutil.GetPointer(state.Index),
				ContentBlock: &dto.ClaudeMediaMessage{Type: "thinking", Thinking: kitutil.GetPointer("")},
			})
		}
		claudeResponses = append(claudeResponses, &dto.ClaudeResponse{
			Type: "content_block_delta", Index: kitutil.GetPointer(state.Index),
			Delta: &dto.ClaudeMediaMessage{Type: "thinking_delta", Thinking: &reasoning},
		})
	}
	if text != "" {
		if state.LastMessagesType != convmeta.LastMessageTypeText {
			stopOpenBlocksAndAdvance()
			state.LastMessagesType = convmeta.LastMessageTypeText
			claudeResponses = append(claudeResponses, &dto.ClaudeResponse{
				Type: "content_block_start", Index: kitutil.GetPointer(state.Index),
				ContentBlock: &dto.ClaudeMediaMessage{Type: "text", Text: kitutil.GetPointer("")},
			})
		}
		claudeResponses = append(claudeResponses, &dto.ClaudeResponse{
			Type: "content_block_delta", Index: kitutil.GetPointer(state.Index),
			Delta: &dto.ClaudeMediaMessage{Type: "text_delta", Text: &text},
		})
	}
	for pos, call := range choice.Delta.ToolCalls {
		key := pos
		if call.Index != nil {
			key = *call.Index
		}
		idx, open := state.ToolCallBlocks[key]
		if !open {
			if call.Function.Name == "" {
				continue
			}
			if state.LastMessagesType != convmeta.LastMessageTypeTools {
				stopOpenBlocksAndAdvance()
				state.LastMessagesType = convmeta.LastMessageTypeTools
				state.ToolCallBaseIndex = state.Index
				state.ToolCallBlocks = make(map[int]int)
			}
			state.ToolCallMaxIndexOffset = len(state.ToolCallBlocks)
			idx = state.ToolCallBaseIndex + state.ToolCallMaxIndexOffset
			state.ToolCallBlocks[key] = idx
			state.Index = idx
			claudeResponses = append(claudeResponses, &dto.ClaudeResponse{
				Index: &idx, Type: "content_block_start",
				ContentBlock: &dto.ClaudeMediaMessage{
					Id: call.ID, Type: "tool_use", Name: call.Function.Name, Input: map[string]interface{}{},
				},
			})
		}
		if call.Function.Arguments != "" {
			claudeResponses = append(claudeResponses, &dto.ClaudeResponse{
				Index: &idx, Type: "content_block_delta",
				Delta: &dto.ClaudeMediaMessage{Type: "input_json_delta", PartialJson: &call.Function.Arguments},
			})
		}
	}
	if choice.FinishReason != nil && *choice.FinishReason != "" {
		state.FinishReason = *choice.FinishReason
		if usage != nil {
			return append(claudeResponses, finishClaudeMessage(state, usage)...)
		}
	}
	return claudeResponses
}

func FinalizeStreamResponseOpenAI2Claude(info convmeta.Meta) []*dto.ClaudeResponse {
	if info == nil {
		info = &convmeta.Values{}
	}
	state := info.EnsureClaudeConvertInfo()
	return finishClaudeMessage(state, state.Usage)
}

func finishClaudeMessage(state *convmeta.ClaudeConvertInfo, usage *dto.Usage) []*dto.ClaudeResponse {
	if state.Done {
		return nil
	}

	stopReason := stopReasonOpenAI2Claude(state.FinishReason)
	if stopReason == "" {
		stopReason = "end_turn"
	}
	responses := stopOpenBlocks(state)
	responses = append(responses,
		&dto.ClaudeResponse{
			Type:  "message_delta",
			Usage: buildClaudeUsageFromOpenAIUsage(usage),
			Delta: &dto.ClaudeMediaMessage{
				StopReason: kitutil.GetPointer[string](stopReason),
			},
		},
		&dto.ClaudeResponse{Type: "message_stop"},
	)
	state.Done = true
	return responses
}

func ResponseOpenAI2Claude(openAIResponse *dto.OpenAITextResponse, info convmeta.Meta) *dto.ClaudeResponse {
	var stopReason string
	contents := make([]dto.ClaudeMediaMessage, 0)
	claudeResponse := &dto.ClaudeResponse{
		Id:    openAIResponse.Id,
		Type:  "message",
		Role:  "assistant",
		Model: openAIResponse.Model,
	}
	for _, choice := range openAIResponse.Choices {
		stopReason = stopReasonOpenAI2Claude(choice.FinishReason)
		textContent := choice.Message.StringContent()
		toolCalls := choice.Message.ParseToolCalls()
		if textContent != "" || len(toolCalls) == 0 {
			claudeContent := dto.ClaudeMediaMessage{}
			claudeContent.Type = "text"
			claudeContent.SetText(textContent)
			contents = append(contents, claudeContent)
		}
		for _, toolUse := range toolCalls {
			claudeContent := dto.ClaudeMediaMessage{}
			claudeContent.Type = "tool_use"
			claudeContent.Id = toolUse.ID
			claudeContent.Name = toolUse.Function.Name
			mapParams := map[string]interface{}{}
			if strings.TrimSpace(toolUse.Function.Arguments) != "" {
				var parsed map[string]interface{}
				if err := kitutil.Unmarshal([]byte(toolUse.Function.Arguments), &parsed); err == nil && parsed != nil {
					mapParams = parsed
				}
			}
			claudeContent.Input = mapParams
			contents = append(contents, claudeContent)
		}
	}
	claudeResponse.Content = contents
	claudeResponse.StopReason = stopReason
	claudeResponse.Usage = buildClaudeUsageFromOpenAIUsage(&openAIResponse.Usage)

	return claudeResponse
}

func stopReasonOpenAI2Claude(reason string) string {
	return reasonmap.OpenAIFinishReasonToClaudeStopReason(reason)
}

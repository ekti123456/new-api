package openai

import (
	"errors"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relay/channel"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// The scanner owns the transport outcome. This object records protocol progress
// separately: an EOF is not a successful Chat terminator and a failed write
// cannot invalidate a receipt that was already confirmed.
type chatReceipt struct {
	info             *relaycommon.RelayInfo
	id               string
	choices          map[int]bool
	calls            streamFunctionCalls
	usage            *dto.Usage
	failed, conflict bool
}

func (r *chatReceipt) reject(reason string) {
	if !r.failed {
		r.info.StreamStatus.RecordError(reason)
	}
	r.failed = true
}

func (r *chatReceipt) observe(data string, afterCancel bool) *dto.ChatCompletionsStreamResponse {
	var chunk dto.ChatCompletionsStreamResponse
	if common.UnmarshalJsonStr(data, &chunk) != nil {
		r.reject("invalid chat stream frame")
		return nil
	}
	if failure := gjson.Get(data, "error"); failure.Exists() && failure.Type != gjson.Null {
		r.reject("upstream chat error")
		return nil
	}
	if r.id == "" && !r.failed {
		r.id = chunk.Id
	}
	if chunk.Id != "" && chunk.Id != r.id {
		r.reject("unrelated chat response")
		return nil
	}
	final := true
	for _, choice := range chunk.Choices {
		if r.choices == nil {
			r.choices = make(map[int]bool)
		}
		finished := choice.FinishReason != nil && *choice.FinishReason != ""
		if finished {
			switch strings.ToLower(strings.TrimSpace(*choice.FinishReason)) {
			case "error", "failed", "canceled", "cancelled":
				r.reject("upstream chat choice failed")
				return nil
			case "":
				finished = false
			}
		}
		if !finished {
			final = false
		}
		r.choices[choice.Index] = finished
	}
	if !r.failed && !afterCancel {
		r.calls.add(&chunk)
	}
	// Some providers send provisional counts on every delta. A receipt
	// belongs only on the finish frame or a standalone usage frame.
	if chunk.Usage == nil || !final {
		return &chunk
	}
	raw := gjson.Get(data, "usage")
	if r.id != "" && chunk.Id == "" && (requiresFinalUsage(r.info) || r.usage != nil || gjson.Get(data, "id").Exists()) {
		r.reject("unbound chat receipt")
		return nil
	}
	if !service.NormalizeOpenAIReceipt(raw, chunk.Usage, false) {
		r.reject("invalid chat receipt")
		return nil
	}
	applyUsagePostProcessing(r.info, chunk.Usage, common.StringToByteSlice(data))
	u := chunk.Usage
	if u.PromptTokensDetails.CachedTokens < 0 || u.PromptTokensDetails.CachedTokens > u.PromptTokens {
		r.reject("invalid chat cached input")
		return nil
	}
	if prior := r.usage; prior != nil {
		if prior.PromptTokens != u.PromptTokens || prior.CompletionTokens != u.CompletionTokens || prior.PromptTokensDetails != u.PromptTokensDetails || prior.CompletionTokenDetails != u.CompletionTokenDetails {
			r.conflict = true
			r.reject("conflicting chat receipts")
		}
		return nil
	}
	// A matching final receipt remains valid even when the transport or an unrelated frame failed.
	if !r.failed || chunk.Id != "" && chunk.Id == r.id {
		r.usage = u
		r.info.StreamStatus.SetUsageSource("upstream")
	}
	return &chunk
}

func (r *chatReceipt) readAfterCancel(data string) bool {
	r.observe(data, true)
	if r.usage == nil {
		return false
	}
	r.info.StreamStatus.ObserveTerminal("chat.completion.usage", "", "")
	r.info.StreamStatus.RecordUndeliveredTerminal(true)
	return true
}

func requiresFinalUsage(info *relaycommon.RelayInfo) bool {
	return info.CodexBilling != nil || info.ChannelMeta != nil && channel.IsCodex2APIPolicyDestination(info.ChannelBaseUrl, info.ApiKey)
}

// Run before charging tools. Neither a transport error nor an untrusted tail
// may fall back to the request-size estimate.
func (r *chatReceipt) finish() (usage *dto.Usage, complete, gone bool) {
	status := r.info.StreamStatus
	delivery := status.DeliverySnapshot()
	gone = delivery.ClientCanceledAt != 0 || delivery.TerminalWrite == "failed"
	complete = !gone && !r.failed && !status.HasErrors() && status.EndReason == relaycommon.StreamEndReasonDone && len(r.choices) > 0
	for _, ended := range r.choices {
		complete = complete && ended
	}
	if !complete && !gone {
		r.reject("chat stream ended without all completion markers")
	}
	usage = r.usage
	if r.conflict || usage == nil && (!complete || requiresFinalUsage(r.info)) {
		usage = service.PendingUsageReview(r.info)
	}
	for _, name := range r.calls.names(true) {
		r.info.CountBillableToolCall(dto.BuildInCallFunctionCall, name)
	}
	return
}

// Returning a retriable controller error after visible output would duplicate
// the generation or reimburse a settled request. Close the wire once instead.
func writeInterruptedChat(c *gin.Context, info *relaycommon.RelayInfo, usage *dto.Usage) (*dto.Usage, *types.NewAPIError) {
	failure := types.NewOpenAIError(errors.New("upstream stream ended before completion"), types.ErrorCodeBadResponse, http.StatusBadGateway)
	if !c.Writer.Written() && info.UsagePendingReview && info.ResponsesUsageInfo == nil {
		return nil, failure
	}
	info.StreamStatus.ObserveTerminal("error", "failed", "")
	info.StreamStatus.RecordTerminalWrite(helper.WriteCommittedStreamError(c, info.RelayFormat, failure))
	return usage, nil
}

type streamedFunction struct {
	choice    int
	id, name  string
	arguments strings.Builder
	invalid   bool
}
type streamFunctionCalls struct {
	byIndex  map[[2]int]*streamedFunction
	ordered  []*streamedFunction
	finished map[int]bool
}

func (calls *streamFunctionCalls) add(chunk *dto.ChatCompletionsStreamResponse) {
	for _, choice := range chunk.Choices {
		for pos, call := range choice.Delta.ToolCalls {
			if calls.byIndex == nil {
				calls.byIndex = make(map[[2]int]*streamedFunction)
				calls.finished = make(map[int]bool)
			}
			if call.Index != nil {
				pos = *call.Index
			}
			key := [2]int{choice.Index, pos}
			f := calls.byIndex[key]
			if f == nil {
				if len(calls.ordered) >= relaycommon.MaxBillableToolCallCount {
					continue
				}
				f = &streamedFunction{choice: choice.Index}
				calls.byIndex[key] = f
				calls.ordered = append(calls.ordered, f)
			}
			if calls.finished[choice.Index] || f.invalid {
				continue
			}
			if call.ID != "" && call.ID == f.id && call.Function.Name != "" && call.Function.Name == f.name && f.arguments.String() == call.Function.Arguments {
				continue
			}
			if call.ID != "" {
				if f.id != "" && f.id != call.ID {
					f.invalid = true
					continue
				}
				f.id = call.ID
			}
			if name := call.Function.Name; name != "" {
				if f.name != "" && f.name != name {
					f.invalid = true
					continue
				}
				f.name = name
			}
			f.arguments.WriteString(call.Function.Arguments)
		}
		if choice.FinishReason != nil && calls.finished != nil {
			switch *choice.FinishReason {
			case "tool_calls", "function_call", "stop":
				calls.finished[choice.Index] = true
			}
		}
	}
}

func (calls *streamFunctionCalls) names(confirmedOnly bool) []string {
	var names []string
	seen := map[string]bool{}
	for _, f := range calls.ordered {
		if f.invalid || f.name == "" || f.id != "" && seen[f.id] {
			continue
		}
		if confirmedOnly && (!calls.finished[f.choice] || !gjson.Valid(f.arguments.String())) {
			continue
		}
		if f.id != "" {
			seen[f.id] = true
		}
		names = append(names, f.name)
	}
	return names
}

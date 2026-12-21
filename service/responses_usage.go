package service

import (
	"strings"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/relayconvert"
	"github.com/tidwall/gjson"
)

// PendingUsageReview leaves confirmed tool calls on the relay but prevents
// partial output and the request-size estimate from becoming a token charge.
func PendingUsageReview(info *relaycommon.RelayInfo) *dto.Usage {
	info.UsagePendingReview = true
	info.StreamStatus.SetUsageSource("missing")
	return &dto.Usage{}
}

// ConfirmedResponsesUsage checks that the final receipt independently
// establishes both counts. Failed and interrupted turns require both fields.
func ConfirmedResponsesUsage(raw gjson.Result, kind string, response *dto.OpenAIResponsesResponse) bool {
	return response != nil && NormalizeOpenAIReceipt(raw, response.Usage, responsesCompletedNormally(kind, response))
}

// Only normal completions from providers that omit usage may use the
// compatibility estimate. A malformed or mismatched receipt is never one.
func ResponsesCanEstimate(event *dto.ResponsesStreamResponse) bool {
	return event != nil && responsesCompletedNormally(event.Type, event.Response) && event.Response.Usage == nil
}

func responsesCompletedNormally(kind string, r *dto.OpenAIResponsesResponse) bool {
	if (kind != "response.completed" && kind != "response.done") || r == nil || r.Error != nil || r.IncompleteDetails != nil {
		return false
	}
	// Some compatible providers only set the event type. If a status is
	// present it must independently confirm normal completion.
	return len(r.Status) == 0 || gjson.ParseBytes(r.Status).Str == "completed"
}

// ResponsesJSONPending applies the same receipt rules to a buffered JSON
// response. Callers may keep their existing successful-provider fallback
// only when the upstream actually omitted usage.
func ResponsesJSONPending(r *dto.OpenAIResponsesResponse, body []byte) bool {
	if r == nil || r.Usage == nil {
		return gjson.GetBytes(body, "usage").Exists() || !responsesCompletedNormally("response.completed", r)
	}
	return !ConfirmedResponsesUsage(gjson.GetBytes(body, "usage"), "response.completed", r)
}

// ResponsesUsageAccumulator owns the accounting facts for one Responses stream.
// HTTP SSE and WebSocket transports feed the same events into it, then settle
// Finish's usage through the normal text billing path, including interrupted
// streams. Observe and Finish must be called by the same stream owner.
type ResponsesUsageAccumulator struct {
	info           *relaycommon.RelayInfo
	usage          *dto.Usage
	outputText     strings.Builder
	imageCounter   relaycommon.ImageGenerationCallCounter
	tools          relaycommon.ResponsesToolReceipts
	terminalSeen   bool
	responseID     string
	canEstimate    bool
	requireReceipt bool
	upstreamUsage  bool
	finished       bool
}

func NewResponsesUsageAccumulator(info *relaycommon.RelayInfo) *ResponsesUsageAccumulator {
	return &ResponsesUsageAccumulator{info: info, usage: &dto.Usage{}, requireReceipt: info != nil && info.CodexBilling != nil}
}

// RequireReceipt disables the compatibility estimate on a signed gateway
// connection, including when an older server did not negotiate frame IDs.
func (a *ResponsesUsageAccumulator) RequireReceipt() { a.requireReceipt = true }

// AcceptResponseFrame checks both forms of the response ID before forwarding,
// conversion, tool accounting or terminal processing. Deltas may omit an ID.
// Signed gateways must identify the receipt once the response has been bound.
func AcceptResponseFrame(bound *string, event *dto.ResponsesStreamResponse, strict bool) bool {
	id := event.ResponseID
	if response := event.Response; response != nil && response.ID != "" {
		if id != "" && id != response.ID {
			return false
		}
		id = response.ID
	}
	if id != "" {
		if strings.TrimSpace(id) != id || (*bound != "" && *bound != id) {
			return false
		}
		*bound = id
	} else if strict && *bound != "" {
		switch event.Type {
		case "response.completed", "response.done":
			return false
		case "response.failed", "response.error", "error", "response.incomplete", "response.cancelled", "response.canceled":
			// A bare error may still close a stream, but cannot carry a receipt.
			return event.Response == nil || event.Response.Usage == nil && len(event.Response.Output) == 0
		}
	}
	return true
}

// Observe returns false for an unrelated frame. It must not end this turn
// or advance the persistent socket's last response ID.
func (a *ResponsesUsageAccumulator) Observe(event *dto.ResponsesStreamResponse, raw []byte) bool {
	if a == nil || event == nil || a.finished || a.terminalSeen {
		return false
	}
	if !AcceptResponseFrame(&a.responseID, event, a.requireReceipt) {
		a.info.StreamStatus.RecordError("unrelated responses frame")
		return false
	}
	ObserveResponsesOutcome(a.info, event)
	switch event.Type {
	case "response.completed", "response.done", "response.failed", "response.error", "error", "response.incomplete", "response.cancelled", "response.canceled":
		if event.Response != nil {
			a.canEstimate = !a.requireReceipt && ResponsesCanEstimate(event) && !gjson.GetBytes(raw, "response.usage").Exists()
			if event.Response.Usage != nil && ConfirmedResponsesUsage(gjson.GetBytes(raw, "response.usage"), event.Type, event.Response) {
				a.upstreamUsage = true
				ApplyResponsesUsage(a.usage, event.Response.Usage)
			}
			if a.outputText.Len() == 0 {
				// Some upstreams carry the output only on the terminal event.
				a.outputText.WriteString(relayconvert.ExtractOutputTextFromResponses(event.Response))
			}
		}
		failed := event.Type != "response.completed" && event.Type != "response.done"
		if failed || (event.Response != nil && relaycommon.IsNonBillableResponsesStatus(event.Response.Status)) {
			a.imageCounter.Reset()
		} else if event.Response != nil {
			for i := range event.Response.Output {
				a.imageCounter.Observe(&event.Response.Output[i], &i)
			}
		}
		a.imageCounter.Commit(a.info)
		a.terminalSeen = true
	case "response.output_text.delta", "response.function_call_arguments.delta",
		"response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.refusal.delta":
		// Every delta kind here is generated output that upstream bills as
		// output tokens, so all of them feed the missing-usage estimate.
		a.outputText.WriteString(event.Delta)
	case dto.ResponsesOutputTypeItemDone:
		if event.Item == nil {
			return true
		}
		switch event.Item.Type {
		case dto.BuildInCallWebSearchCall, dto.BuildInCallFileSearchCall, dto.BuildInCallFunctionCall:
			a.tools.Observe(a.info, event.Item, event.OutputIndex)
		case dto.ResponsesOutputTypeImageGenerationCall:
			a.imageCounter.Observe(event.Item, event.OutputIndex)
		}
	}
	return true
}

func (a *ResponsesUsageAccumulator) Finish() *dto.Usage {
	if a.finished {
		return a.usage
	}
	a.finished = true
	// A final image item can already have reached the client before the stream
	// disconnects. Explicit failed/incomplete terminals reset and commit zero in
	// Observe; otherwise retain completed tool usage even without a terminal.
	if !a.terminalSeen {
		a.imageCounter.Commit(a.info)
	}
	delivery := a.info.StreamStatus.DeliverySnapshot()
	if !a.upstreamUsage && (!a.canEstimate || delivery.ClientCanceledAt != 0 || delivery.TerminalWrite == "failed") {
		a.usage = PendingUsageReview(a.info)
		return a.usage
	}
	if !a.upstreamUsage && a.usage.CompletionTokens == 0 {
		if output := a.outputText.String(); output != "" {
			a.usage.CompletionTokens = CountTextToken(output, a.info.UpstreamModelName)
		}
	}
	if !a.upstreamUsage && a.usage.PromptTokens == 0 && a.usage.CompletionTokens != 0 {
		a.usage.PromptTokens = a.info.GetEstimatePromptTokens()
	}
	a.usage.TotalTokens = a.usage.PromptTokens + a.usage.CompletionTokens
	source := "estimated"
	if a.upstreamUsage {
		source = "upstream"
	}
	a.info.StreamStatus.SetUsageSource(source)

	return a.usage
}

const agentTaskUnavailable = "agent_task_unavailable"

// ResponsesIncompleteReason is shared by SSE and WebSocket receipts. Only
// protocol codes may enter logs, never an arbitrary provider explanation.
func ResponsesIncompleteReason(details *dto.IncompleteDetails) string {
	if details == nil {
		return ""
	}
	switch details.Reason {
	case "max_output_tokens", "content_filter", agentTaskUnavailable:
		return details.Reason
	default:
		return "other"
	}
}

// ObserveResponsesOutcome records the protocol outcome of one Responses event
// on the stream status for health classification. Only codes and types are
// kept; messages never leave the event.
func ObserveResponsesOutcome(info *relaycommon.RelayInfo, event *dto.ResponsesStreamResponse) {
	if info == nil || info.StreamStatus == nil || event == nil {
		return
	}
	status, reason := "", ""
	if event.Response != nil {
		_ = common.Unmarshal(event.Response.Status, &status)
		reason = ResponsesIncompleteReason(event.Response.IncompleteDetails)
	}
	switch event.Type {
	case "error", "response.failed", "response.error":
		if status == "" {
			status = "failed"
		}
	case "response.completed", "response.done":
		if status == "" {
			status = "completed"
		}
	case "response.incomplete":
		if status == "" {
			status = "incomplete"
		}
	case "response.cancelled", "response.canceled":
		if status == "" {
			status = "cancelled"
		}
	default:
		return
	}
	info.StreamStatus.ObserveTerminal(event.Type, status, reason)
}

func ApplyResponsesUsage(dst *dto.Usage, src *dto.Usage) {
	if dst == nil || src == nil {
		return
	}
	// Terminal usage is authoritative, including explicit zero values.
	*dst = *relayconvert.UsageFromResponsesUsage(src)
}

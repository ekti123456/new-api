package openai

import (
	"net/http"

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

// An HTTP 200 can end in a signed policy refusal after visible output.
// Stop before forwarding private decision details or synthesizing usage,
// a successful completion or [DONE]. The controller writes the public error.
func scanOpenAIStream(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo, handle func(string, *helper.StreamResult), readUsage func(string) bool) *types.NewAPIError {
	helper.StreamScannerWithUsage(c, resp, info, func(data string, sr *helper.StreamResult) {
		if failure := channel.VerifiedCodexStreamBlock(resp, data); failure != nil {
			sr.Stop(failure)
			return
		}
		handle(data, sr)
	}, readUsage)
	return channel.VerifiedCodexStreamBlock(resp, "")
}

// Track final usage on the same upstream response, including a terminal frame
// that raced a failed downstream write. Only the scanner's data worker mutates
// this state. No request or response content is persisted for reconciliation.
type streamFinalUsage struct {
	info        *relaycommon.RelayInfo
	id          string
	usage       *dto.Usage
	canEstimate bool
}

func (u *streamFinalUsage) matches(id string) bool {
	if u.id == "" {
		u.id = id
	}
	return id == "" || id == u.id
}

// A missing count is different from an explicit zero. Partial usage objects
// (including empty objects and estimated snapshots) cannot settle a disconnect.
func confirmedCounts(raw gjson.Result, input, output string, usage *dto.Usage) bool {
	if usage == nil || (usage.BillingUsage != nil && usage.BillingUsage.Estimated) {
		return false
	}
	in, out := raw.Get(input), raw.Get(output)
	return in.Type == gjson.Number && out.Type == gjson.Number && in.Int() >= 0 && out.Int() >= 0
}

func (u *streamFinalUsage) observeChat(chunk *dto.ChatCompletionsStreamResponse, data string) bool {
	if chunk == nil || !u.matches(chunk.Id) || chunk.Usage == nil {
		return false
	}
	// A separate usage chunk has no choices. Some providers attach usage
	// directly to the final finish_reason instead.
	for _, choice := range chunk.Choices {
		if choice.FinishReason == nil || *choice.FinishReason == "" {
			return false
		}
	}
	if !confirmedCounts(gjson.Get(data, "usage"), "prompt_tokens", "completion_tokens", chunk.Usage) {
		return false
	}
	u.usage = chunk.Usage
	applyUsagePostProcessing(u.info, u.usage, common.StringToByteSlice(data))
	u.info.StreamStatus.SetUsageSource("upstream")
	return true
}

func (u *streamFinalUsage) readChat(data string) bool {
	var chunk dto.ChatCompletionsStreamResponse
	if common.UnmarshalJsonStr(data, &chunk) != nil || !u.observeChat(&chunk, data) {
		return false
	}
	u.info.StreamStatus.ObserveTerminal("chat.completion.usage", "", "")
	u.info.StreamStatus.RecordUndeliveredTerminal(true)
	return true
}

func (u *streamFinalUsage) observeResponses(event *dto.ResponsesStreamResponse, data string) bool {
	response := event.Response
	matches := response == nil || u.matches(response.ID)
	switch event.Type {
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.error", "error", "response.cancelled", "response.canceled":
	default:
		return false
	}
	u.canEstimate = matches && service.ResponsesCanEstimate(event)
	if matches && response != nil && response.Usage != nil && service.ConfirmedResponsesUsage(gjson.Get(data, "response.usage"), event.Type, response) {
		u.usage = &dto.Usage{}
		service.ApplyResponsesUsage(u.usage, response.Usage)
		u.info.StreamStatus.SetUsageSource("upstream")
	}
	return true
}

// Both delivered and undelivered events must use the same allowlist of
// diagnostic values. Do not copy arbitrary error strings from the upstream.
func (u *streamFinalUsage) recordResponsesTerminal(event *dto.ResponsesStreamResponse) {
	status, reason := "", ""
	if response := event.Response; response != nil {
		_ = common.Unmarshal(response.Status, &status)
		switch status {
		case "completed", "incomplete", "failed", "cancelled", "canceled":
		default:
			status = "unknown"
		}
		if details := response.IncompleteDetails; details != nil {
			switch details.Reason {
			case "max_output_tokens", "content_filter":
				reason = details.Reason
			default:
				reason = "other"
			}
		}
	}
	u.info.StreamStatus.ObserveTerminal(event.Type, status, reason)
}

func (u *streamFinalUsage) readResponses(data string) bool {
	var event dto.ResponsesStreamResponse
	if common.UnmarshalJsonStr(data, &event) != nil || !u.observeResponses(&event, data) {
		return false
	}
	u.recordResponsesTerminal(&event)
	u.info.StreamStatus.RecordUndeliveredTerminal(u.usage != nil)
	return true
}

func (u *streamFinalUsage) disconnectedUsage() (*dto.Usage, bool) {
	delivery := u.info.StreamStatus.DeliverySnapshot()
	if delivery.ClientCanceledAt == 0 && delivery.TerminalWrite != "failed" {
		return nil, false
	}
	if u.usage != nil {
		return u.usage, true
	}
	return service.PendingUsageReview(u.info), true
}

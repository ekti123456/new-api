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
func scanOpenAIStream(c *gin.Context, resp *http.Response, info *relaycommon.RelayInfo, handle func(string, *helper.StreamResult), readUsage func(string) bool, missed ...func(string, string)) *types.NewAPIError {
	helper.StreamScannerWithUsage(c, resp, info, func(data string, sr *helper.StreamResult) {
		if failure := channel.VerifiedCodexStreamBlock(resp, data); failure != nil {
			sr.Stop(failure)
			return
		}
		handle(helper.NormalizeOpenAIEvent(sr.EventName, data), sr)
	}, readUsage, missed...)
	return channel.VerifiedCodexStreamBlock(resp, "")
}

// Track final usage on the same upstream response, including a terminal frame
// that raced a failed downstream write. Only the scanner's data worker mutates
// this state. No request or response content is persisted for reconciliation.
type streamFinalUsage struct {
	info           *relaycommon.RelayInfo
	id             string
	usage          *dto.Usage
	canEstimate    bool
	requireReceipt bool
}

func newStreamFinalUsage(info *relaycommon.RelayInfo) streamFinalUsage {
	return streamFinalUsage{info: info, requireReceipt: requiresFinalUsage(info)}
}

func (u *streamFinalUsage) observeResponses(event *dto.ResponsesStreamResponse, data string) (accepted, terminal bool) {
	response := event.Response
	if !service.AcceptResponseFrame(&u.id, event, u.requireReceipt) {
		u.info.StreamStatus.RecordError("unrelated responses frame")
		return false, false
	}
	switch event.Type {
	case "response.completed", "response.done", "response.incomplete", "response.failed", "response.error", "error", "response.cancelled", "response.canceled":
	default:
		return true, false
	}
	u.canEstimate = service.ResponsesCanEstimate(event) && !gjson.Get(data, "response.usage").Exists() && !u.requireReceipt
	if response != nil && response.Usage != nil && service.ConfirmedResponsesUsage(gjson.Get(data, "response.usage"), event.Type, response) {
		u.usage = &dto.Usage{}
		service.ApplyResponsesUsage(u.usage, response.Usage)
		u.info.StreamStatus.SetUsageSource("upstream")
	}
	return true, true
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
	if common.UnmarshalJsonStr(data, &event) != nil {
		return false
	}
	if _, terminal := u.observeResponses(&event, data); !terminal {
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

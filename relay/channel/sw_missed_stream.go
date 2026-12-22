package channel

import (
	"bytes"
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/logger"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// The usage drain already owns the only event reader. Collect only frames
// withheld after disconnect or a zero-byte failure of the first write.
type swMissedStream struct {
	key                [32]byte
	ready              chan struct{}
	ticket, id         string
	preamble           int
	events             bytes.Buffer
	complete, rejected bool
}

func SWUndeliveredFrames(resp *http.Response) func(string, string) {
	d := swAttempt(resp)
	if d == nil || d.missed == nil {
		return nil
	}
	return d.missed.observe
}

func (s *swMissedStream) observe(name, data string) {
	if s.rejected {
		return
	}
	if s.complete || len(data) > swDeliveryLimit-s.events.Len() || strings.ContainsAny(data, "\r\n") ||
		!gjson.Valid(data) || !s.accept(name, gjson.Parse(data)) {
		s.rejected = true
		s.events = bytes.Buffer{}
		return
	}
	if s.ready == nil {
		s.ready = swDeliveries.begin(s.key)
		if s.ready == nil {
			s.rejected = true
			return
		}
	}
	// Match ResponseChunkData, including compatible data-only sources.
	kind := gjson.Get(data, "type").Str
	if len(data)+len(kind)+len("event: \ndata: \n\n") > swDeliveryLimit-s.events.Len() {
		s.rejected = true
		s.events = bytes.Buffer{}
		return
	}
	s.events.WriteString("event: ")
	s.events.WriteString(kind)
	s.events.WriteString("\ndata: ")
	s.events.WriteString(data)
	s.events.WriteString("\n\n")
}

func (s *swMissedStream) accept(name string, event gjson.Result) bool {
	kind := event.Get("type").Str
	if name != "" && name != kind || event.Get("error").Type != gjson.Null || event.Get("response.error").Type != gjson.Null {
		return false
	}
	if s.id == "" {
		// SW may send its public turn metadata before response.created.
		// Never infer a result or an ID from this preamble.
		if kind == "response.metadata" || kind == "codex.rate_limits" {
			s.preamble++
			if s.preamble > 16 || event.Get("response").Exists() || event.Get("item").Exists() ||
				event.Get("output").Exists() || event.Get("delta").Exists() {
				return false
			}
			headers := event.Get("headers")
			if !headers.Exists() {
				return true
			}
			safe := headers.IsObject()
			headers.ForEach(func(k, v gjson.Result) bool {
				switch strings.ToLower(k.Str) {
				case "x-codex-turn-state", "openai-model", "x-models-etag", "x-reasoning-included":
					safe = v.Type == gjson.String
				default:
					safe = false
				}
				return safe
			})
			return safe
		}
		if kind != "response.created" {
			return false
		}
		s.id = event.Get("response.id").Str
		status := event.Get("response.status").Str
		return s.id != "" && len(s.id) <= 256 && (status == "" || status == "in_progress" || status == "queued") &&
			event.Get("response.output.#").Int() == 0
	}
	for _, key := range []string{"response_id", "response.id"} {
		if id := event.Get(key); id.Exists() && id.Str != s.id {
			return false
		}
	}
	switch kind {
	case "response.in_progress":
		return event.Get("response.output.#").Int() == 0
	case "response.output_item.added", "response.output_item.done":
		return swTextItem(event.Get("item"), false)
	case "response.content_part.added", "response.content_part.done":
		return event.Get("part.type").Str == "output_text"
	case "response.output_text.delta", "response.output_text.done",
		"response.reasoning.encrypted_content.delta", "response.reasoning.encrypted_content.done",
		"response.reasoning_summary_part.added", "response.reasoning_summary_part.done",
		"response.reasoning_summary_text.delta", "response.reasoning_summary_text.done",
		"response.reasoning_text.delta", "response.reasoning_text.done":
		return true
	case "response.completed":
		r := event.Get("response")
		if r.Get("id").Str != s.id || r.Get("status").Str != "completed" || !r.Get("usage").IsObject() ||
			r.Get("incomplete_details").Type != gjson.Null || !r.Get("output").IsArray() {
			return false
		}
		for _, item := range r.Get("output").Array() {
			if !swTextItem(item, true) {
				return false
			}
			if item.Get("type").Str == "message" {
				s.complete = true
			}
		}
		return s.complete
	}
	return false
}

func swTextItem(item gjson.Result, final bool) bool {
	if item.Get("type").Str == "reasoning" {
		return true
	}
	if item.Get("type").Str != "message" || item.Get("role").Str != "assistant" ||
		item.Get("tool_calls").Exists() || item.Get("function_call").Exists() || !item.Get("content").IsArray() {
		return false
	}
	text := false
	for _, part := range item.Get("content").Array() {
		if part.Get("type").Str != "output_text" || part.Get("text").Type != gjson.String {
			return false
		}
		text = text || part.Get("text").Str != ""
	}
	return text || !final
}

// Publish only after both workers have stopped, the policy stream passed and
// the original usage went through the normal settlement path. A flushed,
// partial or uncertain write is never evidence of zero delivery.
func FinishSWDelivery(c *gin.Context, info *relaycommon.RelayInfo, resp *http.Response, settled bool) {
	d := swAttempt(resp)
	if d == nil || !d.verifiedOffer {
		return
	}
	if d.noRetryKey {
		if info.StreamStatus != nil && info.StreamStatus.DeliverySnapshot().TerminalWrite == "skipped" && c.Writer.Size() <= 0 {
			logger.LogInfo(c, "Codex2 zero-byte disconnect without a stable retry key")
		}
		return
	}
	if d.missed == nil || d.missed.ready == nil {
		return
	}
	var saved *swPendingDelivery
	defer func() {
		if swDeliveries.finish(d.key, d.missed.ready, saved) {
			logger.LogInfo(c, "Codex2 response retained after zero-byte disconnect")
		}
	}()
	if !settled || (info.Billing != nil && info.Billing.NeedsRefund()) || info.StreamStatus == nil || d.missed.rejected || !d.missed.complete ||
		info.UsagePendingReview || info.EmptyUpstreamResponse || info.StreamStatus.HasErrors() || c.Writer.Size() > 0 {
		return
	}
	status := info.StreamStatus.DeliverySnapshot()
	if info.StreamStatus.EndReason != relaycommon.StreamEndReasonClientGone || status.ClientCanceledAt == 0 ||
		status.TerminalEvent != "response.completed" || status.ResponseStatus != "completed" ||
		status.TerminalWrite != "skipped" || status.UsageSource != "upstream" || !status.UsageAfterCancel {
		return
	}
	headers := make(http.Header)
	size := 0
	for _, key := range []string{"OpenAI-Model", "X-Reasoning-Included", "X-Models-Etag", "X-Codex-Turn-State"} {
		for _, value := range resp.Header.Values(key) {
			size += len(value) + len(key)
			if size > 8192 {
				return
			}
			headers.Add(key, strings.Clone(value))
		}
	}
	original := swOriginalDigest(c, info, d.body)
	if original == "" {
		return
	}
	saved = &swPendingDelivery{original: original, ticket: d.missed.ticket, headers: headers, events: bytes.Clone(d.missed.events.Bytes())}
}

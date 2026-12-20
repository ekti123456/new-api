package common

import (
	"strings"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/tidwall/gjson"
)

// ResponsesToolReceipts is local to one response. Call only for output items
// of a completed body or response.output_item.done, never for declarations
// or argument deltas. Image generation uses its own final status rules.
type ResponsesToolReceipts struct {
	ids       map[string]bool
	positions map[int]bool
	count     int
}

func (r *ResponsesToolReceipts) Observe(info *RelayInfo, item *dto.ResponsesOutput, index *int) {
	if item == nil || info == nil || r.count >= MaxBillableToolCallCount {
		return
	}
	if item.Status != "" && item.Status != "completed" {
		return
	}
	switch item.Type {
	case dto.BuildInCallWebSearchCall, dto.BuildInCallFileSearchCall:
	case dto.BuildInCallFunctionCall:
		// Compatible providers may omit arguments for no-argument functions.
		// A provided but truncated JSON string cannot confirm a billable call.
		if len(item.Arguments) != 0 && !gjson.Valid(item.ArgumentsString()) {
			return
		}
	default:
		return
	}
	if index != nil && (*index < 0 || r.positions[*index]) {
		return
	}
	id, call := strings.TrimSpace(item.ID), strings.TrimSpace(item.CallId)
	if id != "" && r.ids[id] || call != "" && r.ids[call] {
		return
	}
	if r.ids == nil {
		r.ids = make(map[string]bool)
		r.positions = make(map[int]bool)
	}
	if id != "" {
		r.ids[id] = true
	}
	if call != "" {
		r.ids[call] = true
	}
	if index != nil {
		r.positions[*index] = true
	}
	r.count++
	info.CountBillableToolCall(item.Type, item.Name)
}

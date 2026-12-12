package service

import (
	"bytes"
	"strings"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/tidwall/gjson"
)

// Codex pins the initial effort for prefix reuse. Only direct update items
// belong to the current turn. Do not rewrite the request or its billing snapshot.
func logTurnReasoning(info *relaycommon.RelayInfo, other, admin map[string]interface{}) {
	effort := info.ReasoningEffort
	if req, ok := info.Request.(*dto.OpenAIResponsesRequest); ok && req != nil {
		var root, update string
		if req.Reasoning != nil {
			root = req.Reasoning.Effort
			if effort == "" {
				effort = root
			}
		}
		if bytes.Contains(req.Input, []byte("configuration_update")) {
			input := gjson.ParseBytes(req.Input)
			if input.IsArray() {
				input.ForEach(func(_, item gjson.Result) bool {
					if item.Get("type").Str == "configuration_update" {
						value := item.Get("reasoning.effort").Str
						switch value {
						case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "disabled":
							update = value
						}
					}
					return true
				})
			}
		}
		if update != "" {
			effort = update
		}
		// The nested metadata may be either an object or encoded JSON.
		meta := gjson.GetBytes(req.ClientMetadata, "x-codex-turn-metadata")
		if meta.Type == gjson.String && len(meta.Str) <= 16384 {
			meta = gjson.Parse(meta.Str)
		}
		if meta.IsObject() && meta.Get("reasoning_effort").Str == "persistent" &&
			(effort == "disabled" || (update == "" && strings.TrimSpace(req.PreviousResponseID) != "")) {
			effort = "persistent"
		}
		if root != "" && effort != root {
			admin["original_reasoning_effort"] = root
		}
	}
	if effort != "" {
		other["reasoning_effort"] = effort
	}
}

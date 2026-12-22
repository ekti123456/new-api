package relay

import (
	"bytes"
	"strings"

	"github.com/tidwall/gjson"
)

// Mirror Codex2's requestBodyCompactionMeta. A checkpoint in ordinary history,
// context_management settings, quoted instructions and nested tool results are
// not a request to compact. These observations never affect the forwarded JSON.
func responsesTurnCompaction(metadata string) bool {
	if metadata == "" || !gjson.Valid(metadata) {
		return false
	}
	kind := gjson.Get(metadata, "request_kind")
	return kind.Type == gjson.String && strings.EqualFold(strings.TrimSpace(kind.Str), "compaction")
}

func responsesInputCompaction(input, metadata []byte) bool {
	turn := gjson.GetBytes(metadata, "x-codex-turn-metadata")
	return turn.Type == gjson.String && responsesTurnCompaction(turn.Str) ||
		responsesTrigger(input, "")
}

func responsesWireCompaction(wire []byte) bool {
	turn := gjson.GetBytes(wire, "client_metadata.x-codex-turn-metadata")
	return turn.Type == gjson.String && responsesTurnCompaction(turn.Str) ||
		responsesTrigger(wire, "input.")
}

func responsesTrigger(raw []byte, prefix string) bool {
	// Most histories are large. Plain Base64 contains no underscore, so
	// rule out an absent marker without parsing the entire image history.
	if !mayContainCompactionTrigger(raw) {
		return false
	}
	isTrigger := func(v gjson.Result) bool {
		return v.Type == gjson.String && strings.EqualFold(strings.TrimSpace(v.Str), "compaction_trigger")
	}
	if isTrigger(gjson.GetBytes(raw, prefix+"type")) {
		return true
	}
	found := false
	types := gjson.GetBytes(raw, prefix+"#.type")
	if !types.IsArray() {
		return false
	}
	types.ForEach(func(_, kind gjson.Result) bool {
		found = isTrigger(kind)
		return !found
	})
	return found
}

func mayContainCompactionTrigger(raw []byte) bool {
	if bytes.Contains(raw, []byte(`\u`)) {
		return true
	}
	const marker = "compaction_trigger"
	const offset = len("compaction")
	for start := 0; start < len(raw); {
		i := bytes.IndexByte(raw[start:], '_')
		if i < 0 {
			break
		}
		i += start
		begin := i - offset
		if begin >= 0 && begin+len(marker) <= len(raw) && bytes.EqualFold(raw[begin:begin+len(marker)], []byte(marker)) {
			return true
		}
		start = i + 1
	}
	return false
}

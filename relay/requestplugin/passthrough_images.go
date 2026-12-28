package requestplugin

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/imagewire"
	"github.com/QuantumNous/new-api/pkg/requestpatch"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// An explicitly enabled factory compressor may change inline Responses images
// on a bound Codex2 destination. Every other mutating hook stays unchecked.
// The incoming storage remains the source of truth for retries and billing.
func ResponsesPassThrough(c *gin.Context, info *relaycommon.RelayInfo, storage common.BodyStorage,
	resolve func(*gin.Context, *relaycommon.RelayInfo) ([32]byte, bool)) ([]byte, *types.NewAPIError) {
	plan := planOf(c)
	if plan == nil {
		return nil, nil
	}
	call := attemptCall(c, info)
	if plan.builtinImageCompression && storage != nil && resolve != nil && jsonRequest(c) &&
		c.Request.URL.Path == "/v1/responses" && info.RelayMode == relayconstant.RelayModeResponses &&
		os.Getenv("ACCODE_PASSTHROUGH_IMAGES") != "0" {
		for _, instance := range plan.scope(StageOutbound, call.Group, call.Model, call.channelType(), call.Bound) {
			if instance.Plugin == "image-compress" {
				call.imageScope, call.codex2Responses = resolve(c, info)
				break
			}
		}
	}
	return plan.passThrough(c, info, storage, call)
}

type passImageSlots map[string]imagewire.ImageSlot

func passImages(body []byte) passImageSlots {
	slots := make(passImageSlots)
	imagewire.VisitImages(body, func(slot imagewire.ImageSlot) {
		if len(slots) < 512 {
			path := fmt.Sprintf("/input/%d/%s/%d/image_url", slot.Item, slot.List, slot.Part)
			slots[path] = slot
		}
	})
	return slots
}

// Replace exact string spans only. The normal JSON patch writer re-encodes
// the document, which would change whitespace, ordering or literal spellings.
func (slots passImageSlots) replace(body []byte, ops []requestpatch.Operation) ([]byte, error) {
	type edit struct {
		start, end int
		value      []byte
	}
	edits := make([]edit, 0, len(ops))
	size := len(body)
	for _, op := range ops {
		pos, ok := slots[op.Path]
		if !ok || op.Op != "replace" || len(op.Value) >= pos.End-pos.Start || !gjson.ValidBytes(op.Value) ||
			!bytes.HasPrefix(op.Value, []byte(`"data:image/`)) || !bytes.Contains(op.Value, []byte(";base64,")) {
			return nil, errors.New("invalid passthrough image replacement")
		}
		edits = append(edits, edit{pos.Start, pos.End, op.Value})
		size -= pos.End - pos.Start - len(op.Value)
	}
	sort.Slice(edits, func(i, j int) bool { return edits[i].start < edits[j].start })
	out := make([]byte, 0, max(0, size))
	last := 0
	for _, e := range edits {
		if e.start < last || e.end > len(body) {
			return nil, errors.New("overlapping image replacements")
		}
		out = append(out, body[last:e.start]...)
		out = append(out, e.value...)
		last = e.end
	}
	return append(out, body[last:]...), nil
}

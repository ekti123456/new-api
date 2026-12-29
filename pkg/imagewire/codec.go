// Package imagewire implements a lossless, opt-in HTTP body encoding.
// Both peers parse image positions from the original JSON. No field in a
// public JSON request is ever treated as a reference.
package imagewire

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
)

const (
	Encoding   = "accode-images-v1"
	Offer      = "X-Accode-Images"
	Stored     = "X-Accode-Images-Stored"
	Missing    = "X-Accode-Images-Missing"
	magic      = "AIM1"
	minPart    = 4096
	maxParts   = 512
	maxBody    = 128 << 20
	headerSize = 4 + 4 + 32 + 2
	entrySize  = 4 + 4 + 16 + 2
)

var (
	ErrMiss    = errors.New("image references unavailable")
	ErrCorrupt = errors.New("invalid image reference frame")
	ErrLarge   = errors.New("restored body too large")
)

type Scope [32]byte

// Length framing avoids ambiguous combinations of identity fields.
func NewScope(fields ...string) Scope {
	h := sha256.New()
	var buf [8]byte
	for _, s := range fields {
		binary.BigEndian.PutUint64(buf[:], uint64(len(s)))
		h.Write(buf[:])
		h.Write([]byte(s))
	}
	var k Scope
	h.Sum(k[:0])
	return k
}

type receipt [16]byte

func nonce() receipt {
	var id receipt
	rand.Read(id[:])
	return id
}
func (r receipt) String() string { return hex.EncodeToString(r[:]) }
func parseReceipt(token string) (receipt, bool) {
	var r receipt
	if len(token) != 32 {
		return r, false
	}
	_, err := hex.Decode(r[:], []byte(token))
	return r, err == nil && r != receipt{}
}

func ValidOffer(v string) bool { _, ok := parseReceipt(v); return ok }

func ClearHeaders(h http.Header) {
	h.Del(Offer)
	h.Del(Stored)
	h.Del(Missing)
}

type ref struct {
	ticket receipt
	index  uint16
}
type span struct {
	start, end int
	link       ref
}
type Images struct {
	spans       []span
	Bytes       int64
	Reused      int
	ReusedBytes int64
}

func (s Images) Count() int { return len(s.spans) }

// ImageSlot identifies a quoted image_url string in a Responses input.
type ImageSlot struct {
	Item, Part int
	List       string
	Start, End int
	Bytes      int
}

// Only admit unambiguous fields. Some JSON readers use the first value of
// a duplicate key, others the last. No transformations are safe in that case.
// Read all relevant members together to avoid scanning large image data
// once per field.
func members(obj gjson.Result, names ...string) (out [3]gjson.Result, valid bool) {
	valid = true
	obj.ForEach(func(key, value gjson.Result) bool {
		for i, name := range names {
			if key.Str != name {
				continue
			}
			if out[i].Exists() {
				valid = false
				return false
			}
			out[i] = value
			break
		}
		return true
	})
	return
}

// VisitImages skips URLs, schemas, text and nested JSON strings. The callback
// sees byte positions only. Raw values are never persisted in an index.
func VisitImages(body []byte, visit func(ImageSlot)) int64 {
	if len(body) > maxBody || !bytes.Contains(body, []byte("image_url")) || !gjson.ValidBytes(body) {
		return 0
	}
	// The input stays immutable for the duration of this synchronous walk.
	// Neither gjson results nor borrowed strings escape the function.
	root := gjson.Parse(unsafe.String(unsafe.SliceData(body), len(body)))
	if !root.IsObject() {
		return 0
	}
	fields, ok := members(root, "input")
	input := fields[0]
	if !ok || !input.IsArray() {
		return 0
	}
	var total int64
	last, i := 0, -1
	input.ForEach(func(_, item gjson.Result) bool {
		i++
		if !item.IsObject() {
			return true
		}
		fields, ok := members(item, "type", "content", "output")
		if !ok || (fields[0].Exists() && fields[0].Type != gjson.String) {
			return true
		}
		key, list := "content", fields[1]
		switch fields[0].Str {
		case "function_call_output", "custom_tool_call_output":
			key, list = "output", fields[2]
		case "", "message":
		default:
			return true
		}
		if !list.IsArray() {
			return true
		}
		j := -1
		list.ForEach(func(_, part gjson.Result) bool {
			j++
			if !part.IsObject() {
				return true
			}
			fields, ok := members(part, "type", "image_url")
			if !ok || fields[0].Str != "input_image" {
				return true
			}
			value := fields[1]
			if value.Type != gjson.String || len(value.Str) < 11 || !strings.EqualFold(value.Str[:11], "data:image/") {
				return true
			}
			at := value.Index
			end := at + len(value.Raw)
			if at <= last || end > len(body) || !bytes.Equal(body[at:end], []byte(value.Raw)) {
				return true
			}
			total += int64(len(value.Str))
			if visit != nil {
				visit(ImageSlot{i, j, key, at, end, len(value.Str)})
			}
			last = end
			return true
		})
		return true
	})
	return total
}

func Scan(body []byte) Images {
	var result Images
	if len(body) < minPart {
		return result
	}
	result.Bytes = VisitImages(body, func(slot ImageSlot) {
		if slot.End-slot.Start >= minPart && len(result.spans) < maxParts {
			result.spans = append(result.spans, span{start: slot.Start, end: slot.End})
		}
	})
	return result
}

func sizeLimit(limit int) int {
	if limit <= 0 || limit > maxBody {
		return maxBody
	}
	return limit
}

func pack(body []byte, images Images) []byte {
	if images.Reused == 0 {
		return nil
	}
	out := make([]byte, 0, len(body)-int(images.ReusedBytes)+headerSize+images.Reused*entrySize)
	out = append(out, magic...)
	out = binary.BigEndian.AppendUint32(out, uint32(len(body)))
	sum := sha256.Sum256(body)
	out = append(out, sum[:]...)
	out = binary.BigEndian.AppendUint16(out, uint16(images.Reused))
	for _, sp := range images.spans {
		if sp.link == (ref{}) {
			continue
		}
		out = binary.BigEndian.AppendUint32(out, uint32(sp.start))
		out = binary.BigEndian.AppendUint32(out, uint32(sp.end-sp.start))
		out = append(out, sp.link.ticket[:]...)
		out = binary.BigEndian.AppendUint16(out, sp.link.index)
	}
	last := 0
	for _, sp := range images.spans {
		if sp.link == (ref{}) {
			continue
		}
		out = append(out, body[last:sp.start]...)
		last = sp.end
	}
	return append(out, body[last:]...)
}

func (c *Cache) Restore(scope Scope, wire []byte, limit int) ([]byte, Images, error) {
	var empty Images
	if len(wire) < headerSize || string(wire[:4]) != magic {
		return nil, empty, ErrCorrupt
	}
	n := int(binary.BigEndian.Uint32(wire[4:]))
	count := int(binary.BigEndian.Uint16(wire[40:]))
	if n < 0 || n > sizeLimit(limit) {
		return nil, empty, ErrLarge
	}
	prefix := headerSize + count*entrySize
	if count == 0 || count > maxParts || prefix > len(wire) || len(wire) >= n {
		return nil, empty, ErrCorrupt
	}
	spans := make([]span, count)
	remaining := n - (len(wire) - prefix)
	last := 0
	for i := range spans {
		p := wire[headerSize+i*entrySize:]
		start, size := int(binary.BigEndian.Uint32(p)), int(binary.BigEndian.Uint32(p[4:]))
		if start <= last || start > n || size < minPart || size > n-start || size > remaining {
			return nil, empty, ErrCorrupt
		}
		var id receipt
		copy(id[:], p[8:24])
		idx := binary.BigEndian.Uint16(p[24:])
		if id == (receipt{}) || idx >= maxParts {
			return nil, empty, ErrCorrupt
		}
		spans[i] = span{start: start, end: start + size, link: ref{id, idx}}
		last = start + size
		remaining -= size
	}
	if remaining != 0 {
		return nil, empty, ErrCorrupt
	}
	// A miss is detected before allocating the expanded body. The caller
	// may request the full body once, before any model or billing action.
	parts, ok := c.lookup(scope, spans)
	if !ok {
		return nil, empty, ErrMiss
	}
	out := make([]byte, 0, n)
	rest := wire[prefix:]
	for i, sp := range spans {
		gap := sp.start - len(out)
		if gap < 0 || gap > len(rest) || len(parts[i]) != sp.end-sp.start {
			return nil, empty, ErrCorrupt
		}
		out = append(out, rest[:gap]...)
		rest = rest[gap:]
		out = append(out, parts[i]...)
	}
	out = append(out, rest...)
	sum := sha256.Sum256(out)
	if len(out) != n || !bytes.Equal(sum[:], wire[8:40]) {
		return nil, empty, ErrCorrupt
	}
	images := Scan(out)
	j := 0
	for i, sp := range images.spans {
		if j < len(spans) && sp.start == spans[j].start && sp.end == spans[j].end {
			images.spans[i].link = spans[j].link
			images.ReusedBytes += int64(sp.end - sp.start)
			j++
		}
	}
	if j != count {
		return nil, empty, ErrCorrupt
	}
	images.Reused = j
	return out, images, nil
}

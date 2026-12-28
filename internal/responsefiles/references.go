package responsefiles

import (
	"bytes"
	"strings"

	"github.com/tidwall/gjson"
)

// Inspect only protocol positions. A file_id inside a prompt, arbitrary tool
// result, arguments, metadata or JSON Schema must never affect routing.
type Reference struct {
	Hash  string
	Video bool
}

func Hashes(refs []Reference) []string {
	ids := make([]string, len(refs))
	for i, ref := range refs {
		ids[i] = ref.Hash
	}
	return ids
}

func References(body []byte) ([]Reference, *Error) {
	if !bytes.Contains(body, []byte("file_id")) && !bytes.Contains(body, []byte("input_video_reference")) && !bytes.Contains(body, []byte(`\u`)) {
		return nil, nil
	}
	var refs []Reference
	seen := make(map[Reference]struct{})
	var invalid *Error
	inspect := func(part gjson.Result) bool {
		if !part.IsObject() {
			return true
		}
		var kind, id, execution string
		var duplicate, hasID bool
		part.ForEach(func(k, v gjson.Result) bool {
			switch k.Str {
			case "type":
				duplicate = duplicate || kind != ""
				kind = v.Str
			case "file_id":
				duplicate = duplicate || hasID
				id = v.Str
				hasID = true
			case "execution":
				duplicate = duplicate || execution != ""
				execution = v.Str
			}
			return true
		})
		video := kind == "input_video_reference" || kind == "video_read_call" || kind == "video_metadata_call"
		if kind == "input_video_reference" {
			if execution != "server" && execution != "client" || execution == "client" && (hasID || strings.TrimSpace(part.Get("video_id").Str) == "") || execution == "server" && (!hasID || part.Get("video_id").Exists()) {
				invalid = Invalid("Use execution=server with file_id or execution=client with video_id")
				return false
			}
		}
		if !hasID {
			return true
		}
		if duplicate || video && (!ValidID(id) || execution == "client") {
			invalid = Invalid("Invalid video file reference")
			return false
		}
		if !video && !ValidID(id) {
			return true
		}
		ref := Reference{Hash: Digest(id), Video: video}
		if _, ok := seen[ref]; !ok {
			refs = append(refs, ref)
			seen[ref] = struct{}{}
		}
		return true
	}
	gjson.ParseBytes(body).ForEach(func(key, items gjson.Result) bool {
		if key.Str != "input" || !items.IsArray() {
			return true
		}
		items.ForEach(func(_, item gjson.Result) bool {
			if !inspect(item) {
				return false
			}
			item.ForEach(func(k, v gjson.Result) bool {
				if (k.Str == "content" || k.Str == "output") && v.IsArray() {
					v.ForEach(func(_, part gjson.Result) bool { return inspect(part) })
				}
				return invalid == nil
			})
			return invalid == nil
		})
		return invalid == nil
	})
	return refs, invalid
}

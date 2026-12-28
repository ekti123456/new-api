// Package mediainput checks structured request inputs before channel billing.
package mediainput

import (
	"encoding/base64"
	"io"
	"net/url"
	"path"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
)

func mediaType(value string) bool {
	value, _, _ = strings.Cut(value, ";")
	value = strings.TrimSpace(value)
	return (len(value) >= 6 && (strings.EqualFold(value[:6], "audio/") || strings.EqualFold(value[:6], "video/"))) ||
		strings.EqualFold(value, "application/ogg") || strings.EqualFold(value, "application/vnd.apple.mpegurl")
}

// Only examine a declared attachment, never a URL mentioned in a prompt.
// Remote URLs are not fetched. Unlabelled data URLs need at most a header.
func mediaFile(value string) bool {
	value = strings.TrimSpace(value)
	if len(value) >= 5 && strings.EqualFold(value[:5], "data:") {
		header, data, _ := strings.Cut(value[5:], ",")
		if mediaType(header) {
			return true
		}
		mime, _, _ := strings.Cut(header, ";")
		if mime != "" && !strings.EqualFold(mime, "application/octet-stream") {
			return false
		}
		if strings.HasSuffix(strings.ToLower(header), ";base64") {
			// Bound both encoded and decoded reads, even for malformed data.
			src := io.LimitReader(strings.NewReader(data), 1024)
			media, _ := sniffMedia(base64.NewDecoder(base64.StdEncoding, src))
			return media
		}
		return false
	}
	if i := strings.IndexAny(value, "?#"); i >= 0 {
		value = value[:i]
	}
	if strings.Contains(value, "%") {
		if decoded, err := url.PathUnescape(value); err == nil {
			value = decoded
		}
	}
	ext := path.Ext(value)
	if len(ext) > 6 {
		return false
	}
	switch strings.ToLower(ext) {
	case ".wav", ".mp3", ".m4a", ".aac", ".flac", ".ogg", ".oga", ".opus", ".aif", ".aiff", ".amr", ".wma", ".mid", ".midi", ".weba",
		".mp4", ".m4v", ".webm", ".mov", ".avi", ".mkv", ".mpg", ".mpeg", ".ogv", ".wmv", ".flv", ".3gp", ".m3u8", ".m2ts":
		return true
	}
	return false
}

func mediaField(key string) bool {
	switch key {
	case "input_audio", "input_video", "inputaudio", "inputvideo", "audio_url", "video_url", "audiourl", "videourl",
		"audio_file", "video_file", "audio_data", "video_data", "audio_base64", "video_base64",
		"reference_audio", "reference_video", "reference_audios", "reference_videos":
		return true
	}
	return false
}

func isMediaPart(kind string) bool {
	if len(kind) > 40 {
		return false
	}
	kind = strings.ToLower(strings.TrimSpace(kind))
	switch kind {
	case "input_video_reference", "video_read_call", "video_read_call_output", "video_metadata_call", "video_metadata_call_output":
		return true
	}
	return kind == "audio" || kind == "video" || mediaField(kind)
}

// The root audio/voice/format and modalities options configure output. Only
// follow protocol input slots. In particular a schema, a tool's arguments,
// text, or a JSON-looking string result is not an attachment.
func hasMediaJSON(body []byte, task bool) bool {
	// Borrow during this synchronous scan. No Result or string escapes the call.
	raw := unsafe.String(unsafe.SliceData(body), len(body))
	return inspect(gjson.Parse(raw), 0, task)
}

func inspect(value gjson.Result, depth int, task bool) bool {
	if value.Type != gjson.JSON || depth > 64 {
		return false
	}
	// ForEach unescapes string values even if the callback ignores them.
	// For large tool results check for structured parts without materializing
	// the text. Ambiguous or escaped keys take the ordinary path.
	if depth > 0 && len(value.Raw) >= 1024 && value.IsObject() &&
		strings.Contains(value.Raw, `"output"`) {
		switch value.Get("type").Str {
		case "function_call_output", "custom_tool_call_output":
			if !value.Get("output.#").Exists() && !strings.Contains(value.Raw, `\u`) &&
				strings.Count(value.Raw, `"output"`) == 1 {
				return false
			}
		}
	}
	found := false
	value.ForEach(func(name, v gjson.Result) bool {
		if name.Type == gjson.Number { // array index
			found = inspect(v, depth+1, task)
			return !found
		}
		if len(name.Str) > 48 || (v.Type != gjson.JSON && v.Str == "") {
			return true
		}
		key := strings.ToLower(name.Str)
		switch key {
		case "type":
			found = isMediaPart(v.Str) || v.Str == "input_audio_buffer.append" || v.Str == "input_video_buffer.append"
		case "mime_type", "mimetype", "media_type", "mediatype", "content_type", "contenttype":
			found = mediaType(v.Str)
		case "audio", "video":
			// A chat history item may carry audio by id. At the top level an
			// output configuration such as audio:{voice,format} must remain valid.
			switch {
			case v.Type == gjson.String:
				found = depth > 0 || mediaFile(v.Str)
			case v.IsObject():
				found = v.Get("id").Str != "" || v.Get("data").Str != "" || v.Get("url").Str != "" ||
					v.Get("file_id").Str != "" || inspect(v, depth+1, task)
			}
		case "file_name", "filename", "file_url", "file_uri", "fileuri", "fileurl", "url", "uri":
			found = mediaFile(v.Str)
		case "data":
			found = len(v.Str) >= 5 && strings.EqualFold(v.Str[:5], "data:") && mediaFile(v.Str)
		case "file", "file_data", "filedata", "source", "image_url", "image", "input_reference", "attachment":
			found = mediaFile(v.Str) || inspect(v, depth+1, task)
		case "attachments", "files", "images", "references":
			if v.IsArray() {
				v.ForEach(func(_, ref gjson.Result) bool {
					found = mediaFile(ref.Str) || inspect(ref, depth+1, task)
					return !found
				})
			}
		case "input", "messages", "contents", "content", "parts", "inline_data", "inlinedata",
			"system", "system_instruction", "systeminstruction", "instructions", "item", "items", "inputs", "instances", "requests":
			found = inspect(v, depth+1, task)
		case "output":
			// Only actual tool results carry input parts in their output.
			if v.IsArray() {
				switch value.Get("type").Str {
				case "function_call_output", "custom_tool_call_output", "tool_call_output", "mcp_tool_call_output":
					found = inspect(v, depth+1, task)
				}
			}
		case "response":
			// Realtime response.create nests its input under response.
			found = depth == 0 && inspect(v.Get("input"), depth+1, task)
		case "metadata":
			// TaskSubmitReq accepts either an object or a JSON-encoded object.
			// Ordinary message metadata is never parsed as input.
			if task && depth == 0 {
				if v.Type == gjson.String {
					v = gjson.Parse(v.Str)
				}
				found = inspect(v, depth+1, task)
			}
		default:
			found = mediaField(key)
		}
		return !found
	})
	return found
}

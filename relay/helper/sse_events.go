package helper

import (
	"bufio"
	"errors"
	"io"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

type streamFrame struct {
	Name string
	Data string
}

func isHeartbeatName(name string) bool {
	if name == "" || len(name) > len("response.keepalive") {
		return false
	}
	switch strings.ToLower(name) {
	case "ping", "pong", "heartbeat", "keepalive", "keep-alive", "keep_alive", "response.keepalive":
		return true
	}
	return false
}

// Some providers use named SSE events or JSON pings instead of comments.
// Preserve the frame for the adapter; only its effect on progress changes.
func (f streamFrame) isHeartbeat() bool {
	if isHeartbeatName(f.Name) {
		return true
	}
	if strings.HasPrefix(f.Data, "{") {
		kind := gjson.Get(f.Data, "type").Str
		if kind == "" {
			kind = gjson.Get(f.Data, "event").Str
		}
		return isHeartbeatName(kind)
	}
	name := f.Data
	if strings.HasPrefix(name, "[") && strings.HasSuffix(name, "]") {
		name = name[1 : len(name)-1]
	}
	return isHeartbeatName(name)
}

// SSEEventScanner preserves the one-line fast path (including compatible
// senders without blank separators). Only an unfinished JSON value needs
// buffering. Raw line activity is recorded separately from complete events.
type SSEEventScanner struct {
	lines              *bufio.Scanner
	onLine             func() bool
	onBufferedProgress func()
	keepalive          chan<- struct{}
	started            bool
	jsonEvents         bool
	limit              int
	frame              streamFrame
	err                error
}

func NewOpenAIEventScanner(body io.Reader) *SSEEventScanner {
	return &SSEEventScanner{lines: NewStreamScanner(body), limit: getScannerBufferSize(), jsonEvents: true}
}

func (s *SSEEventScanner) Text() string      { return s.frame.Data }
func (s *SSEEventScanner) EventName() string { return s.frame.Name }
func (s *SSEEventScanner) Err() error {
	if s.err != nil {
		return s.err
	}
	return s.lines.Err()
}

func (s *SSEEventScanner) Scan() bool {
	if s.err != nil {
		return false
	}
	s.frame = streamFrame{}
	var pending strings.Builder
	for s.lines.Scan() {
		if s.onLine != nil && !s.onLine() {
			return false
		}
		line := s.lines.Text()
		if !s.started {
			s.started = true
			line = strings.TrimPrefix(line, "\ufeff")
		}
		if line == "" {
			if pending.Len() != 0 {
				break
			}
			s.frame.Name = ""
			continue
		}
		if strings.HasPrefix(line, "event:") {
			s.frame.Name = ""
			if len(line) <= 144 {
				name := strings.TrimSpace(line[6:])
				if s.jsonEvents || isHeartbeatName(name) {
					s.frame.Name = name
				}
			}
			continue
		}
		// The restricted progress marker is consumed at this hop. It
		// never becomes an event or a downstream payload.
		if line == ": codex2api-buffered-progress-v1" && s.onBufferedProgress != nil {
			s.onBufferedProgress()
			continue
		}
		// Recognize only the fixed Codex2 transport comment. Never pass
		// arbitrary upstream comments or diagnostic metadata to the client.
		if line == codexKeepalive && s.keepalive != nil {
			// Coalesce pending pulses without blocking the reader or taking
			// space in the queue for real events.
			select {
			case s.keepalive <- struct{}{}:
			default:
			}
			continue
		}
		var data string
		switch {
		case strings.HasPrefix(line, "data:"):
			data = strings.TrimSpace(line[5:])
		case strings.TrimSpace(line) == "[DONE]":
			data = "[DONE]"
		default:
			continue
		}
		if data == "" {
			continue
		}
		if data == "[DONE]" && isFailureEventName(s.frame.Name) {
			s.err = errors.New("error event cannot end a successful upstream stream")
			return false
		}
		if pending.Len() == 0 {
			if !s.jsonEvents || data == "[DONE]" || (data[0] != '{' && data[0] != '[') || gjson.Valid(data) {
				s.frame.Data = data
				return true
			}
		}
		// An attacker cannot evade the scanner limit by splitting a giant
		// event into short fields. Join once at the boundary, not once per line.
		if len(data) > s.limit-pending.Len()-1 {
			s.err = errors.New("upstream SSE event exceeds scanner limit")
			return false
		}
		if pending.Len() > 0 {
			pending.WriteByte('\n')
		}
		pending.WriteString(data)
	}
	if pending.Len() == 0 || s.lines.Err() != nil {
		return false
	}
	data := pending.String()
	if strings.Contains(data, "\n") {
		if !gjson.Valid(data) {
			s.err = errors.New("malformed multiline upstream SSE event")
			return false
		}
		// Newlines in a valid JSON document occur outside string values. Keep
		// numbers and escapes byte-for-byte while forwarding a single data field.
		data = strings.ReplaceAll(data, "\n", " ")
	}
	s.frame.Data = data
	return true
}

func isFailureEventName(name string) bool {
	return name == "error" || name == "response.failed" || name == "response.error"
}

func responseTerminalType(kind, status string, nestedError, topError, incomplete bool) string {
	if kind == "response.error" && nestedError {
		return "response.failed"
	}
	if kind != "response.done" && kind != "response.completed" {
		return kind
	}
	switch {
	case status == "failed" || nestedError || topError:
		return "response.failed"
	case status == "cancelled" || status == "canceled":
		return "response." + status
	case status == "incomplete" || (status == "" && incomplete):
		return "response.incomplete"
	case status == "" || status == "completed":
		return "response.completed"
	default:
		// A purported terminal still marked queued or in progress is not a success.
		return "response.failed"
	}
}

// NormalizeResponsesWSTerminal is called only for decoded Responses terminal
// frames, after dispatch verification. Preserve all unrelated fields verbatim.
func NormalizeResponsesWSTerminal(kind string, body []byte) (string, []byte) {
	target := responseTerminalType(kind, gjson.GetBytes(body, "response.status").Str,
		gjson.GetBytes(body, "response.error").IsObject(), gjson.GetBytes(body, "error").IsObject(),
		gjson.GetBytes(body, "response.incomplete_details").IsObject())
	if target != kind {
		if updated, err := sjson.SetBytes(body, "type", target); err == nil {
			return target, updated
		}
	}
	return kind, body
}

// NormalizeOpenAIEvent runs after any signed policy carrier has been checked
// against the original frame. An explicit error never becomes a completion.
func NormalizeOpenAIEvent(name, data string) string {
	if name == "" && !strings.Contains(data, `"response.`) {
		return data
	}
	kind := gjson.Get(data, "type").Str
	target := kind
	if target == "" && strings.HasPrefix(name, "response.") && len(name) <= 128 {
		for _, ch := range name {
			if !(ch == '.' || ch == '_' || ch == '-' || ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z') {
				return data
			}
		}
		target = name
	}
	if isFailureEventName(name) {
		target = name
	}
	switch target {
	case "response.done", "response.completed", "response.error":
		target = responseTerminalType(target, gjson.Get(data, "response.status").Str,
			gjson.Get(data, "response.error").IsObject(), gjson.Get(data, "error").IsObject(),
			gjson.Get(data, "response.incomplete_details").IsObject())
	}
	if target == kind || !gjson.Valid(data) || !gjson.Parse(data).IsObject() {
		return data
	}
	updated, err := sjson.Set(data, "type", target)
	if err != nil {
		return data
	}
	return updated
}

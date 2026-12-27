package common

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type StreamEndReason string

const (
	StreamEndReasonNone        StreamEndReason = ""
	StreamEndReasonDone        StreamEndReason = "done"
	StreamEndReasonTimeout     StreamEndReason = "timeout"
	StreamEndReasonClientGone  StreamEndReason = "client_gone"
	StreamEndReasonScannerErr  StreamEndReason = "scanner_error"
	StreamEndReasonHandlerStop StreamEndReason = "handler_stop"
	StreamEndReasonEOF         StreamEndReason = "eof"
	StreamEndReasonPanic       StreamEndReason = "panic"
	StreamEndReasonPingFail    StreamEndReason = "ping_fail"
)

const maxStreamErrorEntries = 20

type StreamErrorEntry struct {
	Message   string
	Timestamp time.Time
}

type StreamStatus struct {
	EndReason  StreamEndReason
	EndError   error
	delivery   StreamDeliveryStatus
	httpStream *httpStreamObservation

	mu         sync.Mutex
	Errors     []StreamErrorEntry
	ErrorCount int
}

type StreamDeliveryStatus struct {
	TerminalEvent          string `json:"terminal_event,omitempty"`
	ResponseStatus         string `json:"response_status,omitempty"`
	IncompleteReason       string `json:"incomplete_reason,omitempty"`
	TerminalReceivedAt     int64  `json:"terminal_received_at_unix_ms,omitempty"`
	TerminalFlushedAt      int64  `json:"terminal_flushed_at_unix_ms,omitempty"`
	ClientCanceledAt       int64  `json:"client_canceled_at_unix_ms,omitempty"`
	UsageDrainStartedAt    int64  `json:"usage_drain_started_at_unix_ms,omitempty"`
	UsageDrainFinishedAt   int64  `json:"usage_drain_finished_at_unix_ms,omitempty"`
	UsageDrainLimitMS      int64  `json:"usage_drain_limit_ms,omitempty"`
	UsageDrainEnd          string `json:"usage_drain_end,omitempty"`
	DownstreamBytes        *int64 `json:"downstream_bytes,omitempty"`
	FirstDownstreamWriteAt int64  `json:"first_downstream_write_at_unix_ms,omitempty"`
	TerminalWrite          string `json:"terminal_write,omitempty"`
	UsageSource            string `json:"usage_source,omitempty"`
	UsageAfterCancel       bool   `json:"usage_after_cancel,omitempty"`
}

func NewStreamStatus() *StreamStatus {
	return &StreamStatus{}
}

// Only attach a timestamp when the relay has actually classified a disconnect.
// Normal net/http request cleanup must not turn a delivered stream into a failure.
func (s *StreamStatus) recordDisconnectLocked() {
	if s.delivery.ClientCanceledAt == 0 {
		s.delivery.ClientCanceledAt = time.Now().UnixMilli()
	}
	if s.httpStream != nil {
		if at := s.httpStream.canceledAt.Load(); at > 0 && at < s.delivery.ClientCanceledAt {
			s.delivery.ClientCanceledAt = at
		}
	}
}

// A receipt may be read by the worker before the main loop starts its timer.
// Preserve the first transition to usage-only reading on either path.
func (s *StreamStatus) BeginUsageDrain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.delivery.UsageDrainStartedAt == 0 {
		s.delivery.UsageDrainStartedAt = time.Now().UnixMilli()
	}
}

// Called after the reader and the delivery worker stop. An event already
// queued at EOF or at the timer boundary can still carry the final receipt.
func (s *StreamStatus) FinishUsageDrain(limit time.Duration, reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.delivery.UsageDrainStartedAt == 0 || s.delivery.UsageDrainFinishedAt != 0 {
		return
	}
	s.delivery.UsageDrainFinishedAt = time.Now().UnixMilli()
	s.delivery.UsageDrainLimitMS = limit.Milliseconds()
	switch {
	case s.delivery.UsageSource == "upstream":
		reason = "receipt"
	case s.delivery.TerminalEvent != "":
		reason = "terminal_without_usage"
	case reason == "":
		reason = "stream_closed"
	}
	s.delivery.UsageDrainEnd = reason
}

func (s *StreamStatus) SetEndReason(reason StreamEndReason, err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if reason == StreamEndReasonClientGone {
		s.recordDisconnectLocked()
	}
	terminalFlushed := s.delivery.TerminalEvent != "" && s.delivery.TerminalWrite == "flushed"
	if s.EndReason == StreamEndReasonNone || (reason == StreamEndReasonDone && s.EndReason == StreamEndReasonClientGone && terminalFlushed) {
		s.EndReason = reason
		s.EndError = err
	}
}

// FinishHTTPDisconnect runs after the scanner and delivery worker have
// stopped. A fast upstream EOF or [DONE] can win the scanner race without
// the downstream ever receiving a terminal event.
func (s *StreamStatus) FinishHTTPDisconnect(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recordDisconnectLocked()
	if s.delivery.TerminalWrite == "flushed" {
		return
	}
	switch s.EndReason {
	case StreamEndReasonNone, StreamEndReasonEOF, StreamEndReasonDone:
		s.EndReason, s.EndError = StreamEndReasonClientGone, err
	}
}

// ConfirmHTTPCompletion is called after both workers have joined. The reader
// may see a trailing reset before the writer flushes the preceding completion.
// Never clear an interrupted write, a failed event, or a missing receipt.
func (s *StreamStatus) ConfirmHTTPCompletion() {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.delivery
	if s.EndReason != StreamEndReasonScannerErr || s.ErrorCount != 0 || d.TerminalWrite != "flushed" || d.UsageSource != "upstream" {
		return
	}
	if (d.TerminalEvent == "response.completed" || d.TerminalEvent == "response.done") && d.ResponseStatus == "completed" {
		s.EndReason, s.EndError = StreamEndReasonDone, nil
	}
}

func (status *StreamStatus) ObserveTerminal(eventType, responseStatus, incompleteReason string) {
	if status == nil {
		return
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	status.delivery.TerminalEvent = eventType
	status.delivery.ResponseStatus = responseStatus
	status.delivery.IncompleteReason = incompleteReason
	status.delivery.TerminalReceivedAt = time.Now().UnixMilli()
	status.delivery.TerminalWrite = "pending"
}

func (status *StreamStatus) RecordTerminalWrite(err error) {
	if status == nil {
		return
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	if err != nil {
		status.delivery.TerminalWrite = "failed"
		return
	}
	status.delivery.TerminalWrite = "flushed"
	status.delivery.TerminalFlushedAt = time.Now().UnixMilli()
}

// RecordUndeliveredTerminal is used only for events read after disconnection.
func (status *StreamStatus) RecordUndeliveredTerminal(hasUsage bool) {
	status.mu.Lock()
	defer status.mu.Unlock()
	status.delivery.TerminalWrite = "skipped"
	status.delivery.UsageAfterCancel = hasUsage
}

func (status *StreamStatus) SetUsageSource(source string) {
	if status == nil {
		return
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	status.delivery.UsageSource = source
}

func (status *StreamStatus) DeliverySnapshot() StreamDeliveryStatus {
	if status == nil {
		return StreamDeliveryStatus{}
	}
	status.mu.Lock()
	defer status.mu.Unlock()
	delivery := status.delivery
	if o := status.httpStream; o != nil {
		n := o.written.Load()
		delivery.DownstreamBytes = &n
		delivery.FirstDownstreamWriteAt = o.firstWriteAt.Load()
	}
	return delivery
}

func (s *StreamStatus) RecordError(msg string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ErrorCount++
	if len(s.Errors) < maxStreamErrorEntries {
		s.Errors = append(s.Errors, StreamErrorEntry{
			Message:   msg,
			Timestamp: time.Now(),
		})
	}
}

func (s *StreamStatus) HasErrors() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ErrorCount > 0
}

func (s *StreamStatus) TotalErrorCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ErrorCount
}

func (s *StreamStatus) IsNormalEnd() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.EndReason == StreamEndReasonDone ||
		s.EndReason == StreamEndReasonEOF ||
		s.EndReason == StreamEndReasonHandlerStop
}

// CompletedChatTurn is stricter than IsNormalEnd. A clean EOF after partial
// output is not proof that the upstream accepted and completed the turn.
func (s *StreamStatus) CompletedChatTurn() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.EndError != nil || s.ErrorCount != 0 || s.delivery.ClientCanceledAt != 0 {
		return false
	}
	switch s.delivery.TerminalEvent {
	case "":
		return s.EndReason == StreamEndReasonDone
	case "response.completed", "response.done", "chat.completion.done":
		return s.delivery.TerminalWrite == "flushed" &&
			(s.delivery.ResponseStatus == "" || s.delivery.ResponseStatus == "completed")
	default:
		return false
	}
}

func (s *StreamStatus) Summary() string {
	if s == nil {
		return "StreamStatus<nil>"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := &strings.Builder{}
	fmt.Fprintf(b, "reason=%s", s.EndReason)
	if s.EndError != nil {
		fmt.Fprintf(b, " end_error=%q", s.EndError.Error())
	}
	if s.ErrorCount > 0 {
		fmt.Fprintf(b, " soft_errors=%d", s.ErrorCount)
	}
	return b.String()
}

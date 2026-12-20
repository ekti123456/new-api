package helper

import (
	"context"
	"errors"
	"strings"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
)

// Called only after joining the scanner and the writer. Keep local causes
// separate from remote reset evidence. EOF alone says nothing about who closed.
func finishStreamRead(ctx context.Context, info *relaycommon.RelayInfo, read relaycommon.StreamReadEvidence, started time.Time) {
	if !info.StartTime.IsZero() {
		started = info.StartTime
	}
	read.ElapsedMS = time.Since(started).Milliseconds()
	st := info.StreamStatus
	normal := st.EndReason == relaycommon.StreamEndReasonDone || st.IsNormalEnd() && st.DeliverySnapshot().UsageSource == "upstream"
	if read.ElapsedMS < 60_000 && normal && ctx.Err() == nil && !st.HasErrors() {
		return
	}
	if deadline, ok := ctx.Deadline(); ok {
		read.ParentDeadline = deadline.UnixMilli()
	}
	switch {
	case st.EndReason == relaycommon.StreamEndReasonTimeout:
		read.Cancel = "scanner_idle"
	case st.EndReason == relaycommon.StreamEndReasonPingFail:
		read.Cancel = "heartbeat_write"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		read.Cancel = "parent_deadline"
	case ctx.Err() != nil:
		read.Cancel = "downstream_canceled"
	case st.EndReason == relaycommon.StreamEndReasonClientGone:
		read.Cancel = "downstream_write"
	case errors.Is(st.EndError, context.DeadlineExceeded):
		read.Cancel = "upstream_deadline"
	}
	if err := st.EndError; err != nil && read.ProtocolMajor == 2 && st.EndReason == relaycommon.StreamEndReasonScannerErr {
		msg := err.Error()
		if strings.Contains(msg, "stream error:") {
			read.Reset = "upstream_read"
			if strings.Contains(msg, "received from peer") {
				read.Reset = "upstream_peer"
			}
		}
	}
	info.StreamRead = &read
}

package service

import (
	"errors"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/require"
)

func TestStreamLogHonorsUpstreamAndWriteFailuresDespiteCleanEOF(t *testing.T) {
	for _, tc := range []struct {
		event, status string
		writeErr      error
		want          string
	}{
		{"response.completed", "completed", nil, "ok"},
		{"response.failed", "failed", nil, "error"},
		{"response.error", "failed", nil, "error"},
		{"response.done", "failed", nil, "error"},
		{"response.incomplete", "incomplete", nil, "ok"},
		{"response.completed", "completed", errors.New("writer closed"), "error"},
	} {
		t.Run(tc.event, func(t *testing.T) {
			st := relaycommon.NewStreamStatus()
			st.ObserveTerminal(tc.event, tc.status, "")
			st.SetEndReason(relaycommon.StreamEndReasonDone, nil)
			st.RecordTerminalWrite(tc.writeErr)
			out := map[string]any{}
			appendStreamStatus(&relaycommon.RelayInfo{IsStream: true, StreamStatus: st}, out)
			require.Equal(t, tc.want, out["stream_status"].(map[string]any)["status"])
		})
	}
}

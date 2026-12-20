package helper

import (
	"context"
	"errors"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/require"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestStreamReadEvidenceSeparatesResetAndDeadline(t *testing.T) {
	for _, tc := range []struct{ text, reset string }{{"stream error: stream ID 3; CANCEL; received from peer", "upstream_peer"}, {"stream error: stream ID 3; PROTOCOL_ERROR", "upstream_read"}, {"unexpected EOF", ""}} {
		body := io.MultiReader(strings.NewReader("data: partial\n\n: ping\n\n"), iotest.ErrReader(errors.New(tc.text)))
		c, resp, info := setupStreamTest(t, body)
		resp.ProtoMajor = 2
		info.StartTime = time.Now().Add(-600 * time.Second)
		info.DisablePing = true
		ctx, cancel := context.WithTimeout(c.Request.Context(), time.Minute)
		c.Request = c.Request.WithContext(ctx)
		scanStream(c, resp, info, func(string, *StreamResult) {}, nil, time.Second)
		cancel()
		d := info.StreamRead
		require.NotNil(t, d)
		require.GreaterOrEqual(t, d.ElapsedMS, int64(600000))
		require.NotZero(t, d.LastDataAt)
		require.GreaterOrEqual(t, d.LastLineAt, d.LastDataAt)
		require.NotZero(t, d.ParentDeadline)
		require.Equal(t, tc.reset, d.Reset)
		require.Empty(t, d.Cancel)
	}
	info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus()}
	info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonTimeout, nil)
	finishStreamRead(t.Context(), info, relaycommon.StreamReadEvidence{}, time.Now())
	require.Equal(t, "scanner_idle", info.StreamRead.Cancel)
	require.Zero(t, info.StreamRead.LastDataAt)
}

package helper

import (
	"io"
	"testing"
	"testing/synctest"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamProgressDeadlineIgnoresKeepalives(t *testing.T) {
	streamPingSettings(t, 0, 5)
	for _, tc := range []struct {
		name, pulse string
		afterData   bool
	}{
		{"before first event", ": keepalive\n\n", false},
		{"after first event", ": keepalive\n\n", true},
		{"metadata", "id: 22\nretry: 5000\n: comment\n\n", true},
		{"unfinished event", "data: {\n: comment\n", false},
		{"named ping", "event: ping\ndata: {}\n\n", true},
		{"JSON heartbeat", "data: {\"type\":\"heartbeat\"}\n\n", false},
		{"provider ping", "data: {\"event\":\"ping\"}\n\n", true},
		{"text ping", "data: [PING]\n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				in, out := io.Pipe()
				defer out.Close()
				c, resp, info := setupStreamTest(t, in)
				resp.Body = in
				start := time.Now()
				go StreamScannerWithUsage(c, resp, info, func(string, *StreamResult) {}, func(string) bool { return false })
				if tc.afterData {
					_, err := io.WriteString(out, "data: {\"type\":\"response.created\"}\n\n")
					require.NoError(t, err)
				}
				for range 2 {
					time.Sleep(2 * time.Second)
					_, err := io.WriteString(out, tc.pulse)
					require.NoError(t, err)
				}
				time.Sleep(time.Second)
				synctest.Wait()
				require.NotNil(t, info.StreamRead)
				assert.Equal(t, relaycommon.StreamEndReasonTimeout, info.StreamStatus.EndReason)
				assert.Equal(t, start.Add(4*time.Second).UnixMilli(), info.StreamRead.LastLineAt)
				if tc.afterData {
					assert.Equal(t, start.UnixMilli(), info.StreamRead.LastDataAt)
					assert.Equal(t, 1, info.ReceivedResponseCount)
				} else {
					assert.Zero(t, info.StreamRead.LastDataAt)
					assert.Zero(t, info.ReceivedResponseCount)
				}
				_, err := io.WriteString(out, tc.pulse)
				assert.ErrorIs(t, err, io.ErrClosedPipe)
			})
		})
	}
}

func TestStreamProgressDeadlineRenewsForRealEvents(t *testing.T) {
	streamPingSettings(t, 0, 300)
	synctest.Test(t, func(t *testing.T) {
		in, out := io.Pipe()
		defer out.Close()
		c, resp, info := setupStreamTest(t, in)
		resp.Body = in
		var received []string
		go StreamScannerWithUsage(c, resp, info, func(data string, _ *StreamResult) {
			received = append(received, data)
		}, func(string) bool { return false })
		events := []string{
			`{"type":"response.reasoning_summary_text.delta","delta":"thinking"}`,
			`{"type":"response.function_call_arguments.delta","delta":"ping"}`,
			`{"type":"response.output_text.delta","delta":"keepalive"}`,
			`{"type":"response.completed"}`,
		}
		for _, event := range events {
			time.Sleep(4 * time.Minute)
			_, err := io.WriteString(out, "data: "+event+"\n\n")
			require.NoError(t, err)
		}
		_, err := io.WriteString(out, "data: [DONE]\n\n")
		require.NoError(t, err)
		synctest.Wait()
		assert.Equal(t, events, received)
		assert.Equal(t, relaycommon.StreamEndReasonDone, info.StreamStatus.EndReason)
	})
}

package helper

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPStreamCancellationBeforeHeadersPreservesReceiptClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, resp, info := setupStreamTest(t, strings.NewReader("data: usage\n\n"))
		ctx, cancel := context.WithCancel(c.Request.Context())
		c.Request = c.Request.WithContext(ctx)
		defer TrackHTTPStream(c, info)()

		// Reset an uncommitted attempt. A retry has a fresh status but the
		// same client, which leaves before upstream headers arrive.
		info.BeginHTTPStreamAttempt()
		info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonScannerErr, io.ErrUnexpectedEOF)
		info.ResetUncommittedStream()
		canceled := time.Now().UnixMilli()
		cancel()
		synctest.Wait()
		time.Sleep(31 * time.Second) // virtual time before the HTTP body is available
		headers := time.Now().UnixMilli()
		StreamScannerWithUsage(c, resp, info, func(string, *StreamResult) {
			t.Error("wrote to disconnected client")
		}, func(s string) bool {
			if s != "usage" {
				return false
			}
			info.StreamStatus.ObserveTerminal("response.completed", "completed", "")
			info.StreamStatus.SetUsageSource("upstream")
			info.StreamStatus.RecordUndeliveredTerminal(true)
			return true
		})

		d := info.StreamStatus.DeliverySnapshot()
		assert.Equal(t, relaycommon.StreamEndReasonClientGone, info.StreamStatus.EndReason)
		assert.Equal(t, canceled, d.ClientCanceledAt)
		assert.Equal(t, headers, d.UsageDrainStartedAt)
		assert.Equal(t, headers, d.UsageDrainFinishedAt)
		assert.Equal(t, "receipt", d.UsageDrainEnd)
		assert.Equal(t, streamUsageGrace.Milliseconds(), d.UsageDrainLimitMS)
		assert.Equal(t, headers, d.TerminalReceivedAt)
		assert.Equal(t, "skipped", d.TerminalWrite)
		assert.True(t, d.UsageAfterCancel)
		require.NotNil(t, d.DownstreamBytes)
		assert.Zero(t, *d.DownstreamBytes)
		assert.Zero(t, d.FirstDownstreamWriteAt)
	})
}

func TestResponsesReceiptAroundDrainDeadline(t *testing.T) {
	const wait = 5 * time.Second
	for _, tc := range []struct {
		name  string
		delay time.Duration
		want  string
	}{
		{"within", wait - time.Millisecond, "receipt"},
		{"after", wait + time.Millisecond, "deadline"},
		{"no_receipt", time.Second, "terminal_without_usage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader, upstream := io.Pipe()
				defer reader.Close()
				defer upstream.Close()
				c, resp, info := setupStreamTest(t, reader)
				resp.Body = reader
				info.DisablePing = true
				ctx, cancel := context.WithCancel(c.Request.Context())
				c.Request = c.Request.WithContext(ctx)
				defer TrackHTTPStream(c, info)()
				cancel()
				synctest.Wait()
				start := time.Now()
				written := make(chan error, 1)
				go func() {
					time.Sleep(tc.delay)
					_, err := io.WriteString(upstream, "data: terminal\n\n")
					written <- err
					_ = upstream.Close()
				}()
				observed := 0
				scanStream(c, resp, info, func(string, *StreamResult) {
					t.Error("wrote after cancellation")
				}, func(s string) bool {
					observed++
					info.StreamStatus.ObserveTerminal("response.completed", "completed", "")
					hasUsage := tc.want != "terminal_without_usage"
					if hasUsage {
						info.StreamStatus.SetUsageSource("upstream")
					}
					info.StreamStatus.RecordUndeliveredTerminal(hasUsage)
					return true
				}, wait)
				d := info.StreamStatus.DeliverySnapshot()
				require.Equal(t, tc.want, d.UsageDrainEnd)
				require.Equal(t, start.UnixMilli(), d.UsageDrainStartedAt)
				require.Equal(t, start.Add(min(tc.delay, wait)).UnixMilli(), d.UsageDrainFinishedAt)
				if tc.want == "deadline" {
					require.Error(t, <-written)
					require.Zero(t, observed)
					require.Empty(t, d.TerminalEvent)
				} else {
					require.NoError(t, <-written)
					require.Equal(t, 1, observed)
				}
				// A subsequent cleanup has no authority to extend a finished wait.
				info.StreamStatus.FinishUsageDrain(2*wait, "idle")
				require.Equal(t, d, info.StreamStatus.DeliverySnapshot())
			})
		})
	}
}

func TestHTTPStreamCountsWritesThroughTerminalWithoutPings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _, info := setupStreamTest(t, nil)
		original := c.Writer
		stop := TrackHTTPStream(c, info)
		info.BeginHTTPStreamAttempt()
		require.NoError(t, PingData(c))
		require.NoError(t, writeStreamComment(c, codexKeepalive+"\n\n"))
		time.Sleep(time.Second) // separate the heartbeat from the first data write
		first := time.Now().UnixMilli()
		require.NoError(t, ResponseChunkData(c, dto.ResponsesStreamResponse{Type: "delta"}, "你好"))
		time.Sleep(time.Second)
		require.NoError(t, StringData(c, "[DONE]"))
		stop()

		assert.Same(t, original, c.Writer)
		d := info.StreamStatus.DeliverySnapshot()
		require.NotNil(t, d.DownstreamBytes)
		assert.EqualValues(t, len("event: delta\ndata: 你好\n\ndata: [DONE]\n\n"), *d.DownstreamBytes)
		assert.Equal(t, first, d.FirstDownstreamWriteAt)
		assert.Zero(t, d.ClientCanceledAt)
		assert.Zero(t, d.UsageDrainStartedAt)
		assert.Zero(t, d.UsageDrainFinishedAt)
		assert.Empty(t, d.UsageDrainEnd)
	})
}

type interruptedWriter struct{ gin.ResponseWriter }

func (w interruptedWriter) Write(p []byte) (int, error) {
	n, _ := w.ResponseWriter.Write(p[:3])
	return n, io.ErrClosedPipe
}

func TestHTTPStreamReportsPartialLocalWritesAndFlushErrors(t *testing.T) {
	c, _, info := setupStreamTest(t, nil)
	c.Writer = interruptedWriter{c.Writer}
	defer TrackHTTPStream(c, info)()
	info.BeginHTTPStreamAttempt()
	require.ErrorIs(t, StringData(c, "partial"), io.ErrClosedPipe)
	d := info.StreamStatus.DeliverySnapshot()
	require.NotNil(t, d.DownstreamBytes)
	assert.EqualValues(t, 3, *d.DownstreamBytes)
	assert.Positive(t, d.FirstDownstreamWriteAt)

	broken, _ := gin.CreateTestContext(&brokenTerminalFlush{httptest.NewRecorder()})
	broken.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	defer TrackHTTPStream(broken, &relaycommon.RelayInfo{})()
	require.ErrorContains(t, StringData(broken, "[DONE]"), "peer closed while flushing")
}

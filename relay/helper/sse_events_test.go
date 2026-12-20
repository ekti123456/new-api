package helper

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSSEEventStopsOnHeartbeatsAndHonorsErrors(t *testing.T) {
	stream := NewOpenAIEventScanner(strings.NewReader(": ping\n: ping\n: ping\ndata: [DONE]\n"))
	calls := 0
	stream.onLine = func() bool { calls++; return calls < 2 }
	require.False(t, stream.Scan())
	require.Equal(t, 2, calls)
	stream = NewOpenAIEventScanner(strings.NewReader("\ufeffevent: error\ndata: [DONE]\n"))
	require.False(t, stream.Scan())
	require.ErrorContains(t, stream.Err(), "error event")
}

func TestSSEEventLimitAppliesAcrossDataFields(t *testing.T) {
	stream := NewOpenAIEventScanner(strings.NewReader("event: response.completed\ndata: {\ndata: \"response\":\ndata: {\"id\":\"r\"}}\n\n"))
	stream.limit = 20
	require.False(t, stream.Scan())
	require.ErrorContains(t, stream.Err(), "exceeds scanner limit")
}
func TestMultilineSSECannotRepairInvalidJSONString(t *testing.T) {
	stream := NewOpenAIEventScanner(strings.NewReader("data: {\"text\":\"first\ndata: second\"}\n\n"))
	require.False(t, stream.Scan())
	require.ErrorContains(t, stream.Err(), "malformed")
}
func TestSSENameDoesNotLeakAcrossHeartbeatOrEmptyEvents(t *testing.T) {
	stream := NewOpenAIEventScanner(strings.NewReader("event: error\n: heartbeat\n\nevent: response.completed\n: ping\ndata: {\"response\":\ndata: {\"id\":\"r\"}}\n\ndata: {\"type\":\"response.created\"}"))
	require.True(t, stream.Scan())
	require.Equal(t, "response.completed", stream.EventName())
	require.JSONEq(t, `{"response":{"id":"r"}}`, stream.Text())
	require.True(t, stream.Scan())
	require.Empty(t, stream.EventName())
	require.False(t, stream.Scan())
	require.NoError(t, stream.Err())
}

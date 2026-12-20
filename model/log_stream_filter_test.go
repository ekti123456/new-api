package model

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestErrorLogFilterIncludesFailedStreamsWithOwnerAndPageBoundaries(t *testing.T) {
	truncateTables(t)
	records := []Log{
		{Type: LogTypeError, UserId: 1, RequestId: "regular"},
		{Type: LogTypeConsume, UserId: 2, IsStream: true, RequestId: "alias", Other: `{"stream_status":{"status":"ok","end_reason":"done","delivery":{"terminal_event":"response.error"}}}`},
		{Type: LogTypeConsume, UserId: 1, IsStream: true, RequestId: "failed", Other: `{"stream_status":{"status":"error","end_reason":"done","delivery":{"terminal_event":"response.failed"}}}`},
		{Type: LogTypeConsume, UserId: 2, IsStream: true, RequestId: "error-event", Other: `{"stream_status":{"status":"error","end_reason":"eof","delivery":{"terminal_event":"error"}}}`},
		{Type: LogTypeConsume, UserId: 1, IsStream: true, RequestId: "gone", Other: `{"stream_status":{"status":"error","end_reason":"client_gone"}}`},
		{Type: LogTypeConsume, UserId: 1, IsStream: true, RequestId: "eof", Other: `{"stream_status":{"status":"error","end_reason":"eof","errors":["missing terminal"]}}`},
		{Type: LogTypeConsume, UserId: 1, IsStream: true, RequestId: "done", Other: `{"stream_status":{"status":"ok","end_reason":"eof"}}`},
		{Type: LogTypeConsume, UserId: 1, IsStream: true, RequestId: "legacy"},
	}
	require.NoError(t, LOG_DB.Create(&records).Error)
	rows, total, err := GetAllLogs(LogTypeError, 0, 0, "", "", "", 0, 10, 0, "", "", "")
	require.NoError(t, err)
	assert.EqualValues(t, 5, total)
	require.Len(t, rows, 5)
	assert.Equal(t, "eof", rows[0].RequestId)
	rows, total, err = GetUserLogs(1, LogTypeError, 0, 0, "", "", 1, 1, "", "", "")
	require.NoError(t, err)
	assert.EqualValues(t, 3, total)
	require.Len(t, rows, 1)
	assert.Equal(t, "failed", rows[0].RequestId)
	assert.Equal(t, LogTypeConsume, rows[0].Type)
}

package controller

import (
	"net/http"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesWebSocketDoneAliasesRespectOutcomeAndReceipt(t *testing.T) {
	frames := []string{
		`{"type":"response.done","response":{"id":"r1","status":"failed","error":{"code":"upstream_stream_break","message":"stopped"}}}`,
		`{"type":"response.done","response":{"id":"r2","status":"cancelled"}}`,
		`{"type":"response.done","response":{"id":"r3","status":"completed","output":[],"usage":{"input_tokens":1000,"output_tokens":0,"total_tokens":1000,"input_tokens_details":{"cached_tokens":800}}}}`,
	}
	f := newResponsesWSBillingTest(t, `tier("base", p * 2 + c * 10 + cr * 0.2)`, func(ws *websocket.Conn, _ *http.Request) {
		for i, frame := range frames {
			if _, _, err := ws.ReadMessage(); err != nil {
				return
			}
			if i > 0 && !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(frames[i-1]))) {
				return
			}
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, []byte(frame))) {
				return
			}
		}
		_, _, _ = ws.ReadMessage()
	})
	for i, kind := range []string{"response.failed", "response.cancelled", "response.completed"} {
		require.NoError(t, f.client.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"ws-billing","input":"hi"}`)))
		evt := readResponsesWSTestEvent(t, f.client)
		assert.Equal(t, kind, evt["type"])
		assert.Equal(t, []string{"r1", "r2", "r3"}[i], evt["response"].(map[string]any)["id"])
	}
	f.closeAndWait(t)
	require.Equal(t, int32(1), f.connections.Load())
	logs := assertResponsesWSAccounting(t, f, []int{0, 0, 280})
	for i, log := range logs {
		var other map[string]any
		require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
		if i < 2 {
			require.Equal(t, true, other["usage_pending_review"])
		} else {
			require.NotContains(t, other, "usage_pending_review")
			require.Equal(t, float64(800), other["cache_tokens"])
		}
	}
}

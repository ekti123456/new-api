package controller

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRelayTrafficPerWebSocketTurn(t *testing.T) {
	var received, sent atomic.Int64
	fixture := newResponsesWSBillingTest(t, `tier("base",p*2+c*10)`, func(ws *websocket.Conn, _ *http.Request) {
		for i := 0; i < 2; i++ {
			_, incoming, err := ws.ReadMessage()
			if !assert.NoError(t, err) {
				return
			}
			received.Add(int64(len(incoming)))
			out := []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","status":"completed","output":[],"usage":{"input_tokens":800,"output_tokens":10,"total_tokens":810}}}`, i))
			if !assert.NoError(t, ws.WriteMessage(websocket.TextMessage, out)) {
				return
			}
			sent.Add(int64(len(out)))
		}
	})
	require.NoError(t, model.DB.AutoMigrate(&model.RelayTrafficHour{}, &model.RelayURLHour{}))
	stop := sync.OnceFunc(model.StartTrafficRecorder())
	defer stop()
	var upload, download int64
	for i := 0; i < 2; i++ {
		msg := []byte(fmt.Sprintf(`{"type":"response.create","model":"ws-billing","input":"turn %d","client_metadata":{"x-codex-turn-metadata":{"thread_id":"01a06040-0000-7000-8000-000000000011","session_id":"01a06040-0000-7000-8000-000000000011","thread_source":"user","request_kind":"turn"}}}`, i))
		require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, msg))
		upload += int64(len(msg))
		_, data, err := fixture.client.ReadMessage()
		require.NoError(t, err)
		require.Contains(t, string(data), "response.completed")
		download += int64(len(data))
	}
	fixture.closeAndWait(t)
	stop()
	require.Equal(t, int32(1), fixture.connections.Load())
	q, err := model.GetRelayTraffic(t.Context(), model.RelayTrafficQuery{Hours: 24, Page: 1, Group: "session", UserID: fixture.user.Id})
	require.NoError(t, err)
	require.Len(t, q.Items, 1)
	require.Len(t, q.Items[0].SessionTag, 24)
	require.Equal(t, int64(2), q.Totals.Requests)
	require.Equal(t, int64(2), q.Totals.WSRequests)
	require.Equal(t, upload, q.Totals.ClientIn)
	require.Equal(t, download, q.Totals.ClientOut)
	require.Equal(t, received.Load(), q.Totals.UpstreamOut)
	require.Equal(t, sent.Load(), q.Totals.UpstreamIn)
	routes, err := model.GetRelayTraffic(t.Context(), model.RelayTrafficQuery{Hours: 24, Page: 1, Group: "route", UserID: fixture.user.Id})
	require.NoError(t, err)
	require.Len(t, routes.Items, 1)
	require.Equal(t, "WS /v1/responses", routes.Items[0].Route)
	require.Equal(t, q.Totals, routes.Totals)
	t.Logf("WS frame totals client_in=%d upstream_out=%d upstream_in=%d client_out=%d", upload, received.Load(), sent.Load(), download)
}

func TestTrafficControllerRejectsInvalidFilters(t *testing.T) {
	r := gin.New()
	r.GET("/traffic", GetRelayTraffic)
	for _, input := range []string{"group=random", "user_id=-1", "hours=49", "hours=NaN", "page=0", "page=999999999999999999999999", "group=Session"} {
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, httptest.NewRequest(http.MethodGet, "/traffic?"+input, nil))
		require.Equal(t, 400, resp.Code)
	}
}

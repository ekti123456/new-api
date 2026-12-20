package openai

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/i18n"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/mediainput"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestRealtimeMediaInputStopsOnlyBlockedEvents(t *testing.T) {
	require.NoError(t, i18n.Init())
	peers := make(chan *websocket.Conn, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		socket, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		peers <- socket
	}))
	defer server.Close()
	addr := "ws" + strings.TrimPrefix(server.URL, "http")
	client, _, err := websocket.DefaultDialer.Dial(addr, nil)
	require.NoError(t, err)
	defer client.Close()
	incoming := <-peers
	defer incoming.Close()
	outgoing, _, err := websocket.DefaultDialer.Dial(addr, nil)
	require.NoError(t, err)
	defer outgoing.Close()
	upstream := <-peers
	defer upstream.Close()
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodGet, "/v1/realtime", nil)
	info := &relaycommon.RelayInfo{
		ClientWs: incoming, TargetWs: outgoing,
		ChannelMeta: &relaycommon.ChannelMeta{ChannelSetting: dto.ChannelSettings{DisableAudioVideoInput: true}},
	}
	done := make(chan *dto.RealtimeUsage, 1)
	go func() { _, usage := OpenaiRealtimeHandler(c, info); done <- usage }()
	require.NoError(t, client.SetReadDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, upstream.SetReadDeadline(time.Now().Add(5*time.Second)))
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(`{"type":"input_audio_buffer.append","event_id":"clip","audio":"PRIVATE"}`)))
	_, raw, err := client.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, "error", gjson.GetBytes(raw, "type").Str)
	require.Equal(t, string(mediainput.DisabledCode), gjson.GetBytes(raw, "error.code").Str)
	require.Equal(t, "clip", gjson.GetBytes(raw, "error.event_id").Str)
	require.NotContains(t, string(raw), "PRIVATE")
	const allowed = `{"type":"response.create","response":{"modalities":["audio"]}}`
	require.NoError(t, client.WriteMessage(websocket.TextMessage, []byte(allowed)))
	_, forwarded, err := upstream.ReadMessage()
	require.NoError(t, err)
	require.JSONEq(t, allowed, string(forwarded))
	require.NoError(t, client.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(3*time.Second)))
	select {
	case usage := <-done:
		require.NotNil(t, usage)
		require.Zero(t, usage.InputTokenDetails.AudioTokens)
	case <-time.After(5 * time.Second):
		t.Fatal("realtime relay did not close")
	}
}

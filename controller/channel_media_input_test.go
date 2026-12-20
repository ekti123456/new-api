package controller

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relay/mediainput"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChannelMediaInputReselection(t *testing.T) {
	require.NoError(t, i18n.Init())
	open := &model.Channel{Id: 1, Type: constant.ChannelTypeOpenAI, Key: "fixture"}
	restricted := &model.Channel{Id: 2, Type: constant.ChannelTypeOpenAI, Key: "other"}
	restricted.SetSetting(dto.ChannelSettings{PassThroughBodyEnabled: true, DisableAudioVideoInput: true})
	const payload = `{"model":"demo","input":[{"type":"custom_tool_call_output","output":[{"type":"input_audio","audio_url":"data:audio/wav;base64,sample"}]}]}`
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", "/v1/responses/compact", strings.NewReader(payload))
	c.Request.Header.Set("Content-Type", "application/json")
	t.Cleanup(func() { common.CleanupBodyStorage(c) })
	require.Nil(t, middleware.SetupContextForSelectedChannel(c, open, "demo"))
	blocked := middleware.SetupContextForSelectedChannel(c, restricted, "demo")
	require.NotNil(t, blocked)
	require.Equal(t, http.StatusBadRequest, blocked.StatusCode)
	require.Equal(t, mediainput.DisabledCode, blocked.GetErrorCode())
	require.True(t, types.IsSkipRetryError(blocked))
	require.Nil(t, middleware.SetupContextForSelectedChannel(c, open, "demo"))
	require.Nil(t, mediainput.Check(c))
	body, err := common.GetBodyStorage(c)
	require.NoError(t, err)
	data, err := body.Bytes()
	require.NoError(t, err)
	require.Equal(t, payload, string(data))
}

func TestChannelMediaInputResponseAdmission(t *testing.T) {
	var calls atomic.Int32
	fixture := newResponsesWSBillingTest(t, `tier("base", p * 2)`, func(conn *websocket.Conn, _ *http.Request) {
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
			n := calls.Add(1)
			response := fmt.Sprintf(`{"type":"response.completed","response":{"id":"test-%d","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":0,"total_tokens":10}}}`, n)
			if conn.WriteMessage(websocket.TextMessage, []byte(response)) != nil {
				return
			}
		}
	})
	fixture.httpUpstream = func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}
	setDisabled := func(disabled bool) {
		t.Helper()
		s := fixture.channel.GetSetting()
		s.DisableAudioVideoInput = disabled
		s.PassThroughBodyEnabled = true
		fixture.channel.SetSetting(s)
		require.NoError(t, model.DB.Model(fixture.channel).Update("setting", fixture.channel.Setting).Error)
	}
	setDisabled(true)
	const audio = `{"model":"ws-billing","stream":true,"input":[{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,PRIVATE"}]}]}`
	req, err := http.NewRequest(http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(audio))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, 400, resp.StatusCode, string(body))
	require.Equal(t, string(mediainput.DisabledCode), gjson.GetBytes(body, "error.code").Str)
	require.NotContains(t, string(body), "PRIVATE")
	const toolVideo = `{"type":"response.create","event_id":"video-input","model":"ws-billing","input":[{"type":"function_call_output","call_id":"demo","output":[{"type":"input_video","file_id":"PRIVATE"}]}]}`
	const text = `{"type":"response.create","model":"ws-billing","input":"please discuss video_url"}`
	send := func(frame string) map[string]any {
		t.Helper()
		require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, []byte(frame)))
		return readResponsesWSTestEvent(t, fixture.client)
	}
	expectBlocked := func() {
		t.Helper()
		event := send(toolVideo)
		require.Equal(t, "error", event["type"])
		require.EqualValues(t, 400, event["status"])
		require.Equal(t, "video-input", event["event_id"])
		require.Equal(t, string(mediainput.DisabledCode), event["error"].(map[string]any)["code"])
	}
	expectBlocked()
	require.Zero(t, fixture.connections.Load())
	require.Zero(t, calls.Load())
	assertResponsesWSAccounting(t, fixture, nil)
	require.Equal(t, "response.completed", send(text)["type"])
	setDisabled(false)
	require.Equal(t, "response.completed", send(toolVideo)["type"])
	setDisabled(true)
	expectBlocked()
	require.Equal(t, "response.completed", send(text)["type"])
	fixture.closeAndWait(t)
	require.EqualValues(t, 1, fixture.connections.Load())
	require.EqualValues(t, 3, calls.Load())
	assertResponsesWSAccounting(t, fixture, []int{10, 10, 10})
}

func TestChannelMediaInputRemixUsesOriginalChannel(t *testing.T) {
	user, _ := setupResponsesWSRequestTest(t)
	require.NoError(t, model.DB.AutoMigrate(&model.Channel{}, &model.Task{}))
	for _, disabled := range []bool{true, false} {
		ch := &model.Channel{Name: "test", Key: "test", Type: constant.ChannelTypeOpenAI, Status: common.ChannelStatusEnabled}
		ch.SetSetting(dto.ChannelSettings{DisableAudioVideoInput: disabled})
		require.NoError(t, model.DB.Create(ch).Error)
		task := &model.Task{TaskID: fmt.Sprintf("origin-%d", ch.Id), UserId: user.Id, ChannelId: ch.Id}
		require.NoError(t, model.DB.Create(task).Error)
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos/"+task.TaskID+"/remix", nil)
		c.Params = gin.Params{{Key: "video_id", Value: task.TaskID}}
		info := &relaycommon.RelayInfo{UserId: user.Id, ChannelMeta: &relaycommon.ChannelMeta{}, TaskRelayInfo: &relaycommon.TaskRelayInfo{}}
		err := relay.ResolveOriginTask(c, info)
		if disabled {
			require.NotNil(t, err)
			require.Equal(t, http.StatusBadRequest, err.StatusCode)
			require.Equal(t, string(mediainput.DisabledCode), err.Code)
		} else {
			require.Nil(t, err)
			require.Equal(t, ch.Id, info.ChannelId)
		}
	}
}

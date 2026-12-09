package controller

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesHTTPCompressesChannelBoundImageAndLogsBytes(t *testing.T) {
	fixture := newResponsesWSBillingTest(t, `tier("base", c * 2)`, nil)
	originalInstances, err := common.Marshal(request_plugin_setting.GetInstances())
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: string(originalInstances)}))
	})
	require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
		request_plugin_setting.InstancesOption: `[{"id":"compress-images","name":"Compress","plugin":"image-compress","enabled":true,"global":false,"config":{"mode":"lossy","minBytes":512000,"maxSide":2048,"format":"auto","quality":85}}]`,
	}))
	settings := fixture.channel.GetSetting()
	settings.RequestPlugins = []string{"compress-images"}
	fixture.channel.SetSetting(settings)
	require.NoError(t, model.DB.Model(fixture.channel).Update("setting", fixture.channel.Setting).Error)

	var original bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, encoder.Encode(&original, image.NewGray(image.Rect(0, 0, 1024, 512))))
	require.Greater(t, original.Len(), 512000)
	originalURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(original.Bytes())
	body := `{"model":"ws-billing","stream":true,"input":[{"role":"user","content":[{"type":"input_image","image_url":"` + originalURL + `"}]}]}`

	received := make(chan string, 1)
	fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		received <- gjson.GetBytes(payload, "input.0.content.0.image_url").String()
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: "+`{"type":"response.completed","response":{"id":"resp_image","status":"completed","model":"gpt-4o","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}`+"\n\n")
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fixture.gatewayURL+"/v1/responses", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	reply, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(reply))
	require.Contains(t, string(reply), "response.completed")
	<-fixture.httpDone
	require.Len(t, received, 1)
	encoded, isJPEG := strings.CutPrefix(<-received, "data:image/jpeg;base64,")
	require.True(t, isJPEG, "the upstream must receive the compressed image")
	compressed, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	img, err := jpeg.Decode(bytes.NewReader(compressed))
	require.NoError(t, err)
	assert.Equal(t, image.Rect(0, 0, 1024, 512), img.Bounds())
	require.Less(t, len(compressed), original.Len())

	var usage model.Log
	require.NoError(t, model.LOG_DB.Where("type = ? AND token_id = ? AND request_id = ?", model.LogTypeConsume, fixture.token.Id, "responses-http-billing").First(&usage).Error)
	steps := gjson.Get(usage.Other, "admin_info.request_plugins").Array()
	require.Len(t, steps, 1)
	assert.Equal(t, "compress-images", steps[0].Get("instance").String())
	assert.Equal(t, "outbound", steps[0].Get("stage").String())
	assert.EqualValues(t, 1, steps[0].Get("effects").Int())
	media := gjson.Get(usage.Other, "request_plugins.0.media.0")
	assert.EqualValues(t, original.Len(), media.Get("from.bytes").Int())
	assert.EqualValues(t, len(compressed), media.Get("to.bytes").Int())
}

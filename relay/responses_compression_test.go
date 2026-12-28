package relay

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	_ "github.com/QuantumNous/new-api/plugins"
	"github.com/QuantumNous/new-api/relay/requestplugin"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/QuantumNous/new-api/setting/model_setting"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Exercise both entry points with a real destination binding. The mock HTTP
// upstream rejects after capture to avoid involving settlement in this test.
func TestCodexImagePolicyHTTPAndWebSocket(t *testing.T) {
	type capture struct {
		payload []byte
		digest  string
	}
	events := make(chan capture, 2)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		events <- capture{body, r.Header.Get("X-NewAPI-Body-SHA256")}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"fixture","type":"invalid_request_error"}}`)
	}))
	t.Cleanup(upstream.Close)
	t.Setenv("CODEX2API_POLICY_ENABLED", "true")
	t.Setenv("CODEX2API_POLICY_IDENTITY_FORWARD_ENABLED", "true")
	t.Setenv("CODEX2API_POLICY_BINDINGS", fmt.Sprintf(`[{"platform_id":"test","target":%q,"codex_key_fingerprint":"%x","secret":"0123456789abcdef0123456789abcdef","enabled":true}]`, upstream.URL, sha256.Sum256([]byte("selected-channel-key"))))
	t.Setenv("CODEX2API_POLICY_SECRET", "")
	t.Setenv("CODEX2API_POLICY_TARGETS", "")
	passthrough := model_setting.GetGlobalSettings().PassThroughRequestEnabled
	model_setting.GetGlobalSettings().PassThroughRequestEnabled = false
	old, err := common.Marshal(request_plugin_setting.GetInstances())
	require.NoError(t, err)
	t.Cleanup(func() {
		model_setting.GetGlobalSettings().PassThroughRequestEnabled = passthrough
		require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: string(old)}))
	})
	var img bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, enc.Encode(&img, image.NewGray(image.Rect(0, 0, 768, 768))))
	original := "data:image/png;base64," + base64.StdEncoding.EncodeToString(img.Bytes())
	body := []byte(`{"model":"gpt-6.1-sol","input":[{"role":"user","content":[{"type":"input_image","image_url":"` + original + `"}]}],"stream":true,"temperature":0,"generate":false}`)
	for _, scenario := range []struct {
		name, setting                string
		skip, pass, global, rollback bool
	}{
		{name: "existing instance", skip: true},
		{name: "admin opted out", setting: `,"minRequestMiB":0`},
		{name: "raw passthrough below threshold", skip: true, pass: true},
		{name: "channel passthrough applies the bound compressor", setting: `,"minRequestMiB":0`, pass: true},
		{name: "global passthrough applies the bound compressor", setting: `,"minRequestMiB":0`, global: true},
		{name: "raw passthrough rollback preserves even forced images", setting: `,"minRequestMiB":0`, pass: true, rollback: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if scenario.rollback {
				t.Setenv("ACCODE_PASSTHROUGH_IMAGES", "0")
			}
			saved := `[{"id":"images","name":"image","plugin":"image-compress","enabled":true,"config":{"mode":"lossy","minBytes":512000,"maxSide":2048,"format":"auto","quality":85` + scenario.setting + `}}]`
			require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{request_plugin_setting.InstancesOption: saved}))
			var httpImage string
			for _, ws := range []bool{false, true} {
				c, info := responsesFidelityContext(t, body, upstream.URL, scenario.pass)
				if scenario.global {
					originalSetting := model_setting.GetGlobalSettings().PassThroughRequestEnabled
					model_setting.GetGlobalSettings().PassThroughRequestEnabled = true
					t.Cleanup(func() { model_setting.GetGlobalSettings().PassThroughRequestEnabled = originalSetting })
				}
				c.Set("responses_websocket", ws)
				meter := common.BeginTraffic(c)
				c.Request.Header.Set("Session-Id", "01926917-ae08-7311-9aaa-1234aa1b4c0a")
				common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{RequestPlugins: []string{"images"}, PassThroughBodyEnabled: scenario.pass})
				var request dto.OpenAIResponsesRequest
				require.NoError(t, common.Unmarshal(body, &request))
				info.Request = &request
				info.UserId, info.TokenId = 101, 202
				var payload []byte
				if ws {
					_, steps, record, err := requestplugin.SocketIngress(c, types.RelayFormatOpenAIResponses)
					require.Nil(t, err)
					info.SetRequestPluginIngress(steps, record)
					payload, err = buildResponsesWSCreatePayload(c, info, request, []byte("false"), "")
					require.Nil(t, err)
					assert.Equal(t, "response.create", gjson.GetBytes(payload, "type").Str)
				} else {
					steps, record, err := requestplugin.Ingress(c, types.RelayFormatOpenAIResponses)
					require.Nil(t, err)
					info.SetRequestPluginIngress(steps, record)
					failure := ResponsesHelper(c, info)
					require.NotNil(t, failure)
					require.Equal(t, http.StatusBadRequest, failure.StatusCode)
					require.Len(t, events, 1)
					event := <-events
					payload = event.payload
					assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256(payload)), event.digest)
				}
				require.Len(t, info.RequestPluginSteps, 1)
				stats := info.RequestPluginSteps[0].ImageCompression
				got := gjson.GetBytes(payload, "input.0.content.0.image_url").Str
				require.NotEmpty(t, got)
				if (scenario.pass || scenario.global) && !ws {
					require.Equal(t, int64(len(payload)), info.UpstreamRequestBodySize)
					require.True(t, bytes.Equal(body, bytes.Replace(payload, []byte(got), []byte(original), 1)))
				}
				if scenario.rollback {
					assert.Nil(t, stats)
					assert.Equal(t, "unchecked", info.RequestPluginSteps[0].Action)
					require.True(t, got == original)
					if !ws {
						require.Equal(t, sha256.Sum256(body), sha256.Sum256(payload))
					}
				} else if scenario.skip {
					require.NotNil(t, stats)
					assert.True(t, stats.Skipped)
					require.True(t, got == original)
					assert.Empty(t, info.RequestPluginRecord)
				} else {
					require.NotNil(t, stats)
					assert.False(t, stats.Skipped)
					require.True(t, len(got) < len(original))
					require.Len(t, info.RequestPluginRecord, 1)
					require.Len(t, info.RequestPluginRecord[0].Media, 1)
					if ws {
						require.Positive(t, meter.PendingCompression.Load())
					}
				}
				if ws {
					require.True(t, httpImage == got)
				} else {
					httpImage = got
				}
				require.Equal(t, "0", gjson.GetBytes(payload, "temperature").Raw)
				require.Equal(t, "false", gjson.GetBytes(payload, "generate").Raw)
				assert.True(t, gjson.GetBytes(request.Input, "0.content.0.image_url").Str == original)
			}
		})
	}
}

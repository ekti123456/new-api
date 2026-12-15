package requestplugin

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/pkg/jsplugin"
	_ "github.com/QuantumNous/new-api/plugins"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/setting/request_plugin_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const legacyCompressor = `{"mode":"lossy","minBytes":512000,"maxSide":2048,"format":"auto","quality":85}`

// A reproducible, uncompressed PNG above the individual image threshold.
func compressionTestImage(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.NoCompression}
	require.NoError(t, enc.Encode(&b, image.NewGray(image.Rect(0, 0, 768, 768))))
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func TestImageThresholdUsesWholeBodyBeforeMediaPlaceholders(t *testing.T) {
	prefix := `{"model":"gpt","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + compressionTestImage(t) + `"},{"type":"input_text","text":"`
	suffix := `"}]}]}`
	instance := request_plugin_setting.Instance{ID: "photo", Name: "photo", Plugin: "image-compress", Enabled: true, Global: true, Config: []byte(legacyCompressor)}
	const limit = 15 << 20
	for _, tc := range []struct {
		name   string
		size   int
		bound  bool
		config string
		skip   bool
	}{
		{"legacy just below", limit - 1, true, legacyCompressor, true},
		{"exact limit", limit, true, legacyCompressor, false},
		{"above limit", limit + 1, true, legacyCompressor, false},
		{"other destination", 1 << 20, false, legacyCompressor, false},
		{"explicit zero", 1 << 20, true, `{"minRequestMiB":0,"mode":"lossy","minBytes":512000,"maxSide":2048,"format":"auto","quality":85}`, false},
		{"custom threshold", 1 << 20, true, `{"minRequestMiB":1,"mode":"lossy","minBytes":512000,"maxSide":2048,"format":"auto","quality":85}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			item := instance
			item.Config = []byte(tc.config)
			plan := newPlanOf([]request_plugin_setting.Instance{item})
			require.NotNil(t, plan)
			body := []byte(prefix + strings.Repeat("a", tc.size-len(prefix)-len(suffix)) + suffix)
			original := bytes.Clone(body)
			result := plan.Run(t.Context(), Call{Stage: StageOutbound, Body: body, codex2Responses: tc.bound})
			require.Nil(t, result.Failed)
			require.Len(t, result.Steps, 1)
			step := result.Steps[0]
			if tc.bound {
				require.NotNil(t, step.ImageCompression)
				assert.Equal(t, tc.size, step.ImageCompression.BodyBytes)
				assert.Equal(t, tc.skip, step.ImageCompression.Skipped)
			} else {
				assert.Nil(t, step.ImageCompression)
			}
			if tc.skip {
				assert.Equal(t, "skip", step.Action)
				assert.Empty(t, result.Record)
				require.True(t, bytes.Equal(original, result.Body))
				return
			}
			require.Equal(t, "continue", step.Action)
			require.Equal(t, 1, step.Effects)
			require.Len(t, result.Record, 1)
			require.Len(t, result.Record[0].Media, 1)
			assert.Less(t, len(result.Body), len(original))
			assert.Equal(t, "image/jpeg", result.Record[0].Media[0].To.Mime)
		})
	}
}

func TestImageThresholdDoesNotSkipOtherPluginsOrUseStaleInput(t *testing.T) {
	setupPlugins(t, `[
 {"id":"before","name":"before","plugin":"rp-stages","enabled":true,"global":true,"config":{"effects":{"outbound":[{"type":"json.patch","ops":[{"op":"remove","path":"/padding"}]}]}}},
 {"id":"image","name":"image","plugin":"image-compress","enabled":true,"global":true,"config":{"minRequestMiB":1}},
 {"id":"guard","name":"guard","plugin":"rp-stages","enabled":true,"global":true,"config":{"reject":"outbound"}}]`)
	b := []byte(`{"model":"gpt","padding":"` + strings.Repeat("a", 1<<20) + `"}`)
	out := NewPlan().Run(t.Context(), Call{Stage: StageOutbound, Body: b, codex2Responses: true})
	require.Nil(t, out.Failed)
	require.NotNil(t, out.Rejected)
	assert.Equal(t, "guard", out.Rejected.Instance)
	require.Len(t, out.Steps, 3)
	require.NotNil(t, out.Steps[1].ImageCompression)
	assert.True(t, out.Steps[1].ImageCompression.Skipped)
	assert.Equal(t, len(out.Body), out.Steps[1].ImageCompression.BodyBytes)
	assert.JSONEq(t, `{"model":"gpt"}`, string(out.Body))
}

func TestImageOverridesNeverInheritBuiltinBypass(t *testing.T) {
	_, err := jsplugin.DefaultRegistry.Register(`export const meta={apiVersion:1,key:"image-compress",name:"Custom",version:"8.0.0",author:{name:"Test"}};
 export function outbound(){return {action:"reject",code:"blocked.custom",message:"Rejected"}}`, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, jsplugin.DefaultRegistry.Unregister("image-compress")) })
	plan := newPlanOf([]request_plugin_setting.Instance{{ID: "custom", Name: "Custom", Plugin: "image-compress", Enabled: true, Global: true, Config: []byte("{}")}})
	require.NotNil(t, plan)
	out := plan.Run(t.Context(), Call{Stage: StageOutbound, codex2Responses: true, Body: []byte(`{"model":"a"}`)})
	require.NotNil(t, out.Rejected)
	assert.Equal(t, "blocked.custom", out.Rejected.Code)
	assert.Nil(t, out.Steps[0].ImageCompression)
}

func TestCompressorConfigurationAndPreview(t *testing.T) {
	p, ok := jsplugin.DefaultRegistry.GetIgnoringMasterSwitch("image-compress")
	require.True(t, ok)
	for _, tc := range []struct {
		raw  string
		want int
	}{{legacyCompressor, 15}, {`{"minRequestMiB":0}`, 0}, {`{"minRequestMiB":9}`, 9}} {
		config, err := p.ValidateConfig([]byte(tc.raw))
		require.NoError(t, err)
		field := gjson.GetBytes(config, "minRequestMiB")
		require.True(t, field.Exists())
		assert.Equal(t, int64(tc.want), field.Int())
		result := DryRun(t.Context(), DryRunInput{Format: "openai_responses", Path: "/v1/responses", Codex2Responses: true, Body: []byte(`{"model":"gpt","input":[]}`), Instance: &request_plugin_setting.Instance{ID: "one", Plugin: "image-compress", Config: config}})
		require.Len(t, result.Steps, 1)
		require.NotNil(t, result.Steps[0].ImageCompression)
		assert.Equal(t, tc.want != 0, result.Steps[0].ImageCompression.Skipped)
	}
	for _, invalid := range []string{"-1", "129", "1.5", `"0"`} {
		_, err := p.ValidateConfig([]byte(`{"minRequestMiB":` + invalid + "}"))
		assert.Error(t, err)
	}
}

func TestCodexCompressionScopeDoesNotFollowAChannelRetry(t *testing.T) {
	setInstances(t, `[{"id":"images","name":"image","plugin":"image-compress","enabled":true,"config":`+legacyCompressor+`}]`)
	c := newContext("{}", "default")
	c.Request.URL.Path = "/v1/responses"
	c.Set(planContextKey, NewPlan())
	info := newInfo("images")
	info.RelayMode = relayconstant.RelayModeResponses
	body := []byte(`{"model":"gpt","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + compressionTestImage(t) + `"}]}]}`)
	for idx, bound := range []bool{true, false, true} {
		info.ChannelId = idx + 1
		out, apiErr := OutboundWithImageScope(c, info, body, func(*gin.Context, *relaycommon.RelayInfo) ([32]byte, bool) { return [32]byte{}, bound })
		require.Nil(t, apiErr)
		assert.Equal(t, bound, bytes.Equal(body, out))
	}
	info.RelayMode = relayconstant.RelayModeChatCompletions
	out, apiErr := OutboundWithImageScope(c, info, body, func(*gin.Context, *relaycommon.RelayInfo) ([32]byte, bool) {
		t.Fatal("non-Responses route resolved a Codex2 image scope")
		return [32]byte{}, false
	})
	require.Nil(t, apiErr)
	require.Less(t, len(out), len(body))
}

package requestplugin

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/jsplugin"
	"github.com/QuantumNous/new-api/pkg/requestpatch"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const enabledPassImages = `{"id":"photo","name":"photo","plugin":"image-compress","enabled":true,"global":true,"config":{"minRequestMiB":0,"mode":"lossy","minBytes":512000,"maxSide":2048,"format":"auto","quality":85}}`

func TestResponsesPassThroughCompressesOnlyActualImages(t *testing.T) {
	setupPlugins(t, `[{"id":"other","name":"other","plugin":"rp-stages","enabled":true,"global":true,"config":{"reject":"outbound"}},`+enabledPassImages+`]`)
	imageURL := "data:image/png;base64," + compressionTestImage(t)
	original := " \n" + `{ "model" : "gpt", "extra":1.0e+2, "dup":"a","dup":"b","unknown":"` + imageURL + `", "input":[
	 {"role":"user","content":[{"type":"input_image", "image_url":"` + imageURL + `","detail":"high"},{"type":"input_text","text":"\u0026"}]},
	 {"type":"function_call_output","output":[{"type":"input_image","image_url":"` + imageURL + `"}]}], "tools":[] }` + "\t\n"
	c := newContext(original, "vip")
	c.Request.URL.Path = "/v1/responses"
	c.Set(planContextKey, NewPlan())
	storage, err := common.GetBodyStorage(c)
	require.NoError(t, err)
	defer common.CleanupBodyStorage(c)
	info := newInfo()
	info.RelayMode = relayconstant.RelayModeResponses
	resolve := func(*gin.Context, *relaycommon.RelayInfo) ([32]byte, bool) { return [32]byte{2}, true }
	got, apiErr := ResponsesPassThrough(c, info, storage, resolve)
	require.Nil(t, apiErr)
	require.NotEmpty(t, got, "%+v", info.RequestPluginSteps)
	require.Equal(t, "unchecked", stepOf(t, info.RequestPluginSteps, "other", StageOutbound).Action)
	require.Equal(t, "continue", stepOf(t, info.RequestPluginSteps, "other", StageEgress).Action)
	first := gjson.GetBytes(got, "input.0.content.0.image_url").Str
	require.True(t, strings.HasPrefix(first, "data:image/jpeg;base64,"))
	encoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(first, "data:image/jpeg;base64,"))
	require.NoError(t, err)
	im, err := jpeg.Decode(bytes.NewReader(encoded))
	require.NoError(t, err)
	require.Equal(t, 768, im.Bounds().Dx())
	require.Equal(t, first, gjson.GetBytes(got, "input.1.output.0.image_url").Str)
	require.True(t, bytes.Equal([]byte(original), bytes.ReplaceAll(got, []byte(first), []byte(imageURL))), "non-image bytes changed")
	untouched, err := storage.Bytes()
	require.NoError(t, err)
	require.True(t, bytes.Equal(untouched, []byte(original)))
	t.Logf("passthrough PNG: original=%d changed=%d removed=%d", len(original), len(got), len(original)-len(got))
	for _, tc := range []struct {
		name            string
		bound, disabled bool
		path            string
	}{
		{"rollback", true, true, "/v1/responses"}, {"unbound", false, false, "/v1/responses"}, {"compact", true, false, "/v1/responses/compact"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.disabled {
				t.Setenv("ACCODE_PASSTHROUGH_IMAGES", "0")
			}
			c.Request.URL.Path = tc.path
			f := newInfo()
			f.RelayMode = relayconstant.RelayModeResponses
			got, apiErr := ResponsesPassThrough(c, f, storage, func(*gin.Context, *relaycommon.RelayInfo) ([32]byte, bool) { return [32]byte{1}, tc.bound })
			require.Nil(t, apiErr)
			require.Nil(t, got)
			require.Equal(t, "unchecked", stepOf(t, f.RequestPluginSteps, "photo", StageOutbound).Action)
		})
	}
}

func TestResponsesPassThroughHonorsThresholdAndEgress(t *testing.T) {
	setupPlugins(t, `[`+strings.Replace(enabledPassImages, `"minRequestMiB":0`, `"minRequestMiB":15`, 1)+`,{"id":"guard","name":"guard","plugin":"rp-stages","enabled":true,"global":true,"config":{"reject":"egress"}}]`)
	c := newContext(`{"model":"gpt","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,`+compressionTestImage(t)+`"}]}]}`, "vip")
	c.Request.URL.Path = "/v1/responses"
	c.Set(planContextKey, NewPlan())
	info := newInfo()
	info.RelayMode = relayconstant.RelayModeResponses
	storage, err := common.GetBodyStorage(c)
	require.NoError(t, err)
	defer common.CleanupBodyStorage(c)
	got, apiErr := ResponsesPassThrough(c, info, storage, func(*gin.Context, *relaycommon.RelayInfo) ([32]byte, bool) { return [32]byte{19}, true })
	require.NotNil(t, apiErr)
	require.Nil(t, got)
	require.Equal(t, "skip", stepOf(t, info.RequestPluginSteps, "photo", StageOutbound).Action)
	require.Equal(t, "reject", stepOf(t, info.RequestPluginSteps, "guard", StageEgress).Action)
}

func TestResponsesPassThroughRejectsCustomCompressorAndForeignPaths(t *testing.T) {
	_, err := jsplugin.DefaultRegistry.Register(`export const meta={apiVersion:1,key:"image-compress",name:"Custom",version:"8.0.0",author:{name:"Test"}};
 export function outbound(){return {action:"reject",code:"blocked.custom",message:"Rejected"}}`, jsplugin.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, jsplugin.DefaultRegistry.Unregister("image-compress")) })
	setupPlugins(t, `[{"id":"custom","name":"custom","plugin":"image-compress","enabled":true,"global":true,"config":{}}]`)
	c := newContext(`{"model":"gpt"}`, "vip")
	c.Request.URL.Path = "/v1/responses"
	c.Set(planContextKey, NewPlan())
	f := newInfo()
	f.RelayMode = relayconstant.RelayModeResponses
	storage, err := common.GetBodyStorage(c)
	require.NoError(t, err)
	defer common.CleanupBodyStorage(c)
	got, apiErr := ResponsesPassThrough(c, f, storage, func(*gin.Context, *relaycommon.RelayInfo) ([32]byte, bool) {
		t.Fatal("not a built-in compressor")
		return [32]byte{}, true
	})
	require.Nil(t, apiErr)
	require.Nil(t, got)
	require.Equal(t, "unchecked", stepOf(t, f.RequestPluginSteps, "custom", StageOutbound).Action)
	body := []byte(`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,QUJD","image_url":"data:image/png;base64,QkNE"}]}]}`)
	slots := passImages(body)
	require.Empty(t, slots)
	_, err = slots.replace(body, []requestpatch.Operation{{Op: "replace", Path: "/tools/0", Value: []byte(`"data:image/png;base64,MA=="`)}})
	require.Error(t, err)
}

func TestResponsesImageCompressionRespectsOriginalDetail(t *testing.T) {
	setupPlugins(t, "["+enabledPassImages+"]")
	photo := "data:image/png;base64," + compressionTestImage(t)
	for _, disabled := range []bool{false, true} {
		control := ""
		if disabled {
			control = `"image":{"context_compression":"disabled"},`
		}
		raw := `{` + control + `"input":[{"role":"user","content":[{"type":"input_image","image_url":"` + photo + `","detail":"original"},{"type":"input_image","detail":"high","image_url":"` + photo + `"}]},{"type":"function_call_output","output":[{"type":"input_image","detail":"original","image_url":"` + photo + `"}]}]}`
		c := newContext(raw, "vip")
		c.Request.URL.Path = "/v1/responses"
		c.Set(planContextKey, NewPlan())
		storage, err := common.GetBodyStorage(c)
		require.NoError(t, err)
		info := newInfo()
		info.RelayMode = relayconstant.RelayModeResponses
		out, apiErr := ResponsesPassThrough(c, info, storage, func(*gin.Context, *relaycommon.RelayInfo) ([32]byte, bool) { return [32]byte{7}, true })
		common.CleanupBodyStorage(c)
		require.Nil(t, apiErr)
		if disabled {
			require.True(t, len(out) == 0 || string(out) == raw)
			continue
		}
		require.True(t, gjson.GetBytes(out, "input.0.content.0.image_url").Str == photo)
		require.True(t, gjson.GetBytes(out, "input.1.output.0.image_url").Str == photo)
		require.True(t, strings.HasPrefix(gjson.GetBytes(out, "input.0.content.1.image_url").Str, "data:image/jpeg;"))
	}
}

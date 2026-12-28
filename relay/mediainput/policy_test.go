package mediainput

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/i18n"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func mediaRequest(t *testing.T, route, ct, body string) *gin.Context {
	t.Helper()
	require.NoError(t, i18n.Init())
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, route, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", ct)
	c.Request.Header.Set("Accept-Language", "zh-CN")
	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{DisableAudioVideoInput: true})
	t.Cleanup(func() { common.CleanupBodyStorage(c) })
	return c
}

func TestDisabledInputTypes(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"hosted video", `{"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"file-test"}]}]}`},
		{"client video", `{"input":[{"role":"user","content":[{"type":"input_video_reference","execution":"client","video_id":"clip"}]}]}`},
		{"video result", `{"input":[{"type":"video_read_call_output","output":{"audio":{"start_seconds":0},"frames":[{"timestamp_seconds":1}]}}]}`},
		{"inline audio", `{"input":[{"role":"user","content":[{"type":"input_audio","audio_url":"data:audio/wav;base64,secret"}]}]}`},
		{"referenced audio", `{"input":[{"type":"input_audio","file_id":"secret"}]}`},
		{"tool audio", `{"input":[{"type":"custom_tool_call_output","output":[{"type":"input_audio","audio_url":"secret"}]}]}`},
		{"tool video", `{"input":[{"type":"function_call_output","output":[{"type":"input_video","file_id":"secret"}]}]}`},
		{"chat audio", `{"messages":[{"role":"user","content":[{"type":"input_audio","input_audio":{"data":"secret","format":"mp3"}}]}]}`},
		{"chat video", `{"messages":[{"content":[{"type":"video_url","video_url":{"url":"https://files.test/secret"}}]}]}`},
		{"chat audio history", `{"messages":[{"role":"assistant","audio":{"id":"secret"}}]}`},
		{"claude document", `{"messages":[{"content":[{"type":"tool_result","content":[{"type":"document","source":{"type":"base64","media_type":"video/mp4","data":"secret"}}]}]}]}`},
		{"gemini inline", `{"contents":[{"parts":[{"inlineData":{"mimeType":"audio/ogg","data":"secret"}}]}]}`},
		{"gemini file", `{"contents":[{"parts":[{"file_data":{"mime_type":"Video/WebM; codecs=vp8","file_uri":"secret"}}]}]}`},
		{"file data url", `{"input":[{"role":"user","content":[{"type":"input_file","file_data":"data:AuDio/flac;base64,secret"}]}]}`},
		{"generic data url", `{"input":[{"type":"input_file","file_data":"data:application/octet-stream;base64,UklGRiQAAABXQVZFZm10IA=="}]}`},
		{"encoded path", `{"messages":[{"content":[{"file":{"file_url":"https://files.test/secret%2eMP4?key=secret"}}]}]}`},
		{"attachment list", `{"attachments":["notes.pdf","https://files.test/clip.opus"]}`},
		{"file name", `{"input":[{"type":"input_file","filename":"secret.m4a"}]}`},
		{"escaped discriminator", `{"in\u0070ut":[{"type":"input\u005fvideo"}]}`},
		{"later occurrence", `{"input":[{"type":"input_text","text":"hello"}],"input":[{"type":"input_audio"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mediaRequest(t, "/v1/responses", "application/json", tc.body)
			err := Check(c)
			require.NotNil(t, err)
			require.Equal(t, http.StatusBadRequest, err.StatusCode)
			require.Equal(t, DisabledCode, err.GetErrorCode())
			require.True(t, types.IsSkipRetryError(err))
			require.Equal(t, "音视频输入已关闭。", err.Error())
		})
	}
}

func TestMediaSettingAllowsTextImagesAndOutputOptions(t *testing.T) {
	for _, tc := range []struct{ name, route, body string }{
		{"prompt", "/v1/responses", `{"input":"Please discuss input_audio, video_url and file.mp4"}`},
		{"image", "/v1/responses", `{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,ABC"},{"type":"input_file","filename":"sheet.pdf","file_data":"data:application/pdf;base64,abc"}]}]}`},
		{"tool strings and schema", "/v1/responses", `{"input":[{"type":"function_call","arguments":"{\"type\":\"input_audio\"}"},{"type":"function_call_output","output":"data:audio/wav;base64,aa"}],"tools":[{"type":"function","parameters":{"properties":{"audio_url":{"type":"string"}}}}],"metadata":{"video_url":"memo"}}`},
		{"output only", "/v1/chat/completions", `{"modalities":["text","audio"],"audio":{"voice":"nova","format":"wav"},"messages":[{"role":"user","content":"sing"}]}`},
		{"tts", "/v1/audio/speech", `{"input":"a.wav","response_format":"mp3","voice":"alloy"}`},
		{"generate", "/v1/videos", `{"prompt":"describe video","size":"1024x768","input_reference":"scene.png","audio":true}`},
		{"gemini voice", "/v1beta/models/gemini:generateContent", `{"contents":[{"parts":[{"text":"audio/mp3"},{"inlineData":{"data":"test","mimeType":"image/png"}}]}],"generationConfig":{"responseModalities":["AUDIO"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mediaRequest(t, tc.route, "application/json", tc.body)
			require.Nil(t, Check(c))
			require.Nil(t, Check(c))
			raw, err := io.ReadAll(c.Request.Body)
			require.NoError(t, err)
			require.Equal(t, tc.body, string(raw))
		})
	}
}

func TestMediaPolicyFollowsChannelAndReplacedBody(t *testing.T) {
	c := mediaRequest(t, "/v1/responses/compact", "application/json", `{"input":"text"}`)
	require.Nil(t, Check(c))
	common.CleanupBodyStorage(c)
	stored, err := common.CreateBodyStorage([]byte(`{"input":[{"type":"input_video"}]}`))
	require.NoError(t, err)
	c.Set(common.KeyBodyStorage, stored)
	require.Equal(t, DisabledCode, Check(c).GetErrorCode())
	common.SetContextKey(c, constant.ContextKeyChannelSetting, dto.ChannelSettings{PassThroughBodyEnabled: true})
	require.Nil(t, Check(c))
}

func TestLargeToolOutputOnlyChecksStructuredMedia(t *testing.T) {
	text := strings.Repeat(`text\n`, 1024)
	prefix := `{"input":[{"type":"custom_tool_call_output","call_id":"call","output":`
	for _, tc := range []struct {
		output string
		block  bool
	}{
		{`"` + text + `video_url"`, false},
		{`[{"type":"input_text","text":"` + text + `"},{"type":"input_audio","file_id":"f"}]`, true},
		{`"` + text + `","output":[{"type":"input_video","file_id":"f"}]`, true},
	} {
		require.Equal(t, tc.block, hasMediaJSON([]byte(prefix+tc.output+`}]}`), false))
	}
}

func TestMediaInputRoutes(t *testing.T) {
	for _, route := range []string{"/v1/audio/transcriptions", "/v1/audio/translations"} {
		c := mediaRequest(t, route, "multipart/form-data", "")
		require.Equal(t, DisabledCode, Check(c).GetErrorCode())
	}
	c := mediaRequest(t, "/v1/videos", "application/json", `{"metadata":{"content":[{"video_url":{"url":"https://assets.test/ref"}}]}}`)
	c.Set("relay_mode", relayconstant.RelayModeVideoSubmit)
	require.Equal(t, DisabledCode, Check(c).GetErrorCode())
	c = mediaRequest(t, "/v1/videos", "application/json", `{"metadata":"{\"content\":[{\"type\":\"video_url\"}]}"}`)
	c.Set("relay_mode", relayconstant.RelayModeVideoSubmit)
	require.Equal(t, DisabledCode, Check(c).GetErrorCode())
	c = mediaRequest(t, "/v1/tasks/sample", "application/x-www-form-urlencoded", "input_reference=https%3A%2F%2Ftest.invalid%2Fmovie.mov")
	require.Equal(t, DisabledCode, Check(c).GetErrorCode())
}

func TestMediaInputMultipart(t *testing.T) {
	for _, tc := range []struct {
		name, file, mime, data string
		block                  bool
	}{
		{"declared sound", "track.bin", "audio/aac", "test", true},
		{"video name", "movie.WEBM", "application/octet-stream", "test", true},
		{"unknown name", "opaque.bin", "application/octet-stream", "RIFF\x24\x00\x00\x00WAVEfmt ", true},
		{"allow image", "cover.png", "image/png", "test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var raw bytes.Buffer
			form := multipart.NewWriter(&raw)
			require.NoError(t, form.WriteField("prompt", "file.mp4"))
			file, err := form.CreatePart(textproto.MIMEHeader{
				"Content-Disposition": {`form-data; name="input_reference"; filename="` + tc.file + `"`},
				"Content-Type":        {tc.mime},
			})
			require.NoError(t, err)
			_, err = io.WriteString(file, tc.data)
			require.NoError(t, err)
			require.NoError(t, form.Close())
			c := mediaRequest(t, "/v1/videos", form.FormDataContentType(), raw.String())
			blocked := Check(c)
			if tc.block {
				require.Equal(t, DisabledCode, blocked.GetErrorCode())
				return
			}
			require.Nil(t, blocked)
			returned, err := io.ReadAll(c.Request.Body)
			require.NoError(t, err)
			require.Equal(t, raw.Bytes(), returned)
		})
	}
}

func TestMediaInputRealtimeFrames(t *testing.T) {
	c := mediaRequest(t, "/v1/realtime", "application/json", "")
	for _, frame := range []string{
		`{"type":"input_audio_buffer.append","audio":"test"}`,
		`{"type":"conversation.item.create","item":{"content":[{"type":"input_audio","audio":"test"}]}}`,
		`{"type":"response.create","response":{"input":[{"type":"input_video"}]}}`,
	} {
		require.Equal(t, DisabledCode, CheckRealtime(c, []byte(frame)).GetErrorCode())
	}
	for _, frame := range []string{
		`{"type":"session.update","session":{"modalities":["audio","text"],"input_audio_format":"pcm16"}}`,
		`{"type":"response.create","response":{"modalities":["audio"]}}`,
		`{"type":"conversation.item.create","item":{"content":[{"type":"input_text","text":"play audio"}]}}`,
	} {
		require.Nil(t, CheckRealtime(c, []byte(frame)))
	}
}

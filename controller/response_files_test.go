package controller

import (
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/internal/responsefiles"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponseFilesPinUserChannelAndProject(t *testing.T) {
	checkFilesRoute(t, "/v1/files")
}
func TestResponseFilesAliasTraffic(t *testing.T) {
	checkFilesRoute(t, "/files")
}
func checkFilesRoute(t *testing.T, route string) {
	user, token := setupResponsesWSRequestTest(t)
	db := model.DB
	require.NoError(t, db.AutoMigrate(&model.Channel{}, &model.Ability{}, &model.ResponseFile{}, &model.RelayTrafficHour{}, &model.RelayURLHour{}))
	other := &model.Token{UserId: user.Id, Key: "otherapikeyforfiles", Status: common.TokenStatusEnabled, ExpiredTime: -1, RemainQuota: 100}
	require.NoError(t, db.Create(other).Error)
	const fileID = "file-abc"
	const read = `{"model":"gpt-6.3-astra","input":[{"role":"user","content":[{"type":"input_video_reference","execution":"server","file_id":"file-abc"}]}],"tools":[{"type":"video_read","execution":"server"}]}`
	clip := "\x00\x00\x00\x14ftypisom\x00\x00\x00\x01isom" + strings.Repeat("m", (1<<20)-20)
	seen := make(chan string, 8)
	uploaded := make(chan int64, 1)
	upstreamReply := make(chan int64, 2)
	stop := sync.OnceFunc(model.StartTrafficRecorder())
	defer stop()
	var payload int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer first", r.Header.Get("Authorization"))
		assert.NotEmpty(t, r.Header.Get("X-NewAPI-Signature"))
		assert.Equal(t, r.Method, r.Header.Get("X-NewAPI-Method"))
		assert.Equal(t, r.URL.Path, r.Header.Get("X-NewAPI-Path"))
		seen <- r.Method + " " + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/files":
			raw, err := io.ReadAll(r.Body)
			if !assert.NoError(t, err) {
				return
			}
			uploaded <- int64(len(raw))
			r.Body = io.NopCloser(bytes.NewReader(raw))
			assert.NoError(t, r.ParseMultipartForm(1024))
			assert.Equal(t, "user_data", r.FormValue("purpose"))
			file, _, err := r.FormFile("file")
			if assert.NoError(t, err) {
				defer file.Close()
				b, err := io.ReadAll(file)
				assert.NoError(t, err)
				assert.Equal(t, clip, string(b))
			}
			n, _ := fmt.Fprintf(w, `{"id":"file-abc","object":"file","expires_at":%d}`, time.Now().Add(time.Hour).Unix())
			upstreamReply <- int64(n)
		case "DELETE /v1/files/file-abc":
			n, _ := fmt.Fprint(w, `{"id":"file-abc","deleted":true}`)
			upstreamReply <- int64(n)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer upstream.Close()
	ch := &model.Channel{Name: "file-fixture", Key: "first\nsecond", Status: common.ChannelStatusEnabled, Type: constant.ChannelTypeOpenAI, Group: "default", Models: responsefiles.Model, BaseURL: &upstream.URL, ChannelInfo: model.ChannelInfo{IsMultiKey: true, MultiKeySize: 2, MultiKeyMode: constant.MultiKeyModePolling}}
	require.NoError(t, db.Create(ch).Error)
	require.NoError(t, db.Create(&model.Ability{ChannelId: ch.Id, Model: responsefiles.Model, Group: "default", Enabled: true}).Error)
	bindTestCodexPolicyChannel(t, ch)
	t.Cleanup(func() {
		require.NoError(t, db.Unscoped().Delete(other).Error)
		require.NoError(t, db.Where("channel_id = ?", ch.Id).Delete(&model.ResponseFile{}).Error)
		require.NoError(t, db.Where("channel_id = ?", ch.Id).Delete(&model.Ability{}).Error)
		require.NoError(t, db.Delete(ch).Error)
	})
	router := gin.New()
	router.Use(middleware.RelayTraffic(), middleware.DecompressRequestMiddleware(), middleware.BodyStorageCleanup(), middleware.TokenAuth(), middleware.Distribute())
	router.POST(route, RelayResponseFiles)
	router.DELETE(route+"/:id", RelayResponseFiles)
	router.POST("/v1/responses", func(c *gin.Context) {
		assert.Equal(t, ch.Id, common.GetContextKeyInt(c, constant.ContextKeyChannelId))
		assert.Equal(t, "first", common.GetContextKeyString(c, constant.ContextKeyChannelKey))
		c.Status(200)
	})
	submit := func(method, path, key string, status int) *httptest.ResponseRecorder {
		t.Helper()
		path = strings.Replace(path, "/v1/files", route, 1)
		req := httptest.NewRequest(method, path+"?test=private-query", nil)
		if method == http.MethodPost && path == route {
			var b bytes.Buffer
			w := multipart.NewWriter(&b)
			require.NoError(t, w.WriteField("purpose", "user_data"))
			p, e := w.CreatePart(textproto.MIMEHeader{"Content-Type": {"video/mp4"}, "Content-Disposition": {`form-data; name="file"; filename="clip.mp4"`}})
			require.NoError(t, e)
			_, e = io.WriteString(p, clip)
			require.NoError(t, e)
			require.NoError(t, w.Close())
			req = httptest.NewRequest(method, path+"?test=private-query", &b)
			req.Header.Set("Content-Type", w.FormDataContentType())
			if status == 200 {
				payload = req.ContentLength
			}
		} else if method == "POST" {
			req = httptest.NewRequest(method, path, strings.NewReader(read))
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Authorization", "Bearer sk-"+key)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, status, rec.Code, rec.Body.String())
		return rec
	}
	rec := submit("POST", "/v1/files", token.Key, 200)
	require.Equal(t, fileID, gjson.GetBytes(rec.Body.Bytes(), "id").Str)
	require.Len(t, seen, 1)
	require.Equal(t, "POST /v1/files", <-seen)
	requestSize, replySize := <-uploaded, <-upstreamReply
	require.Greater(t, requestSize, payload)
	require.Equal(t, int64(rec.Body.Len()), replySize)
	stop()
	page, err := model.GetRelayTraffic(t.Context(), model.RelayTrafficQuery{Group: "route", Hours: 24, Page: 1, UserID: user.Id})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	row := page.Items[0]
	require.Equal(t, "POST "+route, row.Route)
	require.Equal(t, payload, row.ClientIn)
	require.Equal(t, requestSize, row.UpstreamOut)
	require.Equal(t, replySize, row.UpstreamIn)
	require.Equal(t, int64(rec.Body.Len()), row.ClientOut)
	t.Logf("%s client_in=%d upstream_out=%d upstream_in=%d client_out=%d", route, row.ClientIn, row.UpstreamOut, row.UpstreamIn, row.ClientOut)
	stopDelete := sync.OnceFunc(model.StartTrafficRecorder())
	defer stopDelete()
	submit("POST", "/v1/responses", other.Key, 404)
	submit("DELETE", "/v1/files/"+fileID, other.Key, 404)
	submit("POST", "/v1/responses", token.Key, 200)
	require.NoError(t, db.Model(ch).Update("key", "new-key\nsecond").Error)
	submit("POST", "/v1/responses", token.Key, 503)
	require.Empty(t, seen)
	require.NoError(t, db.Model(ch).Update("key", "first\nsecond").Error)
	ch.SetSetting(dto.ChannelSettings{DisableAudioVideoInput: true})
	require.NoError(t, db.Model(ch).Update("setting", ch.Setting).Error)
	submit("POST", "/v1/files", token.Key, 400)
	submit("POST", "/v1/responses", token.Key, 400)
	require.Empty(t, seen)
	rec = submit("DELETE", "/v1/files/"+fileID, token.Key, 200)
	require.True(t, gjson.GetBytes(rec.Body.Bytes(), "deleted").Bool())
	require.Len(t, seen, 1)
	require.Equal(t, "DELETE /v1/files/"+fileID, <-seen)
	stopDelete()
	page, err = model.GetRelayTraffic(t.Context(), model.RelayTrafficQuery{Group: "route", Hours: 24, Page: 1, UserID: user.Id})
	require.NoError(t, err)
	expected := <-upstreamReply
	found := false
	for _, row := range page.Items {
		require.NotContains(t, row.Route, fileID)
		require.NotContains(t, row.Route, "private-query")
		if row.Route == "DELETE "+route+"/:id" {
			found = true
			require.Equal(t, expected, row.UpstreamIn)
			require.Zero(t, row.UpstreamOut)
		}
	}
	require.True(t, found)
	submit("DELETE", "/v1/files/"+fileID, token.Key, 404)
	require.Empty(t, seen)
}

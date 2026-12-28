package middleware

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/imagewire"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func imageMiddlewareRouter(next gin.HandlerFunc, approve bool) *gin.Engine {
	r := gin.New()
	r.Use(ResponsesUploadTimeout(), RelayTraffic(), DecompressRequestMiddleware(), BodyStorageCleanup())
	r.POST("/v1/responses", func(c *gin.Context) {
		id, _ := strconv.Atoi(c.GetHeader("X-Test-User"))
		token, _ := strconv.Atoi(c.GetHeader("X-Test-Token"))
		commit, ok := prepareClientImages(c, id, token, c.GetHeader("X-Test-Rotation"))
		if !ok {
			return
		}
		if !approve {
			c.AbortWithStatus(403)
			return
		}
		if commit != nil {
			commit()
		}
		c.Next()
	}, next)
	return r
}

func TestImageMiddlewareAWriteBReadARead(t *testing.T) {
	prior := clientImages
	cache := imagewire.NewCache(4<<20, time.Minute)
	clientImages = func() *imagewire.Cache { return cache }
	t.Cleanup(func() { clientImages = prior })
	const offer = "410e145053ff7388519d72519d91a255"
	const auth = "Bearer fake"
	payload := []byte(`{"model":"test","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("a", 12000) + `"}]}]}`)
	sender := imagewire.NewSender(20, time.Minute)
	scope := imagewire.NewScope("sender")
	plan := sender.Prepare(scope, payload)
	var dispatches int
	var original, wire int64
	dispatch := func(c *gin.Context) {
		dispatches++
		read, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		require.True(t, bytes.Equal(payload, read))
		body, err := common.GetBodyStorage(c)
		require.NoError(t, err)
		stored, err := body.Bytes()
		require.NoError(t, err)
		require.True(t, bytes.Equal(payload, stored))
		require.Empty(t, c.GetHeader(imagewire.Offer))
		require.Empty(t, c.GetHeader("Content-Encoding"))
		require.Equal(t, int64(len(payload)), c.Request.ContentLength)
		flow := common.RequestTraffic(c)
		if dispatches == 1 {
			original = flow.ClientIn.Load()
		} else {
			wire = flow.ClientIn.Load()
			require.Equal(t, original-wire, flow.UploadSaved.Load())
		}
		c.String(200, "ok")
	}
	r := imageMiddlewareRouter(dispatch, true)
	send := func(server *gin.Engine, p *imagewire.Plan, change func(*http.Request)) *httptest.ResponseRecorder {
		data := p.Wire()
		if data == nil {
			data = payload
		}
		req := httptest.NewRequest("POST", "/v1/responses", bytes.NewReader(data))
		req.Header.Set("Authorization", auth)
		req.Header.Set("Session-Id", "A")
		req.Header.Set("Thread-Id", "A")
		req.Header.Set("X-Test-User", "7")
		req.Header.Set("X-Test-Token", "13")
		req.Header.Set("X-Test-Rotation", "original")
		req.Header.Set("X-Codex-Installation-Id", "device")
		p.Header(req.Header)
		if change != nil {
			change(req)
		}
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		return w
	}
	rejected := send(imageMiddlewareRouter(dispatch, false), plan, nil)
	require.Equal(t, 403, rejected.Code)
	require.Empty(t, rejected.Header().Get(imagewire.Stored))
	first := send(r, plan, nil)
	require.Equal(t, 200, first.Code)
	require.NotEmpty(t, first.Header().Get(imagewire.Stored))
	plan.Accept(first.Header())
	p := sender.Prepare(scope, payload)
	require.NotEmpty(t, p.Wire())
	for _, field := range []string{"Session-Id", "Thread-Id", "X-Test-User", "X-Test-Token", "X-Test-Rotation", "Authorization", "X-Codex-Installation-Id"} {
		res := send(r, p, func(req *http.Request) { req.Header.Set(field, "42") })
		require.Equal(t, 428, res.Code, field)
		require.NotEmpty(t, res.Header().Get(imagewire.Missing))
		require.Equal(t, 200, send(r, p, nil).Code)
	}
	require.Equal(t, 400, send(r, p, func(req *http.Request) { req.Header.Add(imagewire.Offer, offer) }).Code)
	require.Equal(t, 400, send(r, p, func(req *http.Request) { req.Header.Add("Thread-Id", "B") }).Code)
	require.Equal(t, 400, send(r, p, func(req *http.Request) { req.Header.Del("Authorization") }).Code)
	require.Equal(t, 400, send(r, p, func(req *http.Request) { req.Header.Add("Content-Encoding", "gzip") }).Code)
	require.Equal(t, 8, dispatches)
	require.Less(t, wire, original)
	cache = nil
	require.Equal(t, 428, send(r, p, nil).Code)
	require.Equal(t, 8, dispatches)
}

func TestTrafficCountsCompressedUploadOnlyOnce(t *testing.T) {
	body := []byte(`{"input":"` + strings.Repeat("raw body ", 4000) + `"}`)
	var data bytes.Buffer
	w := gzip.NewWriter(&data)
	_, err := w.Write(body)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	size := int64(data.Len())
	var flow *common.Traffic
	r := imageMiddlewareRouter(func(c *gin.Context) {
		flow = common.RequestTraffic(c)
		for range 3 {
			b, err := common.GetBodyStorage(c)
			require.NoError(t, err)
			read, err := io.ReadAll(b)
			require.NoError(t, err)
			require.True(t, bytes.Equal(read, body))
		}
		c.String(200, "part1")
		c.Writer.Flush()
		c.String(200, "part2")
	}, true)
	req := httptest.NewRequest("POST", "/v1/responses", &data)
	req.Header.Set("Content-Encoding", "gzip")
	req.Header.Set("X-Test-User", "19")
	req.Header.Set("X-Test-Token", "7")
	req.Header.Set("Session_id", "explicit")
	resp := httptest.NewRecorder()
	r.ServeHTTP(resp, req)
	require.Equal(t, 200, resp.Code)
	require.NotNil(t, flow)
	require.Equal(t, size, flow.ClientIn.Load())
	require.Equal(t, int64(10), flow.ClientOut.Load())
	require.Len(t, flow.Session, 24)
	require.Equal(t, 19, flow.UserID)
}

func TestImageAdmissionHonorsUploadAndExpansionLimits(t *testing.T) {
	prev := clientImages
	store := imagewire.NewCache(4<<20, time.Minute)
	clientImages = func() *imagewire.Cache { return store }
	t.Cleanup(func() { clientImages = prev })
	dispatches := 0
	r := imageMiddlewareRouter(func(c *gin.Context) { dispatches++; c.String(200, "ok") }, true)
	raw := []byte(`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("x", 2<<20) + `"}]}]}`)
	scope := imagewire.NewScope("limit-test")
	sender := imagewire.NewSender(4, time.Minute)
	plan := sender.Prepare(scope, raw)
	send := func(body io.Reader, limit int) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/v1/responses", body)
		req = req.WithContext(common.WithRequestBodyLimitMiB(req.Context(), limit))
		req.Header.Set("Authorization", "Bearer test")
		req.Header.Set("Session-Id", "photos")
		req.Header.Set("X-Test-User", "7")
		req.Header.Set("X-Test-Token", "1")
		plan.Header(req.Header)
		resp := httptest.NewRecorder()
		r.ServeHTTP(resp, req)
		return resp
	}
	interrupted := send(iotest.ErrReader(errResponsesUploadTimeout), 4)
	require.Equal(t, 408, interrupted.Code)
	require.Contains(t, interrupted.Body.String(), "request_timeout")
	require.Equal(t, 413, send(bytes.NewReader(raw), 1).Code)
	initial := send(bytes.NewReader(raw), 4)
	require.Equal(t, 200, initial.Code)
	plan.Accept(initial.Header())
	plan = sender.Prepare(scope, raw)
	require.NotEmpty(t, plan.Wire())
	require.Equal(t, 413, send(bytes.NewReader(plan.Wire()), 1).Code)
	require.Equal(t, 200, send(bytes.NewReader(plan.Wire()), 4).Code)
	require.Equal(t, 2, dispatches)
}

func TestTrafficOriginAndEndpointOmitIdentifiers(t *testing.T) {
	r := gin.New()
	var route, origin string
	r.Use(RelayTraffic())
	r.DELETE("/v1/files/:id", func(c *gin.Context) {
		tr := common.RequestTraffic(c)
		route, origin = tr.Route, tr.AccessURL
		c.Status(204)
	})
	req := httptest.NewRequest("DELETE", "/v1/files/file-identifiable?query=private", nil)
	req.Host = "Gateway.Example:8080"
	req.Header.Set("X-Forwarded-Proto", "https")
	r.ServeHTTP(httptest.NewRecorder(), req)
	require.Equal(t, "https://gateway.example:8080", origin)
	require.Equal(t, "DELETE /v1/files/:id", route)
	for _, bad := range []string{"test@host", "a.example/path", "a.example?query=secret", "example#fragment", strings.Repeat("x", 280)} {
		req.Host = bad
		require.Empty(t, common.TrafficOrigin(req))
	}
}

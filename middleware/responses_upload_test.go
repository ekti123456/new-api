package middleware

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/i18n"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type uploadRecorder struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *uploadRecorder) SetReadDeadline(d time.Time) error {
	w.deadlines = append(w.deadlines, d)
	return nil
}

func TestUploadTimeoutAppliesOnlyToFirstResponsesRead(t *testing.T) {
	for _, tc := range []struct {
		name, timeout, method, path string
		enabled                     bool
	}{
		{"enabled", "120", "POST", "/v1/responses", true},
		{"unset", "", "POST", "/v1/responses", false},
		{"invalid", "-1", "POST", "/v1/responses", false},
		{"overflow", "9223372037", "POST", "/v1/responses", false},
		{"compact", "120", "POST", "/v1/responses/compact", false},
		{"chat", "120", "POST", "/v1/chat/completions", false},
		{"ws handshake", "120", "GET", "/v1/responses", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RESPONSES_UPLOAD_TIMEOUT", tc.timeout)
			t.Setenv("RESPONSES_UPLOAD_GRACE", "60")
			w := &uploadRecorder{ResponseRecorder: httptest.NewRecorder()}
			g := gin.New()
			g.Use(ResponsesUploadTimeout(), DecompressRequestMiddleware())
			g.Handle(tc.method, tc.path, func(c *gin.Context) {
				defer common.CleanupBodyStorage(c)
				assert.Empty(t, w.deadlines)
				for range 2 {
					body, err := common.GetBodyStorage(c)
					require.NoError(t, err)
					raw, err := io.ReadAll(body)
					require.NoError(t, err)
					assert.Equal(t, "payload", string(raw))
				}
				if tc.enabled {
					require.Len(t, w.deadlines, 2)
					assert.False(t, w.deadlines[0].IsZero())
					assert.True(t, w.deadlines[1].IsZero(), "the stream must not inherit the upload deadline")
				} else {
					assert.Empty(t, w.deadlines)
				}
				c.Status(http.StatusOK)
			})
			g.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader("payload")))
			assert.Equal(t, http.StatusOK, w.Code)
		})
	}
}

type stalledUpload struct{}

func (stalledUpload) Read([]byte) (int, error) {
	time.Sleep(2 * time.Second)
	return 0, os.ErrDeadlineExceeded
}

func TestUploadDeadlineResponseBeforeAdmission(t *testing.T) {
	require.NoError(t, i18n.Init())
	for _, tc := range []struct{ encoding, language, message string }{
		{"identity", "en", "upload timed out"},
		{"gzip", "zh-CN", "请求上传超时，尚未发送到模型"},
		{"identity", "zh-TW", "請求上傳逾時，尚未傳送至模型"},
	} {
		t.Run(tc.encoding+"/"+tc.language, func(t *testing.T) {
			t.Setenv("RESPONSES_UPLOAD_TIMEOUT", "2")
			t.Setenv("RESPONSES_UPLOAD_GRACE", "0")
			synctest.Test(t, func(t *testing.T) {
				g := gin.New()
				g.Use(RequestId(), I18n(), ResponsesUploadTimeout(), DecompressRequestMiddleware())
				g.POST("/v1/responses", func(c *gin.Context) {
					_, err := common.GetBodyStorage(c)
					require.ErrorIs(t, err, os.ErrDeadlineExceeded)
					require.True(t, abortInterruptedAdmission(c, "device_check"))
				}, func(c *gin.Context) { t.Error("partial upload reached the upstream handler") })
				w := &uploadRecorder{ResponseRecorder: httptest.NewRecorder()}
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", stalledUpload{})
				req.Header.Set("Content-Encoding", tc.encoding)
				req.Header.Set("Accept-Language", tc.language)
				g.ServeHTTP(w, req)
				require.Equal(t, http.StatusRequestTimeout, w.Code)
				var reply struct {
					Error struct {
						Code    string
						Message string
					}
				}
				require.NoError(t, common.Unmarshal(w.Body.Bytes(), &reply))
				id := w.Header().Get(common.RequestIdKey)
				require.NotEmpty(t, id)
				assert.Equal(t, "request_timeout", reply.Error.Code)
				assert.Contains(t, reply.Error.Message, tc.message)
				assert.Contains(t, reply.Error.Message, id)
				assert.Equal(t, "close", w.Header().Get("Connection"))
				require.Len(t, w.deadlines, 2)
				assert.True(t, w.deadlines[1].IsZero())
			})
		})
	}
}

func TestResponsesUploadDoesNotReclassifyOtherFailures(t *testing.T) {
	t.Setenv("RESPONSES_UPLOAD_TIMEOUT", "120")
	g := gin.New()
	g.Use(RequestId(), ResponsesUploadTimeout(), DecompressRequestMiddleware())
	g.POST("/v1/responses", func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		if _, err := common.GetRequestBody(c); err != nil {
			require.True(t, abortInterruptedAdmission(c, "device_check"))
			return
		}
		c.Status(http.StatusNoContent)
	})
	for _, tc := range []struct {
		err    error
		status int
	}{
		{context.Canceled, 499},
		{common.ErrRequestBodyTooLarge, http.StatusRequestEntityTooLarge},
		{io.ErrUnexpectedEOF, http.StatusBadRequest},
		{os.ErrDeadlineExceeded, http.StatusRequestTimeout},
	} {
		w := &uploadRecorder{ResponseRecorder: httptest.NewRecorder()}
		g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", iotest.ErrReader(tc.err)))
		assert.Equal(t, tc.status, w.Code)
		assert.NotContains(t, w.Body.String(), "upload timed out")
	}
	// A custom writer that cannot enforce read deadlines must still serve valid bodies.
	w := httptest.NewRecorder()
	g.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader("ok")))
	assert.Equal(t, http.StatusNoContent, w.Code)
}

func TestResponsesUploadGraceRequiresOngoingProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		w := &uploadRecorder{ResponseRecorder: httptest.NewRecorder()}
		b := &responsesUploadBody{
			ReadCloser:  io.NopCloser(bytes.NewReader(make([]byte, 128*1024))),
			timeout:     120 * time.Second,
			grace:       60 * time.Second,
			setDeadline: w.SetReadDeadline,
		}
		block := make([]byte, 1024)
		_, err := b.Read(block)
		require.NoError(t, err)
		require.Equal(t, []time.Time{start.Add(120 * time.Second)}, w.deadlines)
		time.Sleep(117 * time.Second)
		_, err = b.Read(block[:1])
		require.NoError(t, err)
		assert.Len(t, w.deadlines, 1, "a trickle cannot buy extra time")
		_, err = b.Read(block)
		require.NoError(t, err)
		assert.Equal(t, start.Add(122*time.Second), w.deadlines[len(w.deadlines)-1])
		for range 15 {
			time.Sleep(4 * time.Second)
			_, err = b.Read(block)
			require.NoError(t, err)
		}
		assert.Equal(t, start.Add(180*time.Second), w.deadlines[len(w.deadlines)-1])
		require.NoError(t, b.Close())
		assert.True(t, w.deadlines[len(w.deadlines)-1].IsZero())
	})
}

// A client cancellation can close the body while a server read is blocked.
// It must not become an upload timeout, or leave a deadline on a reused socket.
func TestResponsesUploadCloseDuringRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer w.Close()
		recorder := &uploadRecorder{ResponseRecorder: httptest.NewRecorder()}
		body := &responsesUploadBody{
			ReadCloser:  r,
			timeout:     120 * time.Second,
			grace:       60 * time.Second,
			setDeadline: recorder.SetReadDeadline,
		}
		done := make(chan error, 1)
		go func() {
			_, err := body.Read(make([]byte, 1024))
			done <- err
		}()
		synctest.Wait()
		require.Len(t, recorder.deadlines, 1)
		require.NoError(t, body.Close())
		require.ErrorIs(t, <-done, io.ErrClosedPipe)
		require.Len(t, recorder.deadlines, 2)
		assert.True(t, recorder.deadlines[1].IsZero())
	})
}

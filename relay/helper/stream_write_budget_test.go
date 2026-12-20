package helper

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Scale only the socket write timer. net/http sends an HTTP/2 reset when
// this timer expires, even if the application is idle between writes.
type shortHTTP2WriteBudget struct{ http.ResponseWriter }

func (w shortHTTP2WriteBudget) Flush() { w.ResponseWriter.(http.Flusher).Flush() }
func (w shortHTTP2WriteBudget) WriteString(s string) (int, error) {
	return io.WriteString(w.ResponseWriter, s)
}
func (w shortHTTP2WriteBudget) SetWriteDeadline(d time.Time) error {
	if !d.IsZero() {
		d = time.Now().Add(120 * time.Millisecond)
	}
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(d)
}

func TestHTTP2QuietIntervalIsNotABlockedWrite(t *testing.T) {
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, _ := gin.CreateTestContext(shortHTTP2WriteBudget{w})
		c.Request = r
		reader, writer := io.Pipe()
		defer reader.Close()
		go func() {
			defer writer.Close()
			_, _ = io.WriteString(writer, "data: before\n\n")
			select {
			case <-r.Context().Done():
				return
			case <-time.After(350 * time.Millisecond):
				_, _ = io.WriteString(writer, "data: after\n\ndata: [DONE]\n\n")
			}
		}()
		info := &relaycommon.RelayInfo{DisablePing: true}
		StreamScannerHandler(c, &http.Response{Body: reader}, info, func(data string, sr *StreamResult) {
			if err := StringData(c, data); err != nil {
				sr.Stop(err)
			}
		})
	}))
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()
	client := s.Client()
	client.Timeout = 4 * time.Second
	res, err := client.Get(s.URL)
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, 2, res.ProtoMajor)
	body, err := io.ReadAll(res.Body)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(body), "data: before"))
	require.Equal(t, 1, strings.Count(string(body), "data: after"))
}

type streamWriteDeadlineSpy struct {
	*httptest.ResponseRecorder
	deadline time.Time
}

func (w *streamWriteDeadlineSpy) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}
func TestStreamWriteDeadlineBoundsWriteAndClearsOnReturn(t *testing.T) {
	w := &streamWriteDeadlineSpy{ResponseRecorder: httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("GET", "/", nil)
	info := &relaycommon.RelayInfo{DisablePing: true}
	notified := make(chan time.Time, 1)
	StreamScannerHandler(c, &http.Response{Body: io.NopCloser(strings.NewReader("data: event\n\n"))}, info, func(_ string, sr *StreamResult) {
		notified <- w.deadline
		sr.Stop(io.ErrShortWrite)
	})
	when := <-notified
	require.WithinDuration(t, time.Now().Add(streamWriteTimeout), when, 3*time.Second)
	require.True(t, w.deadline.IsZero(), "write limit remained active after handler returned")
}

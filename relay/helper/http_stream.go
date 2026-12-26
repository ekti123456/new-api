package helper

import (
	"net/http"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
)

// Install beneath reply plugins so buffered or suppressed frames do not count.
// Keep the wrapper through the adapter's final writes, including Chat [DONE]
// which can be emitted after the scanner has stopped.
func TrackHTTPStream(c *gin.Context, info *relaycommon.RelayInfo) func() {
	stop := info.ObserveHTTPStream(c.Request.Context())
	w := &httpStreamWriter{ResponseWriter: c.Writer, info: info}
	c.Writer = w
	return func() {
		stop()
		if c.Writer == w {
			c.Writer = w.ResponseWriter
		}
	}
}

type httpStreamWriter struct {
	gin.ResponseWriter
	info *relaycommon.RelayInfo
}

func (w *httpStreamWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *httpStreamWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if string(p) != pingComment && string(p) != codexKeepalive+"\n\n" {
		w.info.RecordHTTPStreamWrite(n)
	}
	return n, err
}

func (w *httpStreamWriter) WriteString(s string) (int, error) {
	n, err := w.ResponseWriter.WriteString(s)
	if s != pingComment && s != codexKeepalive+"\n\n" {
		w.info.RecordHTTPStreamWrite(n)
	}
	return n, err
}

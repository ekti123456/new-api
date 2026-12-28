package middleware

import (
	"net/http"
	"strings"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/imagewire"
	"github.com/gin-gonic/gin"
)

// Install before decompression. Only authenticated API calls get a user ID.
// WS calls are metered per create frame by the Responses worker.
func RelayTraffic() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.FullPath()
		if (!strings.HasPrefix(path, "/v1/") && path != "/files" && path != "/files/:id") || (c.Request.Method == http.MethodGet && (path == "/v1/responses" || path == "/v1/realtime")) {
			c.Next()
			return
		}
		t := common.BeginTraffic(c)
		c.Next()
		if n := c.Writer.Size(); n > 0 {
			t.ClientOut.Store(int64(n))
		}
		model.RecordRelayTraffic(t, c.Writer.Status() >= 400)
	}
}

// Only inspect an already buffered Responses payload. Never re-read the
// network or a spilled file just to classify inline images.
func observeBufferedImages(c *gin.Context) {
	t := common.RequestTraffic(c)
	if t == nil || t.UserID <= 0 || (t.Images.Load() != 0 && t.CompressionSaved.Load() == 0) || c.FullPath() != "/v1/responses" || t.ClientMiss {
		return
	}
	v, _ := c.Get(common.KeyBodyStorage)
	if stored, ok := v.(common.BodyStorage); ok && !stored.IsDisk() && stored.Size() >= 4096 {
		if raw, err := stored.Bytes(); err == nil {
			t.Images.Store(imagewire.Scan(raw).Bytes)
		}
	}
}

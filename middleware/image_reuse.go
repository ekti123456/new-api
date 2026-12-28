package middleware

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/imagewire"
	"github.com/gin-gonic/gin"
)

var clientImages = sync.OnceValue(imagewire.ConfiguredCache)

func imageSession(h http.Header) string {
	for _, name := range []string{"Session-Id", "Session_id", "Thread-Id"} {
		if v := strings.TrimSpace(h.Get(name)); v != "" && len(v) <= 256 {
			return v
		}
	}
	return ""
}

// Decode only after authentication and before device checks, plugins, model
// routing or accounting. A miss is not a model attempt. Publish the receipt
// only after the remaining authorization checks have passed.
func prepareClientImages(c *gin.Context, user, token int, tokenKey string) (func(), bool) {
	req := c.Request
	offer := req.Header.Get(imagewire.Offer)
	single := len(req.Header.Values(imagewire.Offer)) == 1
	imagewire.ClearHeaders(req.Header)
	encoded := strings.EqualFold(req.Header.Get("Content-Encoding"), imagewire.Encoding)
	session := imageSession(req.Header)
	t := common.RequestTraffic(c)
	t.SetSession(user, token, session)
	if t != nil && t.Session == "" {
		for _, name := range []string{"Conversation-Id", "X-Session-Id", "OpenAI-Session-Id"} {
			if value := req.Header.Get(name); value != "" {
				t.SetSession(user, token, value)
				break
			}
		}
	}
	if t != nil && t.WebSocket {
		return nil, true
	}
	if !encoded && offer == "" {
		return nil, true
	}
	fail := func(status int, reason string) (func(), bool) {
		c.AbortWithStatusJSON(status, gin.H{"error": gin.H{"code": reason, "message": "Image reference request was not accepted", "type": "invalid_request_error"}})
		return nil, false
	}
	scope := imagewire.ClientScope(req.Header, strconv.Itoa(user), strconv.Itoa(token), tokenKey)
	if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" || !single || !imagewire.ValidOffer(offer) || session == "" ||
		user <= 0 || token <= 0 || scope == (imagewire.Scope{}) ||
		(encoded && len(req.Header.Values("Content-Encoding")) != 1) {
		if encoded {
			return fail(400, "image_reference_invalid")
		}
		return nil, true
	}
	cache := clientImages()
	if cache == nil && !encoded {
		return nil, true
	}

	storage, err := common.GetBodyStorage(c)
	if err != nil {
		if abortInterruptedAdmission(c, "image-reference") {
			return nil, false
		}
		return fail(400, "image_reference_invalid")
	}
	raw, err := storage.Bytes()
	if err != nil {
		return fail(400, "image_reference_invalid")
	}
	var images imagewire.Images
	if encoded {
		body, spans, err := cache.Restore(scope, raw, common.RequestBodyLimitMiB(req.Context())<<20)
		switch {
		case errors.Is(err, imagewire.ErrMiss):
			if t != nil {
				t.Misses.Add(1)
				t.ClientMiss = true
			}
			c.Header(imagewire.Missing, offer)
			return fail(http.StatusPreconditionRequired, "image_reference_missing")
		case errors.Is(err, imagewire.ErrLarge):
			return fail(413, "request_too_large")
		case err != nil:
			return fail(400, "image_reference_invalid")
		}
		if t != nil {
			t.UploadSaved.Add(int64(len(body) - len(raw)))
			t.Reused.Add(int64(spans.Reused))
		}
		common.CleanupBodyStorage(c)
		c.Set(common.KeyRequestBody, nil)
		next, err := common.CreateBodyStorage(body)
		if err != nil {
			return fail(500, "image_restore_failed")
		}
		c.Set(common.KeyBodyStorage, next)
		raw, images = body, spans
		req.Header.Del("Content-Encoding")
		req.Header.Del("Content-Length")
		req.ContentLength = int64(len(body))
		req.GetBody = nil
	} else {
		images = imagewire.Scan(raw)
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	if t != nil {
		t.Images.Store(images.Bytes)
	}
	return func() {
		if ack := cache.Store(scope, offer, raw, images); ack != "" {
			c.Header(imagewire.Stored, ack)
		}
	}, true
}

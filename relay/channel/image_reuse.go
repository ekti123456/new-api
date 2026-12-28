package channel

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"strconv"
	"sync"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/imagewire"
	"github.com/gin-gonic/gin"
)

var relayImageSender = sync.OnceValue(func() *imagewire.Sender {
	if os.Getenv("ACCODE_IMAGE_REUSE") == "0" {
		return nil
	}
	return imagewire.NewSender(100000, imagewire.Lifetime)
})

// Only the configured, signed destination can negotiate references. Do
// not infer ownership from a model, a cache hint or a free-form client ID.
func signedRelayImages(c *gin.Context, req *http.Request, body io.Reader, user int, meta newAPIPolicyMeta, digest string, native newAPIPolicyRootSessionResolution) *imagewire.Plan {
	if req.Method != http.MethodPost || req.URL.Path != "/v1/responses" || req.Header.Get("Content-Encoding") != "" ||
		user <= 0 || meta.InstanceID == "" || meta.TokenID <= 0 || meta.ChannelID <= 0 || meta.RootSessionID == "" ||
		native.turnLineageConflict || native.rootID != meta.RootSessionID || native.threadID != meta.RootSessionID ||
		meta.RootSessionFingerprint == "" || meta.RootSessionState != newAPIPolicyRootSessionResolved ||
		meta.RootSessionRelation != newAPIPolicyRootSessionRelationRoot || meta.ThreadSource != "user" || meta.RequestKind != "turn" ||
		meta.SubagentKind != "" || meta.PassiveFeature != "" || meta.UserSideChat || meta.IndependentRootVersion != 0 {
		return nil
	}
	flow := common.RequestTraffic(c)
	flow.SetSession(user, meta.TokenID, meta.RootSessionID)
	sender := relayImageSender()
	if sender == nil || !imagewire.SafeOrigin(req) || req.ContentLength < 4096 || req.ContentLength > 128<<20 {
		return nil
	}
	if reader, ok := body.(interface{ SourceReader() io.Reader }); ok {
		body = reader.SourceReader()
	}
	var data []byte
	var err error
	switch source := body.(type) {
	case common.BodyStorage:
		data, err = source.Bytes()
	default:
		if req.GetBody == nil {
			return nil
		}
		var rc io.ReadCloser
		rc, err = req.GetBody()
		if err != nil {
			return nil
		}
		data, err = io.ReadAll(io.LimitReader(rc, req.ContentLength+1))
		_ = rc.Close()
	}
	if err != nil || int64(len(data)) != req.ContentLength {
		return nil
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != digest {
		return nil
	}
	scope := imagewire.NewScope("relay", req.URL.Scheme, req.URL.Host, req.Host, req.Header.Get("Authorization"), meta.PlatformID,
		meta.InstanceID, strconv.Itoa(user), strconv.Itoa(meta.TokenID), strconv.Itoa(meta.ChannelID), meta.InstallationID,
		meta.RootSessionID, meta.SessionFingerprint)
	return sender.Prepare(scope, data)
}

func relayExchange(c *gin.Context, req *http.Request, send func(*http.Request) (*http.Response, error)) (*http.Response, error) {
	policy, _ := req.Context().Value(newAPIPolicyRequestContextKey{}).(newAPIPolicyRequestContext)
	plan := policy.images
	flow := common.RequestTraffic(c)
	imagewire.ClearHeaders(req.Header)
	var delta int64
	if plan != nil && len(plan.Wire()) > 0 {
		delta = req.ContentLength - int64(len(plan.Wire()))
	}
	resp, miss, err := plan.Exchange(req, func(r *http.Request) (*http.Response, error) {
		if flow != nil {
			r = r.Clone(r.Context())
			r.Body = common.MeasuredBody(r.Body, &flow.UpstreamOut)
		}
		response, failure := send(r)
		if response != nil && flow != nil {
			response.Body = common.MeasuredBody(response.Body, &flow.UpstreamIn)
		}
		return response, failure
	})
	if resp != nil {
		imagewire.ClearHeaders(resp.Header)
	}
	if flow != nil {
		saved := flow.PendingCompression.Swap(0)
		if err == nil && resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			flow.CompressionSaved.Add(saved)
		}
	}
	if flow != nil && plan != nil {
		images := plan.Images()
		if flow.Images.Load() == 0 {
			flow.Images.Store(images.Bytes)
		}
		if miss {
			flow.Misses.Add(1)
		} else if delta > 0 && err == nil && resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			flow.ForwardSaved.Add(delta)
			flow.Reused.Add(int64(images.Reused))
		}
	}
	return resp, err
}

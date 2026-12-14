package channel

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	common2 "github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSignedUARouteFollowsDistributor(t *testing.T) {
	key := "fixture-key"
	digest := sha256.Sum256([]byte(key))
	binding := newAPIPolicyBinding{PlatformID: "test", Target: "http://127.0.0.1:18095", CodexKeyFingerprint: hex.EncodeToString(digest[:]), Secret: "0123456789abcdef0123456789abcdef", Enabled: true}
	configurePolicyTest(t, []newAPIPolicyBinding{binding})
	for _, routed := range []bool{false, true} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "http://example.test/v1/responses", nil)
		c.Request.RemoteAddr = "192.0.2.1:1234"
		c.Request.Header.Set("X-NewAPI-UA-Routed", "true")
		if routed {
			common2.SetContextKey(c, constant.ContextKeyChannelAffinityUserAgentRouted, true)
		}
		body := []byte(`{"model":"test","ua_routed":true,"input":"hello"}`)
		info := &relaycommon.RelayInfo{UserId: 1, RequestId: "split-route", OriginModelName: "test", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 7, ApiKey: key}}
		req, err := http.NewRequest("POST", binding.Target+"/v1/responses", bytes.NewReader(body))
		require.NoError(t, err)
		require.NoError(t, applyNewAPIPolicyHeaders(c, req, info, bytes.NewReader(body)))
		encoded := req.Header.Get("X-NewAPI-Policy-Meta")
		raw, err := base64.RawURLEncoding.DecodeString(encoded)
		require.NoError(t, err)
		var meta newAPIPolicyMeta
		require.NoError(t, common2.Unmarshal(raw, &meta))
		require.Equal(t, routed, meta.UARouted)
		canonical := newAPIPolicyMetaVersion + "\n" + info.RequestId + "\n" + req.Header.Get("X-NewAPI-Body-SHA256") + "\n" + encoded
		require.Equal(t, newAPIHMAC(binding.Secret, canonical), req.Header.Get("X-NewAPI-Policy-Meta-Signature"))
	}
}

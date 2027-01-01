package channel

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAlphaSearchSignsCapturedInstallationForCurrentRequest(t *testing.T) {
	const key = "search-fixture"
	const target = "http://127.0.0.1:18095"
	const root = "541f75f0-cc52-4976-a2b4-c63098149211"
	const device = "93fbeba1-f721-4ad7-aeca-d09ade763ffe"
	const outbound = `{"model":"test-model","commands":{"search_query":[{"q":"test"}]}}`
	keyDigest := sha256.Sum256([]byte(key))
	binding := newAPIPolicyBinding{
		PlatformID: "search-fixture", Target: target, Enabled: true,
		CodexKeyFingerprint: hex.EncodeToString(keyDigest[:]), Secret: "synthetic-search-signing-fixture",
		Profile: "balanced", Mode: "enforce",
	}
	cfg := newAPIPolicyConfig{Enabled: true, Bindings: []newAPIPolicyBinding{binding}}
	for _, tc := range []struct{ name, original, want string }{
		{"body installation", strings.TrimSuffix(outbound, "}") + `,"client_metadata":{"installation_id":"` + device + `"}}`, device},
		{"same session without evidence", outbound, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/alpha/search", strings.NewReader(tc.original))
			c.Request.Header.Set("Session-Id", root)
			c.Set(common.CodexPolicyDeviceContextKey, common.CodexPolicyInstallationID(c.Request.Header, []byte(tc.original)))
			// The relay may rewrite the body before signing. The metadata still
			// belongs to this request, and the digest must cover the outgoing bytes.
			info := &relaycommon.RelayInfo{
				UserId: 42, TokenId: 33, RequestId: "req-search-fixture",
				OriginModelName: "test-model", RelayFormat: types.RelayFormatOpenAIAlphaSearch,
				Request:     &dto.AlphaSearchRequest{Model: "test-model", RawBody: []byte(tc.original)},
				ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 22, ApiKey: key, UpstreamModelName: "test-model"},
			}
			req, err := http.NewRequest(http.MethodPost, target+"/v1/alpha/search", strings.NewReader(outbound))
			require.NoError(t, err)
			require.NoError(t, applyNewAPIPolicyHeadersWithConfig(c, req, info, strings.NewReader(outbound), cfg))
			encoded := req.Header.Get("X-NewAPI-Policy-Meta")
			raw, err := base64.RawURLEncoding.DecodeString(encoded)
			require.NoError(t, err)
			var meta newAPIPolicyMeta
			require.NoError(t, common.Unmarshal(raw, &meta))
			assert.Equal(t, tc.want, meta.InstallationID)
			digest := sha256.Sum256([]byte(outbound))
			canonical := strings.Join([]string{"policy-meta-v1", info.RequestId, hex.EncodeToString(digest[:]), encoded}, "\n")
			assert.Equal(t, newAPIHMAC(binding.Secret, canonical), req.Header.Get("X-NewAPI-Policy-Meta-Signature"))
		})
	}
}

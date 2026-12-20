package channel

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSearchObservationIsBoundAndStripped(t *testing.T) {
	key := "bound-test"
	d := sha256.Sum256([]byte(key))
	configurePolicyTest(t, []newAPIPolicyBinding{{Enabled: true, Target: "http://codex.local", CodexKeyFingerprint: hex.EncodeToString(d[:]), Secret: "0123456789abcdef0123456789abcdef", PlatformID: "newapi"}})
	const valid = "v1.20.12.3.4131796ca42eb795a8123bdee83b03468de4bdd2c95df00ee6c17f0ecefcad54"
	for _, tc := range []string{"trusted", "duplicate", "other channel", "other key", "other user", "other path", "other request", "other body", "unsigned", "tamper", "other mode", "error", "missing"} {
		t.Run(tc, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/alpha/search", nil)
			info := &relaycommon.RelayInfo{RelayMode: relayconstant.RelayModeAlphaSearch, UserId: 9, RequestId: "observation-1", ChannelMeta: &relaycommon.ChannelMeta{ApiKey: key, ChannelId: 7, ChannelBaseUrl: "http://codex.local"}, SearchObservation: &relaycommon.InternalSearchUsage{Cached: 55}}
			body := []byte(`{"model":"search"}`)
			if tc == "other body" {
				body = []byte(`{"model":"different"}`)
			}
			request, err := http.NewRequest("POST", "http://codex.local/v1/alpha/search", bytes.NewReader(body))
			require.NoError(t, err)
			if tc != "unsigned" {
				require.NoError(t, applyNewAPIPolicyHeaders(c, request, info, bytes.NewReader(body)))
			}
			resp := &http.Response{StatusCode: 200, Header: http.Header{}, Request: request}
			resp.Header.Set(searchObservationHeader, valid)
			switch tc {
			case "duplicate":
				resp.Header[strings.ToLower(searchObservationHeader)] = []string{valid}
			case "other channel":
				info.ChannelId++
			case "other key":
				info.ApiKey += "x"
			case "other user":
				info.UserId++
			case "other path":
				resp.Request.URL.Path = "/v1/responses"
			case "other request":
				info.RequestId += "x"
			case "tamper":
				resp.Header.Set(searchObservationHeader, strings.Replace(valid, ".12.", ".10.", 1))
			case "other mode":
				info.RelayMode = relayconstant.RelayModeResponses
			case "error":
				resp.StatusCode = 502
			case "missing":
				resp.Header.Del(searchObservationHeader)
			}
			captureSearchObservation(resp, info)
			require.Empty(t, resp.Header)
			if tc == "trusted" {
				require.Equal(t, &relaycommon.InternalSearchUsage{Input: 20, Cached: 12, Output: 3}, info.SearchObservation)
			} else {
				require.Nil(t, info.SearchObservation)
			}
		})
	}
}

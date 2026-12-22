package channel

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCodexAliasSignAndForward(t *testing.T) {
	const id = "01a031a2-043b-7f42-afa6-ce5491d9be64"
	const other = "01a031a2-ca1e-7063-8ba7-f140c182c629"
	const body = `{ "input":[{"role":"user","content":"ok"}], "model":"gpt-6-astra", "stream":true }`
	for _, header := range []string{"Session_id", "Conversation-Id", "Conversation_id", "X-NewAPI-Conversation-ID"} {
		t.Run(header, func(t *testing.T) {
			h := make(http.Header)
			h.Set(header, id)
			meta, out := signedAliasDispatch(t, body, h)
			require.Equal(t, id, meta.RootSessionID)
			require.Equal(t, id, out.Get("Session-Id"))
			require.Empty(t, out.Get(header))
			require.Empty(t, out.Get("Thread-Id"))
			require.Empty(t, h.Get("Session-Id"))
		})
	}
	for _, tc := range []struct {
		name    string
		headers [][2]string
		want    string
	}{
		{"matching thread", [][2]string{{"Session_id", id}, {"Thread-Id", id}}, id},
		{"conflicting thread", [][2]string{{"Session_id", id}, {"Thread-Id", other}}, ""},
		{"conflicting alias", [][2]string{{"Conversation-Id", id}, {"Conversation_id", other}}, ""},
		{"duplicates", [][2]string{{"Session_id", id}, {"Session_id", other}}, ""},
		{"existing canonical", [][2]string{{"Session-Id", id}, {"Conversation-Id", other}}, id},
		{"thread only", [][2]string{{"Thread-Id", id}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := make(http.Header)
			for _, pair := range tc.headers {
				h.Add(pair[0], pair[1])
			}
			_, out := signedAliasDispatch(t, body, h)
			require.Equal(t, tc.want, out.Get("Session-Id"))
			require.Equal(t, h.Get("Thread-Id"), out.Get("Thread-Id"))
		})
	}
}

func signedAliasDispatch(t *testing.T, body string, headers http.Header) (newAPIPolicyMeta, http.Header) {
	t.Helper()
	const key, target = "loopback-test", "http://127.0.0.1:18097"
	configurePolicyTest(t, []newAPIPolicyBinding{{PlatformID: "scope", Enabled: true, Target: target, CodexKeyFingerprint: fmt.Sprintf("%x", sha256.Sum256([]byte(key))), Secret: strings.Repeat("f", 32)}})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	c.Request.Header = headers.Clone()
	original := c.Request.Header.Clone()
	var input dto.OpenAIResponsesRequest
	require.NoError(t, common.UnmarshalJsonStr(body, &input))
	info := &relaycommon.RelayInfo{UserId: 42, TokenId: 7, RequestId: common.NewRequestId(), Request: &input, RelayFormat: types.RelayFormatOpenAIResponses, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 1, ApiKey: key}}
	req, err := http.NewRequest(http.MethodPost, target+"/v1/responses", strings.NewReader(body))
	require.NoError(t, err)
	applyStableConversationHeaders(c, req)
	require.NoError(t, applyNewAPIPolicyHeaders(c, req, info, strings.NewReader(body)))
	raw, err := base64.RawURLEncoding.DecodeString(req.Header.Get("X-NewAPI-Policy-Meta"))
	require.NoError(t, err)
	var meta newAPIPolicyMeta
	require.NoError(t, common.Unmarshal(raw, &meta))
	require.Equal(t, original, c.Request.Header)
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(body))), req.Header.Get("X-NewAPI-Body-SHA256"))
	return meta, req.Header
}

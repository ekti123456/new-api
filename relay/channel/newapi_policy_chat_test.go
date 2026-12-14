package channel

import (
	"bytes"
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
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestChatPolicyKeepsVerifiedGraphAcrossDTOConversion(t *testing.T) {
	const (
		root      = "01a17841-0000-7000-8000-000000000101"
		leaf      = "01a17841-0000-7000-8000-000000000102"
		key       = "test-chat-destination"
		target    = "http://127.0.0.1:18095"
		path      = "/v1/chat/completions"
		model     = "gpt-6.3-astra"
		converted = `{"model":"gpt-6.3-astra","messages":[{"role":"user","content":"test"}]}`
	)
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(key)))
	configurePolicyTest(t, []newAPIPolicyBinding{{PlatformID: "test-platform", Target: target, CodexKeyFingerprint: fingerprint,
		Secret: "0123456789abcdef0123456789abcdef", Enabled: true}})
	metadata := common.GetJsonString(map[string]string{
		"session_id": root, "thread_id": leaf, "x-openai-subagent": "guardian", "x-codex-window-id": leaf + ":0",
		"x-codex-turn-metadata": common.GetJsonString(map[string]string{"thread_source": "guardian_classifier", "session_id": root, "thread_id": leaf}),
		"installation_id":       "device-42",
	})
	for _, tc := range []struct{ name, raw, reason string }{
		{"converted", metadata, ""},
		{"confirmed", "", "chat_confirmed_root"},
		{"no proof", "", "missing_parent_evidence"},
		{"different client", metadata, "thread_client_window_mismatch"},
		{"malformed", `["invalid"]`, "malformed_metadata"},
		{"oversize", `{"test":"` + strings.Repeat("x", maxNewAPIPolicyEmbeddedMetadataBytes) + `"}`, "malformed_metadata"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := converted
			if tc.raw != "" {
				input = strings.TrimSuffix(input, "}") + `,"client_metadata":` + tc.raw + "}"
			}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, path, strings.NewReader(input))
			defer common.CleanupBodyStorage(c)
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request.Header.Set("User-Agent", "Codex Desktop/0.177.4 (Windows)")
			c.Request.Header.Set("Session-Id", root)
			c.Request.Header.Set("Thread-Id", leaf)
			c.Request.Header.Set("X-Client-Request-Id", leaf)
			c.Request.Header.Set("X-Codex-Window-Id", leaf+":0")
			if tc.name == "different client" {
				c.Request.Header.Set("X-Client-Request-Id", root)
			}
			dist := ResolveCodexRootSessionForDistribution(c)
			confirmed := tc.name == "confirmed"
			if confirmed {
				require.True(t, dist.ChatThreadCandidate && dist.IdentityConflict)
				ConfirmCodexChatThread(c, &dist, service.CodexChatMainTurn{UserID: 42, TokenID: 7, RootID: root, Model: model, UserAgent: c.Request.UserAgent()},
					service.CodexRootChannelBinding{ChannelID: 22, KeyFingerprint: fingerprint})
			}
			info := &relaycommon.RelayInfo{UserId: 42, TokenId: 7, UserGroup: "pro", RequestId: "chat-test",
				OriginModelName: model, RelayFormat: types.RelayFormatOpenAI, FinalRequestRelayFormat: types.RelayFormatOpenAI,
				ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 22, ApiKey: key, UpstreamModelName: model}, Request: &dto.GeneralOpenAIRequest{}}
			sign := func(endpoint string) (*http.Request, error) {
				req, err := http.NewRequest(http.MethodPost, target+endpoint, strings.NewReader(converted))
				require.NoError(t, err)
				applyStableConversationHeaders(c, req)
				return req, applyNewAPIPolicyHeaders(c, req, info, bytes.NewReader([]byte(converted)))
			}
			readMeta := func(r *http.Request) newAPIPolicyMeta {
				raw, err := base64.RawURLEncoding.DecodeString(r.Header.Get("X-NewAPI-Policy-Meta"))
				require.NoError(t, err)
				var meta newAPIPolicyMeta
				require.NoError(t, common.Unmarshal(raw, &meta))
				return meta
			}
			req, err := sign(path)
			require.NoError(t, err)
			meta := readMeta(req)
			classification, ok := common.GetCodexRequestClassification(c)
			require.True(t, ok)
			require.Equal(t, tc.reason, classification.RootReason)
			require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(converted))), req.Header.Get("X-NewAPI-Body-SHA256"))
			require.Empty(t, req.Header.Get("X-Codex-Parent-Thread-Id"))
			require.Empty(t, req.Header.Get("X-OpenAI-Subagent"))
			if tc.name != "converted" && !confirmed {
				require.True(t, dist.IdentityConflict)
				require.Equal(t, "conflict", meta.RootSessionState)
				require.Empty(t, meta.ChatThreadID)
				require.Empty(t, meta.RootSessionFingerprint)
				return
			}
			require.True(t, dist.Resolved && dist.Related)
			require.Equal(t, "resolved", meta.RootSessionState)
			require.Equal(t, "related", meta.RootSessionRelation)
			require.Equal(t, root, meta.RootSessionID)
			require.Equal(t, leaf, meta.ChatThreadID)
			require.Empty(t, meta.PassiveFeature)
			require.Empty(t, meta.SessionAccounting)
			window, err := sign("/v1/session-windows")
			require.NoError(t, err)
			require.Empty(t, readMeta(window).ChatThreadID)
			require.Equal(t, meta.RootSessionFingerprint, readMeta(window).RootSessionFingerprint)
			if confirmed {
				require.Empty(t, meta.ThreadSource)
				require.Empty(t, meta.SubagentKind)
				require.Equal(t, "chat_confirmed_root", meta.RootAssociation)
				require.Equal(t, "related_unclassified", classification.Type)
				info.TokenId++
				changed, err := sign(path)
				require.Error(t, err)
				require.Empty(t, changed.Header.Get("X-NewAPI-Policy-Meta"))
				info.TokenId--
				c.Request.Header.Set("Thread-Id", root)
				_, err = sign(path)
				require.Error(t, err)
			} else {
				require.Equal(t, "chat_client_metadata", meta.RootAssociation)
				require.Equal(t, "device-42", meta.InstallationID)
				require.Equal(t, "guardian_classifier", meta.ThreadSource)
				require.Equal(t, "guardian", meta.SubagentKind)
				require.Equal(t, "related_internal", classification.Type)
				require.Equal(t, classification.IngressType, classification.Type)
				info.Request = &dto.OpenAIResponsesRequest{ClientMetadata: []byte(`{"thread_id":"` + root + `"}`)}
				changed, err := sign(path)
				require.NoError(t, err)
				require.Equal(t, "conflict", readMeta(changed).RootSessionState)
			}
		})
	}
}

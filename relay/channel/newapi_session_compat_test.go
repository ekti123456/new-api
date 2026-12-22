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

// Exercise the original DTO at distribution, then the converted DTO and
// immutable body used for actual policy signing.
func signedSessionCompatRequest(t *testing.T, path, original, wire string, h http.Header) (CodexRootSessionResolution, newAPIPolicyMeta, http.Header) {
	t.Helper()
	const target = "http://127.0.0.1:18097"
	const key = "synthetic-session-routing"
	configurePolicyTest(t, []newAPIPolicyBinding{{PlatformID: "test-platform", Target: target, CodexKeyFingerprint: fmt.Sprintf("%x", sha256.Sum256([]byte(key))), Secret: "0123456789abcdef0123456789abcdef", Enabled: true}})
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest("POST", path, strings.NewReader(original))
	defer common.CleanupBodyStorage(c)
	c.Request.Header = h.Clone()
	c.Request.Header.Set("Content-Type", "application/json")
	dist := ResolveCodexRootSessionForDistribution(c)
	info := &relaycommon.RelayInfo{UserId: 42, TokenId: 7, UserGroup: "default", OriginModelName: "gpt-6-astra", RequestId: common.NewRequestId(), RelayFormat: types.RelayFormatOpenAI, FinalRequestRelayFormat: types.RelayFormatOpenAI, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 22, ApiKey: key, UpstreamModelName: "gpt-6-astra"}}
	if path == "/v1/responses" {
		var input dto.OpenAIResponsesRequest
		require.NoError(t, common.UnmarshalJsonStr(original, &input))
		info.Request = &input
		info.RelayFormat = types.RelayFormatOpenAIResponses
		info.FinalRequestRelayFormat = info.RelayFormat
	} else {
		var input dto.GeneralOpenAIRequest
		require.NoError(t, common.UnmarshalJsonStr(wire, &input))
		info.Request = &input
	}
	req, err := http.NewRequest("POST", target+path, strings.NewReader(wire))
	require.NoError(t, err)
	applyStableConversationHeaders(c, req)
	require.NoError(t, applyNewAPIPolicyHeaders(c, req, info, strings.NewReader(wire)))
	metaBytes, err := base64.RawURLEncoding.DecodeString(req.Header.Get("X-NewAPI-Policy-Meta"))
	require.NoError(t, err)
	var meta newAPIPolicyMeta
	require.NoError(t, common.Unmarshal(metaBytes, &meta))
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(wire))), req.Header.Get("X-NewAPI-Body-SHA256"))
	require.Equal(t, h.Get("X-Client-Request-Id"), c.Request.Header.Get("X-Client-Request-Id"))
	return dist, meta, req.Header
}

func TestHarnessResponsesKeepsOpaqueSessionWithoutInventingAThread(t *testing.T) {
	const session = "session-cefcd7ba-82aa-4203-9f03-b23c0db1c302"
	const normal = `{"model":"gpt-6-astra","input":"test","prompt_cache_key":"` + session + `"}`
	for _, tc := range []struct {
		name, header, value string
		accepts             bool
	}{
		{"canonical", "", "", true}, {"underscore", "", "", true}, {"different", "X-Client-Request-Id", "another", false},
		{"duplicate", "Session_id", session, false}, {"thread", "Thread-Id", session, false}, {"parent", "X-Codex-Parent-Thread-Id", session, false},
		{"window", "X-Codex-Window-Id", session + ":0", false}, {"other sdk", "User-Agent", "other", false},
		{"native header", "X-Codex-Turn-Metadata", "{}", false}, {"body metadata", "", "", false}, {"unknown format", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := http.Header{}
			id := session
			if tc.name == "unknown format" {
				id = "session-custom"
			}
			h.Set("User-Agent", "deepseek-harness/test")
			h.Set("Session-Id", id)
			h.Set("X-Client-Request-Id", id)
			if tc.name == "underscore" {
				h.Del("Session-Id")
				h.Set("Session_id", id)
			}
			if tc.header != "" {
				h.Set(tc.header, tc.value)
			}
			body := normal
			if tc.name == "body metadata" {
				body = strings.TrimSuffix(body, "}") + `,"client_metadata":{"session_id":"other"}}`
			}
			dist, meta, out := signedSessionCompatRequest(t, "/v1/responses", body, body, h)
			if !tc.accepts {
				require.True(t, dist.IdentityConflict)
				require.Equal(t, "conflict", meta.RootSessionState)
				require.Equal(t, h.Get("X-Client-Request-Id"), out.Get("X-Client-Request-Id"))
				return
			}
			require.True(t, dist.Resolved && !dist.Related && !dist.IdentityConflict)
			require.Equal(t, id, dist.RootID)
			require.Equal(t, id, meta.RootSessionID)
			require.Equal(t, "root", meta.RootSessionRelation)
			require.Equal(t, id, out.Get("Session-Id"))
			require.Empty(t, out.Values("X-Client-Request-Id"))
			require.Empty(t, meta.SessionAccounting)
		})
	}
}

func TestMemoryChatCarriesVerifiedMarkerOrBoundProof(t *testing.T) {
	const root = "01a17711-0000-7000-8000-000000000101"
	const leaf = "01a17711-0000-7000-8000-000000000102"
	const device = "cefcd7ba-82aa-4203-9f03-b23c0db1c302"
	const wire = `{"model":"gpt-6-astra","messages":[{"role":"user","content":"test"}]}`
	for _, kind := range []string{"unlinked", "marker", "alias", "parent", "fork", "wrong window", "unknown agent", "wrong client", "no device", "old context", "user turn", "body conflict", "previous response", "different kind", "conflicting labels"} {
		t.Run(kind, func(t *testing.T) {
			h := http.Header{}
			h.Set("User-Agent", "Codex Desktop/test")
			h.Set("Session-Id", root)
			h.Set("Thread-Id", leaf)
			h.Set("X-Codex-Window-Id", leaf+":0")
			h.Set("X-Client-Request-Id", leaf)
			h.Set("X-Codex-Installation-Id", device)
			turn := map[string]string{"session_id": root, "thread_id": leaf, "thread_source": "memory_consolidation", "request_kind": "turn"}
			md := map[string]string{"session_id": root, "thread_id": leaf}
			switch kind {
			case "marker":
				md["x-openai-subagent"] = "memory_consolidation"
			case "alias":
				md["x_openai_subagent"] = "memory_consolidation"
			case "parent":
				h.Set("X-Codex-Parent-Thread-Id", root)
			case "fork":
				md["forked_from_thread_id"] = root
			case "wrong window":
				h.Set("X-Codex-Window-Id", leaf+":1")
			case "unknown agent":
				h.Set("User-Agent", "other")
			case "wrong client":
				h.Set("X-Client-Request-Id", root)
			case "no device":
				h.Del("X-Codex-Installation-Id")
			case "old context":
				h.Set("X-Codex-Turn-State", "old")
			case "user turn":
				turn["turn_trigger"] = "composer"
			case "body conflict":
				md["thread_id"] = root
			case "different kind":
				turn["request_kind"] = "memory"
			case "conflicting labels":
				md["thread_source"] = "user"
			}
			h.Set("X-Codex-Turn-Metadata", common.GetJsonString(turn))
			body := strings.TrimSuffix(wire, "}") + `,"client_metadata":` + common.GetJsonString(md) + "}"
			if kind == "previous response" {
				body = strings.TrimSuffix(body, "}") + `,"previous_response_id":"prior"}`
			}
			dist, meta, out := signedSessionCompatRequest(t, "/v1/chat/completions", body, wire, h)
			switch kind {
			case "marker", "alias":
				require.True(t, dist.Resolved && dist.Related)
				require.Equal(t, "memory_consolidation", out.Get("X-OpenAI-Subagent"))
				require.Empty(t, meta.MemoryThreadProof)
				require.Equal(t, leaf, meta.ChatThreadID)
			case "parent", "fork":
				require.True(t, dist.Resolved && dist.Related)
				require.Empty(t, meta.MemoryThreadProof)
			case "unlinked":
				require.True(t, dist.IdentityConflict)
				require.Equal(t, "conflict", meta.RootSessionState)
				require.NotEmpty(t, meta.MemoryThreadProof)
				require.Equal(t, memoryThreadProof(out), meta.MemoryThreadProof)
				require.Empty(t, out.Get("X-OpenAI-Subagent"))
				require.Empty(t, meta.RootSessionID)
				require.Empty(t, meta.PassiveFeature)
				require.Empty(t, meta.SessionAccounting)
			default:
				require.Empty(t, meta.MemoryThreadProof)
				require.Empty(t, out.Get("X-OpenAI-Subagent"))
			}
		})
	}
}

func TestMemoryMarkerAndLabelsSurviveBodyOnlyChatConversion(t *testing.T) {
	const root = "01a17711-0000-7000-8000-000000000101"
	const leaf = "01a17711-0000-7000-8000-000000000102"
	const wire = `{"model":"gpt-6-astra","messages":[{"role":"user","content":"test"}]}`
	metadata := map[string]string{
		"session_id": root, "thread_id": leaf, "x-codex-window-id": leaf + ":0",
		"x-openai-subagent": "memory_consolidation",
		"x-codex-turn-metadata": common.GetJsonString(map[string]string{
			"thread_source": "memory_consolidation", "request_kind": "turn", "private_extra": "not-forwarded",
		}),
	}
	original := strings.TrimSuffix(wire, "}") + `,"client_metadata":` + common.GetJsonString(metadata) + "}"
	_, meta, out := signedSessionCompatRequest(t, "/v1/chat/completions", original, wire, http.Header{})
	require.Equal(t, "memory_consolidation", out.Get("X-OpenAI-Subagent"))
	require.JSONEq(t, `{"thread_source":"memory_consolidation","request_kind":"turn"}`, out.Get("X-Codex-Turn-Metadata"))
	require.Equal(t, "chat_client_metadata", meta.RootAssociation)
	require.Equal(t, leaf, meta.ChatThreadID)
	require.Empty(t, meta.MemoryThreadProof)
}

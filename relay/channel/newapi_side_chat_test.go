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
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSignedSideChatWindowEvidence(t *testing.T) {
	const root = "01a03e64-9934-78b3-aa52-2bed5b16e0e4"
	const parent = "01a03dd9-5601-76d0-a76f-f3643be350ff"
	const other = "01a095b5-86a3-7ec2-af42-0bb1111ef330"
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"verified", true}, {"parent_session_header", true}, {"body_only", true}, {"nested_string", true},
		{"unrelated", false}, {"ambient", false}, {"missing_parent", false}, {"subagent", false},
		{"sample", false}, {"missing_root", false}, {"other_thread", false}, {"other_parent", false},
		{"no_user_role", false}, {"compaction", false}, {"protocol_compaction", false}, {"other_ingress", false},
		{"other_endpoint", false}, {"unknown_source", false}, {"ordinary", false}, {"conflicting_header", false}, {"without_window", false}, {"no_turn", false}, {"prewarm", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			c.Request.RemoteAddr = "203.0.113.10:1101"
			c.Request.Header.Set("Session-Id", root)
			c.Request.Header.Set("Thread-Id", root)
			c.Request.Header.Set("X-Codex-Window-Id", root+":0")
			m := map[string]any{"session_id": root, "thread_id": root, "forked_from_thread_id": parent, "thread_source": "tui_side_chat", "request_kind": "turn", "turn_trigger": "composer", "window_id": root + ":0", "turn_id": other}
			// A downstream assertion of eligibility is never trusted.
			c.Request.Header.Set("X-NewAPI-User-Side-Chat", "true")
			switch tc.name {
			case "without_window":
				delete(m, "window_id")
				c.Request.Header.Del("X-Codex-Window-Id")
			case "no_turn":
				delete(m, "turn_id")
			case "parent_session_header":
				c.Request.Header.Set("Session-Id", parent)
			case "ambient":
				m["turn_trigger"] = "automation_heartbeat_scheduled"
			case "missing_parent":
				delete(m, "forked_from_thread_id")
			case "subagent":
				m["subagent_kind"] = "thread_spawn"
			case "sample":
				m["thread_source"] = "thread_sample"
			case "missing_root":
				delete(m, "session_id")
			case "other_thread":
				m["thread_id"] = other
			case "other_parent":
				m["parent_thread_id"] = other
			case "compaction":
				m["request_kind"] = "compaction"
			case "protocol_compaction":
				c.Set(common.CodexProtocolCompactionKey, true)
			case "other_ingress":
				c.Request.URL.Path = "/v1/chat/completions"
			case "unknown_source":
				m["thread_source"] = "future_unknown"
			case "ordinary":
				m["thread_source"] = "user"
			}
			raw, err := common.Marshal(m)
			require.NoError(t, err)
			if tc.name != "body_only" {
				c.Request.Header.Set("X-Codex-Turn-Metadata", string(raw))
			}
			if tc.name == "conflicting_header" {
				c.Request.Header.Set("X-Codex-Turn-Metadata", strings.Replace(string(raw), parent, other, 1))
			}
			var nested any = m
			if tc.name == "nested_string" {
				nested = string(raw)
			}
			metaBody, err := common.Marshal(map[string]any{"x-codex-turn-metadata": nested, "user_side_chat": true})
			require.NoError(t, err)
			info := &relaycommon.RelayInfo{UserId: 42, TokenId: 7, RequestId: "fixture-side-chat", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 22, ApiKey: "test-key"}, Request: &dto.OpenAIResponsesRequest{ClientMetadata: metaBody}}
			if tc.name == "prewarm" {
				disabled := false
				info.Request.(*dto.OpenAIResponsesRequest).Generate = &disabled
			}
			if tc.name != "no_user_role" {
				signedRoot := root
				if tc.name == "unrelated" {
					signedRoot = other
				}
				require.True(t, SetCodexTurnRootSessionOverride(c, signedRoot, true, "", "user", "turn", ""))
			}
			binding := newAPIPolicyBinding{Enabled: true, PlatformID: "newapi", Target: "http://127.0.0.1:18192", Secret: "0123456789abcdef0123456789abcdef", CodexKeyFingerprint: fmt.Sprintf("%x", sha256.Sum256([]byte("test-key")))}
			for _, endpoint := range []string{"/v1/session-windows", "/v1/responses"} {
				if tc.name == "other_endpoint" {
					endpoint = "/v1/responses/compact"
				}
				payload := []byte(`{"operation":"quote_tiered"}`)
				req, err := http.NewRequest(http.MethodPost, binding.Target+endpoint, bytes.NewReader(payload))
				require.NoError(t, err)
				cfg := newAPIPolicyConfig{Enabled: true, Bindings: []newAPIPolicyBinding{binding}}
				require.NoError(t, applyNewAPIPolicyHeadersWithConfig(c, req, info, bytes.NewReader(payload), cfg))
				encoded, err := base64.RawURLEncoding.DecodeString(req.Header.Get("X-NewAPI-Policy-Meta"))
				require.NoError(t, err)
				var meta newAPIPolicyMeta
				require.NoError(t, common.Unmarshal(encoded, &meta))
				require.Equal(t, tc.want, meta.UserSideChat, endpoint)
				if endpoint == "/v1/session-windows" && tc.want {
					require.Equal(t, "tui_side_chat", meta.ForkSource)
					require.Equal(t, "self_root", meta.ForkGraph)
				} else if endpoint == "/v1/responses" {
					require.Empty(t, meta.ForkSource)
					require.Empty(t, meta.ForkGraph)
				}
				if endpoint == "/v1/session-windows" && tc.name == "sample" {
					require.Equal(t, "thread_sample", meta.ForkSource)
				}
				if endpoint == "/v1/session-windows" && tc.name == "missing_root" {
					require.Equal(t, "missing_root", meta.ForkGraph)
				}
				if tc.want {
					require.Equal(t, root, meta.RootSessionID)
					require.Equal(t, newAPIPolicyRootSessionFingerprint("newapi", "42", parent), meta.ForkedFromSessionFingerprint)
					require.Equal(t, "user", meta.ThreadSource)
					require.Equal(t, newAPIPolicyRootSessionRelationRelated, meta.RootSessionRelation)
					require.Zero(t, meta.IndependentRootVersion)
					require.NotEmpty(t, req.Header.Get("X-NewAPI-Policy-Meta-Signature"))
				}
			}
		})
	}
}

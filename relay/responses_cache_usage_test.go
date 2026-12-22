package relay

import (
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesCacheCompactionIsPerOperation(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want bool
	}{
		{"trigger", `{"input":[{"role":"user"},{"type":"compaction_trigger"}]}`, true},
		{"one item", `{"input":{"type":" Compaction_Trigger "}}`, true},
		{"escaped type", `{"input":[{"type":"compaction\u005ftrigger"}]}`, true},
		{"turn metadata", `{"input":"hi","client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"compaction\"}"}}`, true},
		{"ordinary history", `{"input":[{"type":"compaction","encrypted_content":"old"},{"type":"message"}],"context_management":[{"type":"compaction"}]}`, false},
		{"nested", `{"input":[{"type":"function_call_output","output":[{"type":"compaction_trigger"}]},{"content":"compaction_trigger"}]}`, false},
		{"quoted", `{"input":"{\"type\":\"compaction_trigger\"}","compaction_trigger":true}`, false},
		{"bad metadata", `{"client_metadata":{"x-codex-turn-metadata":"{\"request_kind\":\"compaction\"} extra"}}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var req dto.OpenAIResponsesRequest
			body := []byte(tt.body)
			require.NoError(t, common.Unmarshal(body, &req))
			assert.Equal(t, tt.want, responsesInputCompaction(req.Input, req.ClientMetadata))
			assert.Equal(t, tt.want, responsesWireCompaction(body))
		})
	}
}

func TestResponsesCacheStatsLeaveRawBodyIntact(t *testing.T) {
	type captured struct {
		body   []byte
		digest string
		turn   string
	}
	got := make(chan captured, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		got <- captured{raw, r.Header.Get("X-NewAPI-Body-SHA256"), r.Header.Get("X-Codex-Turn-Metadata")}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"message":"fixture","type":"invalid_request_error"}}`)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CODEX2API_POLICY_ENABLED", "true")
	t.Setenv("CODEX2API_POLICY_IDENTITY_FORWARD_ENABLED", "true")
	t.Setenv("CODEX2API_POLICY_BINDINGS", fmt.Sprintf(`[{"platform_id":"test","target":%q,"codex_key_fingerprint":"%x","secret":"0123456789abcdef0123456789abcdef","enabled":true}]`, srv.URL, sha256.Sum256([]byte("selected-channel-key"))))
	t.Setenv("CODEX2API_POLICY_SECRET", "")
	t.Setenv("CODEX2API_POLICY_TARGETS", "")
	body := []byte(`{ "model":"gpt-6.1-sol", "input":[ {"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,QUJDRA=="}]}, {"type":"compaction_trigger"} ], "custom":{"keep":9007199254740993}, "stream":true }`)
	const turn = `{"request_kind":"compaction"}`
	history := []byte(`{"model":"gpt-6.1-sol","input":[{"type":"compaction","encrypted_content":"old"}]}`)
	for _, tc := range []struct {
		name          string
		raw           []byte
		header        string
		channel, want bool
	}{
		{"direct trigger", body, "", false, true},
		{"effective header", history, turn, false, true},
		{"only on outgoing request", history, "", true, true},
		{"stable client header takes precedence", history, `{"request_kind":"normal"}`, true, false},
		{"old checkpoint only", history, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, info := responsesFidelityContext(t, tc.raw, srv.URL, true)
			c.Set("responses_websocket", false)
			c.Request.Header.Set("X-Codex-Turn-Metadata", tc.header)
			expectedHeader := tc.header
			if tc.channel {
				common.SetContextKey(c, constant.ContextKeyChannelHeaderOverride, map[string]any{"X-Codex-Turn-Metadata": turn})
				if tc.header == "" {
					expectedHeader = turn
				}
			}
			var req dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal(tc.raw, &req))
			info.Request = &req
			info.UserId, info.TokenId = 101, 202
			info.CodexCacheCompaction = !tc.want
			failure := ResponsesHelper(c, info)
			require.NotNil(t, failure)
			require.Equal(t, http.StatusBadRequest, failure.StatusCode)
			require.Len(t, got, 1)
			observed := <-got
			assert.Equal(t, tc.raw, observed.body)
			assert.Equal(t, fmt.Sprintf("%x", sha256.Sum256(tc.raw)), observed.digest)
			assert.Equal(t, expectedHeader, observed.turn)
			assert.Equal(t, tc.want, info.CodexCacheCompaction)
		})
	}
	for _, tc := range []struct {
		name, base string
		frame      []byte
		want       bool
	}{
		{"recognized turn", srv.URL, body, true},
		{"unrelated destination", "http://elsewhere.invalid", body, false},
		{"old marker on handshake", srv.URL, history, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, info := responsesFidelityContext(t, tc.frame, tc.base, true)
			c.Request.Header.Set("X-Codex-Turn-Metadata", `{"request_kind":"compaction"}`)
			var frame dto.OpenAIResponsesRequest
			require.NoError(t, common.Unmarshal(tc.frame, &frame))
			info.CodexCacheCompaction = true
			wire, apiErr := buildResponsesWSCreatePayload(c, info, frame, nil, "")
			require.Nil(t, apiErr)
			assert.Equal(t, tc.want, info.CodexCacheCompaction)
			assert.JSONEq(t, gjson.GetBytes(tc.frame, "input").Raw, gjson.GetBytes(wire, "input").Raw)
			assert.Equal(t, gjson.GetBytes(tc.frame, "custom.keep").Raw, gjson.GetBytes(wire, "custom.keep").Raw)
		})
	}
}

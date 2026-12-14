package controller

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestChatThreadOnlyAfterCompletedRelay(t *testing.T) {
	const (
		root  = "01a17841-0000-7000-8000-000000000101"
		child = "01a17841-0000-7000-8000-000000000102"
		path  = "/v1/chat/completions"
	)
	for _, ending := range []string{"json", "done", "early EOF"} {
		t.Run(ending, func(t *testing.T) {
			fixture := newResponsesWSBillingTest(t, `tier("base", p * 2)`, nil)
			bindTestCodexPolicyChannel(t, fixture.channel)
			headers := make(chan http.Header, 4)
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				headers <- r.Header.Clone()
				if ending != "json" && r.Header.Get("Thread-Id") == root {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: "+`{"id":"chatcmpl-test","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{"content":"test"}}]}`+"\n\n")
					if ending == "done" {
						fmt.Fprint(w, "data: "+`{"id":"chatcmpl-test","object":"chat.completion.chunk","model":"gpt-4o","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`+"\n\ndata: [DONE]\n\n")
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"chatcmpl-test","object":"chat.completion","model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"test"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`)
			}
			engine := gin.New()
			engine.POST(path, middleware.TokenAuth(), middleware.Distribute(), func(c *gin.Context) { Relay(c, types.RelayFormatOpenAI) })
			var firstKey string
			for _, thread := range []string{root, child} {
				body := fmt.Sprintf(`{"model":"ws-billing","stream":%t,"messages":[{"role":"user","content":"test"}]}`, thread == root && ending != "json")
				r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer sk-"+fixture.token.Key)
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("User-Agent", "Codex Desktop/0.177.4 (Windows)")
				r.Header.Set("Session-Id", root)
				r.Header.Set("Thread-Id", thread)
				r.Header.Set("X-Client-Request-Id", thread)
				r.Header.Set("X-Codex-Window-Id", thread+":0")
				if thread == root {
					r.Header.Set("X-Codex-Turn-Metadata", `{"session_id":"`+root+`","thread_id":"`+root+`","thread_source":"user","request_kind":"turn"}`)
				}
				rec := httptest.NewRecorder()
				engine.ServeHTTP(rec, r)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Len(t, headers, 1)
				sent := <-headers
				require.NotEmpty(t, sent.Get("X-NewAPI-Policy-Meta-Signature"))
				raw, err := base64.RawURLEncoding.DecodeString(sent.Get("X-NewAPI-Policy-Meta"))
				require.NoError(t, err)
				var meta map[string]any
				require.NoError(t, common.Unmarshal(raw, &meta))
				if thread == root {
					firstKey = sent.Get("Authorization")
					require.Equal(t, "root", meta["root_session_relation"])
					continue
				}
				if ending == "early EOF" {
					require.Equal(t, "conflict", meta["root_session_state"])
					require.NotContains(t, meta, "chat_thread_id")
					continue
				}
				require.Equal(t, firstKey, sent.Get("Authorization"))
				require.Equal(t, root, meta["root_session_id"])
				require.Equal(t, child, meta["chat_thread_id"])
				require.Equal(t, "chat_confirmed_root", meta["root_association"])
			}
		})
	}
}

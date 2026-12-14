package controller

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func bindTestCodexPolicyChannel(t *testing.T, channel *model.Channel) {
	t.Helper()
	var bindings []map[string]any
	for _, key := range strings.Split(channel.Key, "\n") {
		bindings = append(bindings, map[string]any{
			"platform_id": "newapi", "target": channel.GetBaseURL(),
			"codex_key_fingerprint": fmt.Sprintf("%x", sha256.Sum256([]byte(key))),
			"secret":                "0123456789abcdef0123456789abcdef", "enabled": true,
		})
	}
	t.Setenv("CODEX2API_POLICY_ENABLED", "true")
	t.Setenv("CODEX2API_POLICY_IDENTITY_FORWARD_ENABLED", "true")
	t.Setenv("CODEX2API_POLICY_BINDINGS", common.GetJsonString(bindings))
	t.Setenv("CODEX2API_POLICY_SECRET", "")
	t.Setenv("CODEX2API_POLICY_TARGETS", "")
}

// The classifier is authorized through the configured Codex channel. It is
// intentionally absent from the ordinary model list for this group.
func TestResponsesWebSocketRevalidatesDelegatedBackgroundModel(t *testing.T) {
	const (
		modelName = "gpt-5.6-luna"
		root      = "01a17841-0000-7000-8000-000000000101"
		thread    = "01a17841-0000-7000-8000-000000000102"
	)
	for _, scenario := range []string{"continued", "ordinary_second_turn", "binding_revoked", "key_rotated", "group_removed"} {
		t.Run(scenario, func(t *testing.T) {
			var calls atomic.Int32
			fixture := newResponsesWSBillingTest(t, `tier("base", p * 2)`, func(ws *websocket.Conn, _ *http.Request) {
				for {
					if _, _, err := ws.ReadMessage(); err != nil {
						return
					}
					id := fmt.Sprintf("resp_%d", calls.Add(1))
					response := map[string]any{"id": id, "status": "completed", "output": []any{}, "usage": map[string]int{"input_tokens": 10, "output_tokens": 1, "total_tokens": 11}}
					if ws.WriteJSON(map[string]any{"type": "response.completed", "response": response}) != nil {
						return
					}
				}
			})
			require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{
				"billing_setting.billing_mode": common.GetJsonString(map[string]string{modelName: "tiered_expr"}),
				"billing_setting.billing_expr": common.GetJsonString(map[string]string{modelName: `tier("base", p * 2)`}),
			}))
			require.False(t, model.IsChannelEnabledForGroupModel("default", modelName, fixture.channel.Id))
			bindTestCodexPolicyChannel(t, fixture.channel)
			var quotas []int
			for i := 1; i <= 2; i++ {
				turn := map[string]string{
					"session_id": root, "thread_id": thread, "thread_source": "guardian_classifier",
					"turn_trigger": "guardian_classifier", "guardian_classifier_source_thread_id": root,
					"turn_id":        fmt.Sprintf("01a17841-0000-7000-8000-00000000030%d", i),
					"parent_turn_id": "01a17841-0000-7000-8000-000000000401",
				}
				payload := map[string]any{"type": "response.create", "model": modelName, "input": "synthetic check",
					"client_metadata": map[string]string{"session_id": root, "thread_id": thread,
						"x-openai-subagent": "guardian", "x-codex-window-id": thread + ":0", "x-codex-turn-metadata": common.GetJsonString(turn)},
				}
				if i == 2 {
					switch scenario {
					case "ordinary_second_turn":
						delete(payload, "client_metadata")
					case "binding_revoked":
						t.Setenv("CODEX2API_POLICY_BINDINGS", "[]")
					case "key_rotated":
						require.NoError(t, model.DB.Model(fixture.channel).Update("key", "new-first\nnew-second").Error)
					case "group_removed":
						require.NoError(t, model.DB.Model(fixture.channel).Update("group", "unrelated").Error)
					}
				}
				require.NoError(t, fixture.client.WriteJSON(payload))
				event := readResponsesWSTestEvent(t, fixture.client)
				if i == 1 || scenario == "continued" {
					require.Equal(t, "response.completed", event["type"], "%v", event)
					quotas = append(quotas, 10)
					continue
				}
				require.Equal(t, "error", event["type"])
				failure, ok := event["error"].(map[string]any)
				require.True(t, ok)
				assert.Equal(t, "access_denied", failure["code"])
			}
			fixture.closeAndWait(t)
			assert.EqualValues(t, 1, fixture.connections.Load())
			assert.EqualValues(t, len(quotas), calls.Load())
			assertResponsesWSAccounting(t, fixture, quotas)
		})
	}
}

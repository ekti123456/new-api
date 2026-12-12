package service

import (
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesTurnEffortLog(t *testing.T) {
	const enter = `{"type":"configuration_update","reasoning":{"effort":"disabled"}}`
	const exit = `{"type":"configuration_update","reasoning":{"effort":"medium"}}`
	const tool = `{"type":"function_call_output","output":` + exit + `}`
	const selected = `{"x-codex-turn-metadata":"{\"reasoning_effort\":\"persistent\"}"}`
	for _, tc := range []struct{ name, root, input, meta, prev, want string }{
		{"switch in", "high", enter + "," + tool, selected, "", "persistent"},
		{"switch back", "high", enter + "," + exit, selected, "", "medium"},
		{"first turn", "disabled", tool, `{"x-codex-turn-metadata":{"reasoning_effort":"persistent"}}`, "", "persistent"},
		{"incremental", "high", tool, selected, "resp_local", "persistent"},
		{"stale metadata", "high", tool, selected, "", "high"},
		{"no selection", "disabled", tool, "{}", "", "disabled"},
		{"max", "max", tool, "{}", "", "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			req := &dto.OpenAIResponsesRequest{Model: "gpt-6.3-astra", Input: []byte("[" + tc.input + "]"), ClientMetadata: []byte(tc.meta), PreviousResponseID: tc.prev, Reasoning: &dto.Reasoning{Effort: tc.root}}
			orig, err := common.Marshal(req)
			require.NoError(t, err)
			for _, root := range []string{tc.root, ""} {
				info := relaycommon.GenRelayInfoResponses(c, req)
				info.InitChannelMeta(c)
				info.ReasoningEffort = root
				other := GenerateTextOtherInfo(c, info, 1, 1, 1, 0, 1, 0, 1)
				assert.Equal(t, tc.want, other["reasoning_effort"])
				admin, ok := other["admin_info"].(map[string]interface{})
				require.True(t, ok)
				if tc.want != tc.root {
					assert.Equal(t, tc.root, admin["original_reasoning_effort"])
				} else {
					assert.NotContains(t, admin, "original_reasoning_effort")
				}
				assert.NotContains(t, other, "original_reasoning_effort")
				assert.Equal(t, root, info.ReasoningEffort)
				after, err := common.Marshal(req)
				require.NoError(t, err)
				assert.Equal(t, orig, after)
			}
		})
	}
}

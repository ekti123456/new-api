package middleware

import (
	"net/http"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentCreatedChatManualInputEnforcesUserModelLimit(t *testing.T) {
	setupCodexRootDistributorTest(t)
	const thread = "01a06020-0000-7000-8000-000000000141"
	const turn = "01a06020-0000-7000-8000-000000000142"
	for _, trigger := range []string{"composer", "composer_queue"} {
		t.Run(trigger, func(t *testing.T) {
			c, recorder := codexMainRootTurnContext(65081, 82191, 0, thread, turn)
			defer common.CleanupBodyStorage(c)
			raw := strings.NewReplacer(`"user"`, `"agent_created_thread"`, `"composer"`, `"`+trigger+`"`).Replace(c.GetHeader("X-Codex-Turn-Metadata"))
			c.Request.Header.Set("X-Codex-Turn-Metadata", raw)
			common.SetContextKey(c, constant.ContextKeyTokenModelLimitEnabled, true)
			common.SetContextKey(c, constant.ContextKeyTokenModelLimit, map[string]bool{})
			_, background := codexUserConcurrencyPolicy(c)
			assert.False(t, background)
			Distribute()(c)
			require.True(t, c.IsAborted())
			assert.Equal(t, http.StatusForbidden, recorder.Code)
			assert.False(t, common.GetContextKeyBool(c, constant.ContextKeyCodexBackgroundDelegated))
			assert.Equal(t, raw, c.GetHeader("X-Codex-Turn-Metadata"))
			classification, ok := common.GetCodexRequestClassification(c)
			require.True(t, ok)
			assert.Equal(t, "user", classification.Type)
		})
	}
}

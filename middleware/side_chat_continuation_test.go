package middleware

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/service"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestRecordedSideChatContinuationKeepsUserWindow(t *testing.T) {
	ch, _, fingerprint := setupCodexRootDistributorTest(t)
	const user = 93001
	root, other := uuid.NewString(), uuid.NewString()
	binding := service.CodexRootChannelBinding{ChannelID: ch.Id, SelectedGroup: "pro", KeyFingerprint: fingerprint}
	require.NoError(t, service.StoreCodexRootChannelBinding(user, root, binding))
	require.NoError(t, service.StoreCodexThreadRootBinding(user, root, root, binding))
	for _, scenario := range []string{"known", "followup", "unknown_turn", "partial", "queue", "other_user", "not_saved", "agent", "title", "child", "other_turn", "conflict", "not_composer", "foreign_leaf", "no_turn"} {
		t.Run(scenario, func(t *testing.T) {
			turn := uuid.NewString()
			c, _ := codexMainRootTurnContext(user, 90002, ch.Id, root, turn)
			r := relaychannel.CodexRootSessionResolution{Resolved: true, ThreadSource: "tui_side_chat", RequestKind: "turn", RootID: root, SessionID: root, ThreadID: root, TurnID: turn, TurnTrigger: "composer"}
			switch scenario {
			case "followup":
				r.TurnTrigger = ""
				require.NoError(t, service.StoreCodexTurnRootBinding(user, turn, root, binding, service.CodexTurnRouteIdentity{RootOwner: true, ThreadSource: "user", RequestKind: "turn"}))
			case "unknown_turn":
				r.TurnTrigger = ""
			case "partial":
				r.Related = true
				r.ParentThreadPresent = true
				r.ParentTurnID = other
				r.RootTurnID = other
			case "queue":
				r.TurnTrigger = "composer_queue"
			case "other_user":
				common.SetContextKey(c, constant.ContextKeyUserId, user+1)
			case "not_saved":
				r.RootID, r.ThreadID, r.SessionID = other, other, other
			case "agent":
				r.SubagentKind = "thread_spawn"
			case "title":
				r.RequestKind = "thread_title"
			case "child":
				r.Related = true
			case "other_turn":
				r.RootTurnID = other
			case "conflict":
				r.IdentityConflict = true
			case "not_composer":
				r.TurnTrigger = "automation_heartbeat_scheduled"
			case "foreign_leaf":
				r.ThreadID = other
			case "no_turn":
				r.TurnID = ""
			}
			require.NoError(t, restoreSideChatOwner(c, &r))
			if scenario == "known" || scenario == "queue" || scenario == "followup" || scenario == "partial" {
				require.Equal(t, "user", r.ThreadSource)
				require.False(t, relaychannel.IsCodexBackgroundRequest(r))
				require.Equal(t, root, r.RootID)
			} else {
				require.Equal(t, "tui_side_chat", r.ThreadSource)
				require.True(t, relaychannel.IsCodexBackgroundRequest(r))
			}
		})
	}
}

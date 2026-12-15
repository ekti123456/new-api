package openai

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/channel"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// A verified stream block must reach the user policy transaction and stop
// local token estimation, even when the client uses a different protocol.
func TestCodexPolicyStreamBlock(t *testing.T) {
	const secret = "fixture-only-codex-policy-stream-secret"
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "policy.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Token{}, &model.UserSession{}, &model.Log{}, &model.CodexPolicyDecision{}, &model.CodexPolicyUserState{}, &model.CodexPolicyRestrictionEvent{}, &model.CodexPolicyDeviceBlock{}))
	prev, prevLog, prevTimeout, redis := model.DB, model.LOG_DB, constant.StreamingTimeout, common.RedisEnabled
	model.DB, model.LOG_DB, constant.StreamingTimeout, common.RedisEnabled = db, db, 30, false
	t.Cleanup(func() {
		model.DB, model.LOG_DB, constant.StreamingTimeout, common.RedisEnabled = prev, prevLog, prevTimeout, redis
		conn, e := db.DB()
		require.NoError(t, e)
		require.NoError(t, conn.Close())
	})
	for _, tc := range []struct {
		name                                                      string
		responses, routed, admin, invalid, header, belowThreshold bool
		converted, buffered                                       bool
	}{
		{name: "split_chat", routed: true},
		{name: "primary_chat"},
		{name: "split_responses", routed: true, responses: true},
		{name: "chat_to_responses", routed: true, converted: true},
		{name: "responses_to_chat", routed: true, responses: true, converted: true},
		{name: "responses_to_buffered_chat", routed: true, responses: true, converted: true, buffered: true},
		{name: "admin", routed: true, admin: true},
		{name: "tampered", routed: true, invalid: true},
		{name: "below_threshold", routed: true, belowThreshold: true},
		{name: "legacy_header", routed: true, header: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := common.RoleCommonUser
			if tc.admin {
				role = common.RoleAdminUser
			}
			user := model.User{Username: tc.name, Role: role, Group: "default", Status: common.UserStatusEnabled, AuthVersion: 1, AffCode: tc.name}
			require.NoError(t, db.Create(&user).Error)
			requestID, decisionID := "req_"+tc.name, "dec_"+tc.name
			evidence, rule := strings.Repeat("a", 64), "0123456789abcdef"
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write([]byte(strings.Join([]string{"policy-decision-v1", requestID, decisionID, "block", "balanced", model.CodexPolicyReasonUpstreamCyberPolicy, "critical", "true", rule, evidence}, "\n")))
			signature := hex.EncodeToString(mac.Sum(nil))
			if tc.invalid {
				signature = strings.Repeat("0", 64)
			}
			meta := gin.H{"request_id": requestID, "decision_id": decisionID, "action": "block", "profile": "balanced", "reason_code": model.CodexPolicyReasonUpstreamCyberPolicy, "severity": "critical", "strike_eligible": true, "rule_version": rule, "evidence_sha256": evidence, "signature_version": "v1", "response_signature": signature}
			problem := gin.H{"code": "cyber_policy", "message": "Request blocked by policy", "type": "invalid_request_error", "details": gin.H{"codex2api_policy": meta}}
			frame := gin.H{"error": problem}
			partial := `{"id":"chatcmpl_1","model":"gpt-test","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"partial"}}]}`
			if tc.responses {
				frame = gin.H{"type": "response.failed", "response": gin.H{"status": "failed", "error": problem}}
				partial = `{"type":"response.output_text.delta","delta":"partial"}`
			}
			terminal, err := common.Marshal(frame)
			require.NoError(t, err)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, e := base64.RawURLEncoding.DecodeString(r.Header.Get("X-NewAPI-Policy-Meta"))
				var forwarded struct {
					Routed bool `json:"ua_routed"`
				}
				if e != nil || common.Unmarshal(raw, &forwarded) != nil || forwarded.Routed != tc.routed || r.Header.Get("X-NewAPI-Request-ID") != requestID {
					t.Error("missing or wrong signed routing context")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if tc.header {
					for key, value := range map[string]string{
						"Violation": "true", "Request-ID": requestID, "Decision-ID": decisionID, "Action": "block",
						"Profile": "balanced", "Reason": model.CodexPolicyReasonUpstreamCyberPolicy,
						"Severity": "critical", "Strike-Eligible": "true", "Rule-Version": rule,
						"Evidence-SHA256": evidence, "Signature-Version": "v1", "Response-Signature": signature,
					} {
						w.Header().Set("X-Codex2API-Policy-"+key, value)
					}
					return
				}
				fmt.Fprintf(w, "data: %s\n\ndata: %s\n\n", partial, partial)
				w.(http.Flusher).Flush()
				fmt.Fprintf(w, "data: %s\n\n", terminal)
			}))
			defer upstream.Close()
			settings := channel.NewAPIPolicySettings{Enabled: true, IdentityForwardEnabled: true, AuditEnabled: true, StrikeEnabled: true, AccountBanEnabled: true, DeviceBlockEnabled: true, BanAfter: 1, WindowSeconds: 604800,
				Bindings: []channel.NewAPIPolicyBinding{{Target: upstream.URL, PlatformID: "mock", Secret: secret, Enabled: true, Mode: "enforce"}}}
			if tc.belowThreshold {
				settings.BanAfter = 2
			}
			require.NoError(t, settings.Normalize())
			raw, err := common.Marshal(settings)
			require.NoError(t, err)
			common.OptionMapRWMutex.Lock()
			old := common.OptionMap
			common.OptionMap = map[string]string{channel.NewAPIPolicyOption: string(raw)}
			common.OptionMapRWMutex.Unlock()
			t.Cleanup(func() { common.OptionMapRWMutex.Lock(); common.OptionMap = old; common.OptionMapRWMutex.Unlock() })
			c, rec, _, info := newResponsesChatTestContext(t, "", true)
			info.ChannelType, info.ChannelId, info.ChannelBaseUrl, info.ApiKey = constant.ChannelTypeOpenAI, 22, upstream.URL, "fixture-key"
			if tc.routed {
				info.ChannelId = 42
			}
			info.RequestId, info.UserId, info.TokenId = requestID, user.Id, 9
			info.RelayMode = relayconstant.RelayModeChatCompletions
			info.RequestURLPath = "/v1/chat/completions"
			handle := OaiStreamHandler
			if tc.responses {
				info.RelayMode = relayconstant.RelayModeResponses
				info.RelayFormat = types.RelayFormatOpenAIResponses
				info.RequestURLPath = "/v1/responses"
				handle = OaiResponsesStreamHandler
			}
			if tc.converted {
				if tc.responses {
					info.RelayFormat = types.RelayFormatOpenAI
					handle = OaiResponsesToChatStreamHandler
					if tc.buffered {
						handle = OaiResponsesToChatBufferedStreamHandler
					}
				} else {
					info.RelayFormat = types.RelayFormatOpenAIResponses
					handle = OaiChatToResponsesStreamHandler
				}
			}
			info.SetEstimatePromptTokens(301050)
			body := []byte(`{"model":"gpt-test","stream":true,"messages":[{"role":"user","content":"hello"}]}`)
			if tc.responses {
				body = []byte(`{"model":"gpt-test","stream":true,"input":"hello"}`)
			}
			c.Request = httptest.NewRequest(http.MethodPost, info.RequestURLPath, bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")
			common.SetContextKey(c, constant.ContextKeyChannelAffinityUserAgentRouted, tc.routed)
			c.Set(common.CodexPolicyDeviceContextKey, "019b01ed-48c7-7a31-b1de-b16803964a35")
			resp, err := channel.DoApiRequest(&Adaptor{}, c, info, bytes.NewReader(body))
			require.NoError(t, err)
			var usage *dto.Usage
			var failure *types.NewAPIError
			if tc.header {
				require.Equal(t, http.StatusBadRequest, resp.StatusCode)
				failure = service.RelayErrorHandler(c.Request.Context(), resp, false)
			} else {
				require.Equal(t, http.StatusOK, resp.StatusCode)
				usage, failure = handle(c, info, resp)
			}
			var stored model.User
			require.NoError(t, db.First(&stored, user.Id).Error)
			var decisions []model.CodexPolicyDecision
			require.NoError(t, db.Where("user_id = ?", user.Id).Find(&decisions).Error)
			if tc.invalid {
				assert.Empty(t, decisions)
				assert.Equal(t, common.UserStatusEnabled, stored.Status)
				assert.Zero(t, stored.FirstCYBAt)
				return
			}
			require.Len(t, decisions, 1)
			assert.Equal(t, info.ChannelId, decisions[0].ChannelID)
			assert.Equal(t, !tc.admin, decisions[0].StrikeCounted)
			var actions []model.CodexPolicyRestrictionEvent
			require.NoError(t, db.Where("user_id = ?", user.Id).Find(&actions).Error)
			if tc.admin {
				assert.Empty(t, actions)
				assert.Equal(t, common.UserStatusEnabled, stored.Status)
				assert.Zero(t, stored.FirstCYBAt)
			} else if tc.belowThreshold {
				assert.Empty(t, actions)
				assert.Equal(t, common.UserStatusEnabled, stored.Status)
				assert.NotZero(t, stored.FirstCYBAt)
			} else {
				require.Len(t, actions, 2)
				assert.ElementsMatch(t, []string{"disable_account", "block_device"}, []string{actions[0].Action, actions[1].Action})
				assert.Equal(t, common.UserStatusDisabled, stored.Status)
				assert.NotZero(t, stored.FirstCYBAt)
				assert.Greater(t, stored.AuthVersion, user.AuthVersion)
			}
			require.Nil(t, usage)
			require.NotNil(t, failure)
			assert.True(t, types.IsSkipRetryError(failure))
			assert.Equal(t, http.StatusBadRequest, failure.StatusCode)
			if tc.header {
				assert.Equal(t, types.ErrorCode("request_policy_violation"), failure.GetErrorCode())
				return
			}
			if tc.buffered {
				assert.Empty(t, rec.Body.String())
				assert.Equal(t, types.ErrorCode("cyber_policy"), failure.GetErrorCode())
				return
			}
			require.NoError(t, helper.WriteCommittedStreamError(c, info.RelayFormat, failure))
			assert.Contains(t, rec.Body.String(), "partial")
			assert.Equal(t, 1, strings.Count(rec.Body.String(), "cyber_policy"))
			assert.NotContains(t, rec.Body.String(), "[DONE]")
			assert.NotContains(t, rec.Body.String(), "codex2api_policy")
			assert.NotContains(t, rec.Body.String(), signature)
		})
	}
}

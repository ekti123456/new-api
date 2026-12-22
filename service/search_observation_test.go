package service

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestInternalSearchCountersCannotChangeWallet(t *testing.T) {
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	for index, o := range []*relaycommon.InternalSearchUsage{nil, {}, {Input: 50000, Cached: 42000, Output: 330}} {
		t.Run([]string{"no receipt", "observed zero", "observed cache"}[index], func(t *testing.T) {
			truncate(t)
			const initial = 1000000
			seedUser(t, 1, initial)
			seedChannel(t, 1)
			seedToken(t, 1, 1, "search-observation", initial)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/alpha/search", nil)
			c.Set(common.RequestIdKey, "search-observation")
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 1}, UserId: 1, TokenId: 1, TokenKey: "search-observation", OriginModelName: "test-search-preview", StartTime: time.Now(), ForcePreConsume: true, RelayMode: relayconstant.RelayModeAlphaSearch, SearchObservation: o, StreamStatus: relaycommon.NewStreamStatus()}
			info.UserSetting.BillingPreference = "wallet_only"
			info.PriceData.GroupRatioInfo.GroupRatio = 1
			info.PriceData.ModelRatio = 1
			info.ResponsesUsageInfo = &relaycommon.ResponsesUsageInfo{BuiltInTools: map[string]*relaycommon.BuildInToolInfo{dto.BuildInToolWebSearchPreview: {ToolName: dto.BuildInToolWebSearchPreview, CallCount: 1}}}
			require.Nil(t, PreConsumeBilling(c, 5000, info))
			PostTextConsumeQuota(c, info, &dto.Usage{}, nil)
			price := operation_setting.GetToolPriceForModel(dto.BuildInToolWebSearchPreview, info.OriginModelName)
			want := common.QuotaRound(price * common.QuotaPerUnit / 1000)
			require.Positive(t, want)
			require.Equal(t, initial-want, getUserQuota(t, 1))
			require.Equal(t, initial-want, getTokenRemainQuota(t, 1))
			require.EqualValues(t, 1, countLogs(t))
			l := getLastLog(t)
			require.Zero(t, l.PromptTokens)
			require.Zero(t, l.CompletionTokens)
			require.Equal(t, want, l.Quota)
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(l.Other, &other))
			require.Equal(t, true, other["cache_usage_unavailable"])
			require.Equal(t, true, other["cache_usage_per_call"])
			admin := other["admin_info"].(map[string]any)
			if o == nil {
				require.NotContains(t, admin, "internal_search_usage")
			} else {
				observation := admin["internal_search_usage"].(map[string]any)
				require.EqualValues(t, o.Cached, observation["cached_tokens"])
			}
			require.NotContains(t, other, "internal_search_usage")
			t.Logf("observed=%v wallet=%d token=%d billed_input=%d billed_output=%d", o, initial-getUserQuota(t, 1), initial-getTokenRemainQuota(t, 1), l.PromptTokens, l.CompletionTokens)
		})
	}
}

func TestCacheReceiptPresenceAndIndependentCompaction(t *testing.T) {
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	for _, tc := range []struct {
		name, tail                        string
		compact, unknown, ordinaryCompact bool
	}{
		{"explicit miss", `,"input_tokens_details":{"cached_tokens":0}`, false, false, false},
		{"omitted read", "", false, true, false},
		{"independent compaction", `,"input_tokens_details":{"cached_tokens":12}`, true, false, false},
		{"compaction on ordinary Responses", `,"input_tokens_details":{"cached_tokens":12}`, false, false, true},
		{"regular follow-up with a checkpoint", `,"input_tokens_details":{"cached_tokens":12}`, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			const initial = 1000000
			seedUser(t, 1, initial)
			seedChannel(t, 1)
			seedToken(t, 1, 1, "read-presence", initial)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
			c.Set(common.RequestIdKey, "cache-presence")
			info := &relaycommon.RelayInfo{ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 1}, UserId: 1, TokenId: 1, TokenKey: "read-presence", OriginModelName: "gpt-test", StartTime: time.Now(), ForcePreConsume: true, RelayMode: relayconstant.RelayModeResponses, StreamStatus: relaycommon.NewStreamStatus()}
			info.UserSetting.BillingPreference = "wallet_only"
			info.PriceData.GroupRatioInfo.GroupRatio = 1
			info.PriceData.ModelRatio = 1
			info.PriceData.CompletionRatio = 1
			info.PriceData.CacheRatio = 1
			if tc.compact {
				info.RelayMode = relayconstant.RelayModeResponsesCompact
			}
			info.CodexCacheCompaction = tc.ordinaryCompact
			raw := `{"type":"response.completed","response":{"id":"a","status":"completed","usage":{"input_tokens":20,"output_tokens":3` + tc.tail + `}}}`
			var event dto.ResponsesStreamResponse
			require.NoError(t, common.UnmarshalJsonStr(raw, &event))
			a := NewResponsesUsageAccumulator(info)
			a.Observe(&event, []byte(raw))
			require.Nil(t, PreConsumeBilling(c, 5000, info))
			PostTextConsumeQuota(c, info, a.Finish(), nil)
			l := getLastLog(t)
			require.Equal(t, 23, l.Quota)
			require.Equal(t, initial-23, getUserQuota(t, 1))
			require.Equal(t, initial-23, getTokenRemainQuota(t, 1))
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(l.Other, &other))
			require.Equal(t, tc.unknown, other["cache_usage_unavailable"] == true)
			require.Equal(t, tc.compact || tc.ordinaryCompact, other["cache_usage_compact"] == true)
			if tc.compact || tc.ordinaryCompact {
				require.EqualValues(t, 12, other["cache_tokens"])
				require.Equal(t, 20, l.PromptTokens)
				require.Equal(t, 3, l.CompletionTokens)
			}
		})
	}
}

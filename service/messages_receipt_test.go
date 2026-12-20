package service

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/pkg/billingexpr"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessagesReceiptBillingAndCacheMetrics(t *testing.T) {
	t.Setenv("LOG_SQL_DSN", "")
	require.NoError(t, model.InitLogDB())
	const initial = 2000000
	const expression = `(len>272000 ? tier("long", p*4+c*20+cr*0.4+cc*8) : tier("base", p*2+c*10+cr*0.2+cc*4)) * (param("service_tier") == "priority" ? 2 : 1)`
	for _, tc := range []struct {
		name                                    string
		extra, want                             int
		snapshot, priority, plain, subscription bool
	}{
		{name: "Chat at boundary", want: 57100},
		{name: "snapshot overrides Messages", snapshot: true, want: 57100},
		{name: "actual length crosses boundary", extra: 1, want: 114202},
		{name: "priority from request", priority: true, want: 114200},
		{name: "expression without cache terms", plain: true, want: 272100},
		{name: "subscription pays actual usage", subscription: true, want: 57100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			truncate(t)
			seedUser(t, 1, initial)
			seedToken(t, 1, 1, "messages-test", initial)
			seedChannel(t, 1)
			expr := expression
			if tc.plain {
				expr = flatExpr
			}
			info := makeRelayInfo(expr, 1, 270000, 0)
			info.ChannelMeta = &relaycommon.ChannelMeta{ChannelId: 1, ChannelType: constant.ChannelTypeOpenAI}
			info.UserId, info.TokenId, info.TokenKey = 1, 1, "messages-test"
			info.UserSetting.BillingPreference = "wallet_only"
			info.ForcePreConsume = true
			info.StartTime, info.OriginModelName = time.Now(), "test-usage"
			info.PriceData.GroupRatioInfo.GroupRatio = 1
			info.PriceData.ModelRatio = 1
			info.RelayFormat = types.RelayFormatClaude
			info.InitRequestConversionChain()
			info.FinalRequestRelayFormat = types.RelayFormatOpenAI
			info.StreamStatus = relaycommon.NewStreamStatus()
			if tc.priority {
				info.BillingRequestInput = &billingexpr.RequestInput{Body: []byte(`{"service_tier":"priority"}`)}
			}
			ctx := buildChannelAffinityStatsContextForTest(t.Name(), "test", "example")
			ctx.Request = httptest.NewRequest("POST", "/v1/messages", nil)
			reserve := info.FinalPreConsumedQuota
			require.Positive(t, reserve)
			if tc.subscription {
				seedSubscription(t, 1, 1, initial, int64(reserve))
				require.NoError(t, model.DecreaseTokenQuota(1, "messages-test", reserve))
				session := &BillingSession{relayInfo: info, preConsumedQuota: reserve, tokenConsumed: reserve,
					funding: &SubscriptionFunding{userId: 1, subscriptionId: 1, preConsumed: int64(reserve), AmountTotal: initial, AmountUsedAfter: int64(reserve)}}
				session.syncRelayInfo()
				info.Billing = session
			} else {
				require.Nil(t, PreConsumeBilling(ctx, reserve, info))
				require.Equal(t, initial-reserve, getUserQuota(t, 1))
			}
			in := 272000 + tc.extra
			usage := &dto.Usage{PromptTokens: in, CompletionTokens: 20, TotalTokens: in + 20,
				PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 240000, CacheWriteTokens: 1000}}
			if tc.snapshot {
				info.FinalRequestRelayFormat = types.RelayFormatClaude
				usage = &dto.Usage{PromptTokens: 31000, UsageSemantic: dto.BillingUsageSemanticAnthropic, BillingUsage: dto.NewOpenAIChatBillingUsage(usage)}
			}
			PostTextConsumeQuota(ctx, info, usage, nil)
			require.EqualValues(t, 1, countLogs(t))
			log := getLastLog(t)
			require.NotNil(t, log)
			assert.Equal(t, tc.want, log.Quota)
			assert.Equal(t, in, log.PromptTokens)
			assert.Equal(t, initial-tc.want, getTokenRemainQuota(t, 1))
			if tc.subscription {
				assert.EqualValues(t, tc.want, getSubscriptionUsed(t, 1))
				assert.Equal(t, initial, getUserQuota(t, 1))
			} else {
				assert.Equal(t, initial-tc.want, getUserQuota(t, 1))
			}
			var other map[string]any
			require.NoError(t, common.UnmarshalJsonStr(log.Other, &other))
			assert.Equal(t, float64(240000), other["cache_tokens"])
			assert.NotEqual(t, "anthropic", other["usage_semantic"])
			stats := GetChannelAffinityUsageCacheStats(t.Name(), "test", "example")
			assert.Equal(t, "cached_over_prompt", stats.CachedTokenRateMode)
			assert.EqualValues(t, in, stats.PromptTokens)
			assert.EqualValues(t, 240000, stats.CachedTokens)
		})
	}
}

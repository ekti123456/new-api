package service

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	perfmetrics "github.com/QuantumNous/new-api/pkg/perf_metrics"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestResponsesCacheUsageAcrossReports(t *testing.T) {
	truncate(t)
	const userID, channelID = 315, 45
	const name = "responses-cache-test"
	const group = "cache-test"
	require.NoError(t, model.DB.AutoMigrate(&model.QuotaData{}, &model.PerfMetric{}))
	beforeExport, beforeQuota := common.DataExportEnabled, model.CacheQuotaData
	common.DataExportEnabled = true
	model.CacheQuotaData = make(map[string]*model.QuotaData)
	t.Cleanup(func() {
		common.DataExportEnabled, model.CacheQuotaData = beforeExport, beforeQuota
		model.DB.Where("user_id = ?", userID).Delete(&model.QuotaData{})
	})
	seedUser(t, userID, 1_000_000)
	seedChannel(t, channelID)
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	ctx.Set("username", "viewer")
	common.SetContextKey(ctx, constant.ContextKeyLocalCountTokens, true) // an unused estimate must not mask native usage
	info := makeRelayInfo(`tier("base", p * 2 + c * 10 + cr * 0.2)`, 1, 190484, 206)
	info.OriginModelName = name
	info.UsingGroup = group
	info.RelayFormat = types.RelayFormatOpenAIResponses
	info.ChannelMeta = &relaycommon.ChannelMeta{ChannelId: channelID}
	info.UserId = userID
	info.UserSetting.BillingPreference = "wallet_only"
	info.IsPlayground = true
	info.ForcePreConsume = true
	info.StartTime = time.Now()
	require.Nil(t, PreConsumeBilling(ctx, info.FinalPreConsumedQuota, info))
	native := dto.NewOpenAIResponsesBillingUsage(&dto.Usage{
		InputTokens: 190484, OutputTokens: 206, TotalTokens: 190690,
		InputTokensDetails: &dto.InputTokenDetails{CachedTokens: 190348},
	})
	PostTextConsumeQuota(ctx, info, &dto.Usage{PromptTokens: 1, BillingUsage: native}, nil)
	log := getLastLog(t)
	require.NotNil(t, log)
	require.Equal(t, 190484, log.PromptTokens)
	require.Equal(t, 206, log.CompletionTokens)
	require.Contains(t, log.Other, `"cache_tokens":190348`)

	model.SaveQuotaDataCache()
	rows, err := model.GetQuotaDataByUserId(userID, log.CreatedAt-3600, log.CreatedAt)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, model.CacheUsage{CacheInputTokens: 190484, CacheReadTokens: 190348}, rows[0].CacheUsage)
	require.Equal(t, 190690, rows[0].TokenUsed)

	// Perf samples are recorded asynchronously after settlement.
	require.Eventually(t, func() bool {
		result, err := perfmetrics.QuerySummaryAll(24, []string{group})
		return err == nil && len(result.Models) == 1 && result.Models[0].ModelName == name &&
			result.Models[0].CacheHitRate != nil && *result.Models[0].CacheHitRate == 99.93
	}, 3*time.Second, 10*time.Millisecond)
}

package model

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInputCacheUsage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prompt int
		other  map[string]any
		input  int64
		read   int64
		rate   float64
	}{
		{"openai", 190484, map[string]any{"cache_tokens": 190348}, 190484, 190348, 99.93},
		{"measured miss", 300, map[string]any{"cache_tokens": 0}, 300, 0, 0},
		{"claude separate read and writes", 20, map[string]any{"usage_semantic": "anthropic", "cache_tokens": 60, "cache_write_tokens": 20, "cache_creation_tokens": 20, "cache_creation_tokens_5m": 8, "cache_creation_tokens_1h": 12}, 100, 60, 60},
		{"split writes only", 0, map[string]any{"claude": true, "cache_tokens": 800, "cache_creation_tokens_5m": 120, "cache_creation_tokens_1h": 80}, 1000, 800, 80},
		{"explicit total takes precedence", 200, map[string]any{"input_tokens_total": 1000, "cache_tokens": 900, "claude": true}, 1000, 900, 90},
		{"openai snapshot over claude wire", 100, map[string]any{"cache_tokens": 80, "claude": true, "usage_semantic": "openai"}, 100, 80, 80},
		{"cached only", 0, map[string]any{"cache_tokens": 50, "usage_semantic": "anthropic"}, 50, 50, 100},
		{"omitted cache read", 18308, nil, 18308, 0, 0},
		{"invalid cache read", 100, map[string]any{"cache_tokens": "bad"}, 0, 0, 0},
		{"empty", 0, map[string]any{"cache_tokens": 0}, 0, 0, 0},
		{"invalid", 10, map[string]any{"cache_tokens": 12}, 0, 0, 0},
		{"negative reads", 10, map[string]any{"cache_tokens": -1}, 0, 0, 0},
		{"explicit compaction", 10, map[string]any{"cache_tokens": 4, "cache_usage_compact": true}, 0, 0, 0},
		{"per call search", 10, map[string]any{"cache_tokens": 4, "cache_usage_per_call": true}, 0, 0, 0},
		{"pending", 10, map[string]any{"cache_tokens": 4, "usage_pending_review": true}, 0, 0, 0},
		{"estimated", 10, map[string]any{"cache_tokens": 0, "cache_usage_unavailable": true}, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := (RecordConsumeLogParams{PromptTokens: tc.prompt, CompletionTokens: 206, Other: tc.other}).inputCacheUsage()
			assert.Equal(t, CacheUsage{CacheInputTokens: tc.input, CacheReadTokens: tc.read}, got)
			if tc.input == 0 {
				assert.Nil(t, got.HitRate())
			} else {
				require.NotNil(t, got.HitRate())
				assert.Equal(t, tc.rate, *got.HitRate())
			}
		})
	}
}

func TestCacheUsageWithConsumptionLogsDisabled(t *testing.T) {
	before := common.LogConsumeEnabled
	common.LogConsumeEnabled = false
	t.Cleanup(func() { common.LogConsumeEnabled = before })
	got := RecordConsumeLog(nil, 123, RecordConsumeLogParams{PromptTokens: 100, Other: map[string]any{"cache_tokens": 20}})
	assert.Equal(t, CacheUsage{CacheInputTokens: 100, CacheReadTokens: 20}, got)
}

func TestQuotaCacheUsageByUserAndTime(t *testing.T) {
	truncateTables(t)
	before := CacheQuotaData
	CacheQuotaData = make(map[string]*QuotaData)
	t.Cleanup(func() { CacheQuotaData = before })
	const at int64 = 1800000000
	first := QuotaDataLogParams{UserID: 41, Username: "reader", ModelName: "sample", CreatedAt: at + 1, TokenUsed: 310, CacheUsage: CacheUsage{CacheInputTokens: 100, CacheReadTokens: 100}}
	LogQuotaData(first)
	first.CacheUsage = CacheUsage{CacheInputTokens: 400}
	LogQuotaData(first)
	SaveQuotaDataCache()
	first.CacheUsage = CacheUsage{CacheInputTokens: 500}
	LogQuotaData(first)
	other := first
	other.UserID, other.Username = 42, "other"
	other.CacheUsage = CacheUsage{CacheInputTokens: 2000, CacheReadTokens: 1700}
	LogQuotaData(other)
	first.CreatedAt += 3600
	LogQuotaData(first)
	SaveQuotaDataCache()

	mine, err := GetQuotaDataByUserId(41, at, at+3599)
	require.NoError(t, err)
	require.Len(t, mine, 1)
	assert.Equal(t, 3, mine[0].Count)
	assert.EqualValues(t, 3, mine[0].CacheSampleRequests)
	assert.EqualValues(t, 1, mine[0].CacheHitRequests)
	assert.Equal(t, 930, mine[0].TokenUsed)
	assert.Equal(t, CacheUsage{CacheInputTokens: 1000, CacheReadTokens: 100}, mine[0].CacheUsage)
	byName, err := GetAllQuotaDates(at, at+3599, "reader")
	require.NoError(t, err)
	assert.Equal(t, mine, byName)
	all, err := GetAllQuotaDates(at, at+3599, "")
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.EqualValues(t, 4, all[0].CacheSampleRequests)
	assert.EqualValues(t, 2, all[0].CacheHitRequests)
	assert.Equal(t, CacheUsage{CacheInputTokens: 3000, CacheReadTokens: 1800}, all[0].CacheUsage)
	grouped, err := GetQuotaDataGroupByUser(at, at+3599)
	require.NoError(t, err)
	require.Len(t, grouped, 2)
	for _, row := range grouped {
		if row.Username == "reader" {
			assert.Equal(t, mine[0].CacheUsage, row.CacheUsage)
		} else {
			assert.Equal(t, other.CacheUsage, row.CacheUsage)
		}
	}
}

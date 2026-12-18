package perfmetrics

import (
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/model"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestPricingCacheUsage(t *testing.T) {
	database, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := database.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	before := model.DB
	model.DB = database
	t.Cleanup(func() { model.DB = before; require.NoError(t, sqlDB.Close()) })
	require.NoError(t, database.AutoMigrate(&model.PerfMetric{}))

	const name = "cache-model"
	now := bucketStart(time.Now().Unix())
	prev := now - 3600
	seed := func(modelName, group string, ts, input, reads int64) {
		t.Helper()
		require.NoError(t, model.UpsertPerfMetric(&model.PerfMetric{
			ModelName: modelName, Group: group, BucketTs: ts, RequestCount: 1, SuccessCount: 1,
			CacheUsage: model.CacheUsage{CacheInputTokens: input, CacheReadTokens: reads},
		}))
	}
	seed(name, "a", prev-3600, 0, 0) // missing historical sample
	seed(name, "a", prev, 50, 50)
	seed(name, "a", prev, 50, 50) // same bucket on another node
	seed(name, "b", prev, 900, 0)
	seed(name, "disabled", prev, 10000, 10000)
	seed(name, "a", now-25*3600, 10000, 10000)
	seed("another-model", "a", prev, 100, 0)

	key := bucketKey{model: name, group: "b", bucketTs: now}
	bucket := &atomicBucket{}
	bucket.add(Sample{Success: true, Cache: model.CacheUsage{CacheInputTokens: 1000, CacheReadTokens: 900}})
	bucket.add(Sample{Success: false, Cache: model.CacheUsage{CacheInputTokens: 2000, CacheReadTokens: 1000}})
	hotBuckets.Store(key, bucket)
	t.Cleanup(func() { hotBuckets.Delete(key) })
	result, err := Query(QueryParams{Model: name, Hours: 24})
	require.NoError(t, err)
	require.Len(t, result.Groups, 3)
	assert.Equal(t, "a", result.Groups[0].Group)
	assert.Equal(t, "b", result.Groups[1].Group)
	assert.Equal(t, "disabled", result.Groups[2].Group)
	result.Groups = result.Groups[:2]
	result.CacheHitRate, result.CacheSeries = AggregateCache(result.Groups)
	require.Len(t, result.CacheSeries, 3)
	assert.Nil(t, result.CacheSeries[0].CacheHitRate)
	assert.Equal(t, prev, result.CacheSeries[1].Ts)
	assert.Equal(t, 10.0, requireRate(t, result.CacheSeries[1].CacheHitRate))
	assert.Equal(t, 90.0, requireRate(t, result.CacheSeries[2].CacheHitRate))
	assert.Equal(t, 100.0, requireRate(t, result.Groups[0].CacheHitRate))
	assert.Equal(t, 47.37, requireRate(t, result.Groups[1].CacheHitRate))
	assert.Equal(t, 50.0, requireRate(t, result.CacheHitRate))

	summary, err := QuerySummaryAll(24, []string{"a", "b"})
	require.NoError(t, err)
	require.Len(t, summary.Models, 2)
	assert.Equal(t, name, summary.Models[0].ModelName)
	assert.Equal(t, result.CacheHitRate, summary.Models[0].CacheHitRate)
	assert.Equal(t, 0.0, requireRate(t, summary.Models[1].CacheHitRate))
	oneGroup, err := Query(QueryParams{Model: name, Group: "a", Hours: 24})
	require.NoError(t, err)
	require.Len(t, oneGroup.Groups, 1)
	assert.Equal(t, 100.0, requireRate(t, oneGroup.Groups[0].CacheHitRate))
	onlyA, err := QuerySummaryAll(24, []string{"a"})
	require.NoError(t, err)
	require.Len(t, onlyA.Models, 2)
	assert.Equal(t, 100.0, requireRate(t, onlyA.Models[0].CacheHitRate))
	// The card shows the latest 24 real samples without changing totals.
	for i := int64(0); i < 26; i++ {
		seed("history", "card", now-i*60, 100, 80)
	}
	history, err := QuerySummaryAll(24, []string{"card"})
	require.NoError(t, err)
	require.Len(t, history.Models, 1)
	assert.Len(t, history.Models[0].RecentSuccessRates, 24)
	assert.EqualValues(t, 26, history.Models[0].RequestCount)
	assert.Equal(t, 80.0, requireRate(t, history.Models[0].CacheHitRate))
	assert.Len(t, summary.Models[1].RecentSuccessRates, 1)
	for _, payload := range []any{summary, result} {
		public, err := common.Marshal(payload)
		require.NoError(t, err)
		assert.Contains(t, string(public), "cache_hit_rate")
		assert.NotContains(t, string(public), "cache_read_tokens")
		assert.NotContains(t, string(public), "cache_input_tokens")
	}
}

func requireRate(t *testing.T, rate *float64) float64 {
	t.Helper()
	require.NotNil(t, rate)
	return *rate
}

func TestCacheUsageDrainAndRestore(t *testing.T) {
	var bucket atomicBucket
	usage := model.CacheUsage{CacheInputTokens: 190484, CacheReadTokens: 190348}
	bucket.add(Sample{Success: true, Cache: usage})
	before := bucket.snapshot()
	drained := bucket.drain()
	assert.Equal(t, usage, drained.cache)
	assert.Zero(t, bucket.snapshot())
	bucket.addCounters(drained)
	assert.Equal(t, before, bucket.snapshot())
	assert.Equal(t, usage, redisCounters(map[string]string{"cache_in": "190484", "cache_read": "190348"}).cache)
	assert.Nil(t, redisCounters(nil).cache.HitRate())
}

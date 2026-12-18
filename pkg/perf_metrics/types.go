package perfmetrics

import (
	"sync/atomic"

	"github.com/QuantumNous/new-api/model"
)

type Store interface {
	Record(sample Sample)
	Query(params QueryParams) (QueryResult, error)
}

type Sample struct {
	Cache        model.CacheUsage
	Model        string
	Group        string
	LatencyMs    int64
	TtftMs       int64
	HasTtft      bool
	Success      bool
	UserError    bool
	OutputTokens int64
	GenerationMs int64
	User         *UserMetricIdentity
}

type UserMetricIdentity struct {
	UserID    int
	Username  string
	IP        string
	AccessURL string
}

type UserAnomalyItem struct {
	UserID                  int     `json:"user_id"`
	Username                string  `json:"username"`
	Email                   string  `json:"email,omitempty"`
	Group                   string  `json:"group"`
	RequestCount            int64   `json:"request_count"`
	ErrorCount              int64   `json:"error_count"`
	ErrorRate               float64 `json:"error_rate"`
	TtftCount               int64   `json:"ttft_count"`
	AvgTtftMs               float64 `json:"avg_ttft_ms"`
	GroupAvgTtftMs          float64 `json:"group_avg_ttft_ms"`
	AboveGroupAvgCount      int64   `json:"above_group_avg_count"`
	AboveGroupAvgPercentage float64 `json:"above_group_avg_percentage"`
	TtftAnomaly             bool    `json:"ttft_anomaly"`
	ErrorAnomaly            bool    `json:"error_anomaly"`
	IP                      string  `json:"ip"`
	AccessURL               string  `json:"access_url"`
	LastSeenAt              int64   `json:"last_seen_at"`
}

type UserAnomalyResult struct {
	WindowSeconds             int64             `json:"window_seconds"`
	MinRequests               int               `json:"min_requests"`
	ErrorRateThreshold        float64           `json:"error_rate_threshold"`
	TtftAboveAverageThreshold float64           `json:"ttft_above_average_threshold"`
	TtftOverAveragePercent    float64           `json:"ttft_over_average_percent"`
	MonitoredGroups           []string          `json:"monitored_groups"`
	Total                     int               `json:"total"`
	Page                      int               `json:"page"`
	PageSize                  int               `json:"page_size"`
	APIInfoSummary            string            `json:"api_info_summary"`
	Items                     []UserAnomalyItem `json:"items"`
}

type QueryParams struct {
	Model string
	Group string
	Hours int
}

type BucketPoint struct {
	cache        model.CacheUsage
	CacheHitRate *float64 `json:"cache_hit_rate"`
	Ts           int64    `json:"ts"`
	AvgTtftMs    int64    `json:"avg_ttft_ms"`
	AvgLatencyMs int64    `json:"avg_latency_ms"`
	SuccessRate  float64  `json:"success_rate"`
	AvgTps       float64  `json:"avg_tps"`
}

type GroupResult struct {
	CacheHitRate *float64      `json:"cache_hit_rate"`
	Group        string        `json:"group"`
	AvgTtftMs    int64         `json:"avg_ttft_ms"`
	AvgLatencyMs int64         `json:"avg_latency_ms"`
	SuccessRate  float64       `json:"success_rate"`
	AvgTps       float64       `json:"avg_tps"`
	Series       []BucketPoint `json:"series"`
}

type CacheRatePoint struct {
	Ts           int64    `json:"ts"`
	CacheHitRate *float64 `json:"cache_hit_rate"`
}

type QueryResult struct {
	CacheHitRate *float64         `json:"cache_hit_rate"`
	CacheSeries  []CacheRatePoint `json:"cache_series"`
	ModelName    string           `json:"model_name"`
	SeriesSchema string           `json:"series_schema"`
	Groups       []GroupResult    `json:"groups"`
}

type ModelSummary struct {
	CacheHitRate       *float64  `json:"cache_hit_rate"`
	ModelName          string    `json:"model_name"`
	AvgLatencyMs       int64     `json:"avg_latency_ms"`
	SuccessRate        float64   `json:"success_rate"`
	AvgTps             float64   `json:"avg_tps"`
	RecentSuccessRates []float64 `json:"recent_success_rates,omitempty"`
	RequestCount       int64     `json:"-"`
}

type SummaryAllResult struct {
	Models []ModelSummary `json:"models"`
}

type bucketKey struct {
	model    string
	group    string
	bucketTs int64
}

type counters struct {
	cache          model.CacheUsage
	requestCount   int64
	successCount   int64
	totalLatencyMs int64
	ttftSumMs      int64
	ttftCount      int64
	outputTokens   int64
	generationMs   int64
}

type atomicBucket struct {
	cacheInputTokens atomic.Int64
	cacheReadTokens  atomic.Int64
	requestCount     atomic.Int64
	successCount     atomic.Int64
	totalLatencyMs   atomic.Int64
	ttftSumMs        atomic.Int64
	ttftCount        atomic.Int64
	outputTokens     atomic.Int64
	generationMs     atomic.Int64
}

func (b *atomicBucket) add(sample Sample) {
	b.requestCount.Add(1)
	if sample.Success {
		b.successCount.Add(1)
		b.cacheInputTokens.Add(sample.Cache.CacheInputTokens)
		b.cacheReadTokens.Add(sample.Cache.CacheReadTokens)
	}
	if sample.LatencyMs > 0 {
		b.totalLatencyMs.Add(sample.LatencyMs)
	}
	if sample.HasTtft && sample.TtftMs >= 0 {
		b.ttftSumMs.Add(sample.TtftMs)
		b.ttftCount.Add(1)
	}
	if sample.OutputTokens > 0 && sample.GenerationMs > 0 {
		b.outputTokens.Add(sample.OutputTokens)
		b.generationMs.Add(sample.GenerationMs)
	}
}

func (b *atomicBucket) snapshot() counters {
	return counters{
		cache:          model.CacheUsage{CacheInputTokens: b.cacheInputTokens.Load(), CacheReadTokens: b.cacheReadTokens.Load()},
		requestCount:   b.requestCount.Load(),
		successCount:   b.successCount.Load(),
		totalLatencyMs: b.totalLatencyMs.Load(),
		ttftSumMs:      b.ttftSumMs.Load(),
		ttftCount:      b.ttftCount.Load(),
		outputTokens:   b.outputTokens.Load(),
		generationMs:   b.generationMs.Load(),
	}
}

func (b *atomicBucket) drain() counters {
	return counters{
		cache:          model.CacheUsage{CacheInputTokens: b.cacheInputTokens.Swap(0), CacheReadTokens: b.cacheReadTokens.Swap(0)},
		requestCount:   b.requestCount.Swap(0),
		successCount:   b.successCount.Swap(0),
		totalLatencyMs: b.totalLatencyMs.Swap(0),
		ttftSumMs:      b.ttftSumMs.Swap(0),
		ttftCount:      b.ttftCount.Swap(0),
		outputTokens:   b.outputTokens.Swap(0),
		generationMs:   b.generationMs.Swap(0),
	}
}

func (b *atomicBucket) addCounters(c counters) {
	b.cacheInputTokens.Add(c.cache.CacheInputTokens)
	b.cacheReadTokens.Add(c.cache.CacheReadTokens)
	if c.requestCount != 0 {
		b.requestCount.Add(c.requestCount)
	}
	if c.successCount != 0 {
		b.successCount.Add(c.successCount)
	}
	if c.totalLatencyMs != 0 {
		b.totalLatencyMs.Add(c.totalLatencyMs)
	}
	if c.ttftSumMs != 0 {
		b.ttftSumMs.Add(c.ttftSumMs)
	}
	if c.ttftCount != 0 {
		b.ttftCount.Add(c.ttftCount)
	}
	if c.outputTokens != 0 {
		b.outputTokens.Add(c.outputTokens)
	}
	if c.generationMs != 0 {
		b.generationMs.Add(c.generationMs)
	}
}

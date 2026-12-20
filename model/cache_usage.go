package model

import "math"

// CacheUsage counts input tokens, not requests. Zero input means there was no
// usable measurement. A measured miss has positive input and zero reads.
type CacheUsage struct {
	CacheInputTokens int64 `json:"cache_input_tokens" gorm:"type:bigint;not null;default:0"`
	CacheReadTokens  int64 `json:"cache_read_tokens" gorm:"type:bigint;not null;default:0"`
}

func (usage *CacheUsage) Add(other CacheUsage) {
	usage.CacheInputTokens += other.CacheInputTokens
	usage.CacheReadTokens += other.CacheReadTokens
}

func (usage CacheUsage) HitRate() *float64 {
	if usage.CacheInputTokens <= 0 || usage.CacheReadTokens < 0 || usage.CacheReadTokens > usage.CacheInputTokens {
		return nil
	}
	rate := math.Round(10000*float64(usage.CacheReadTokens)/float64(usage.CacheInputTokens)) / 100
	return &rate
}

// Consumption metadata is populated by the service before serialization.
// OpenAI includes the cache in prompt_tokens. Anthropic reports uncached
// input, reads and writes separately. Never add a write to the numerator.
func (p RecordConsumeLogParams) inputCacheUsage() CacheUsage {
	other := p.Other
	// Providers may omit zero counters. A valid input with no reads is a miss.
	read, ok := other["cache_tokens"].(int)
	if (!ok && other["cache_tokens"] != nil) || read < 0 || p.PromptTokens < 0 || other["usage_pending_review"] == true || other["cache_usage_unavailable"] == true || other["cache_usage_per_call"] == true || other["cache_usage_compact"] == true {
		return CacheUsage{}
	}
	input := int64(p.PromptTokens)
	if normalized, _ := other["input_tokens_total"].(int); normalized > 0 {
		input = int64(normalized)
	} else if other["usage_semantic"] == "anthropic" || (other["usage_semantic"] == nil && other["claude"] == true) {
		write, _ := other["cache_write_tokens"].(int)
		total, _ := other["cache_creation_tokens"].(int)
		short, _ := other["cache_creation_tokens_5m"].(int)
		long, _ := other["cache_creation_tokens_1h"].(int)
		input += int64(read) + int64(max(0, write, total, short+long))
	}
	if input <= 0 || int64(read) > input {
		return CacheUsage{}
	}
	return CacheUsage{CacheInputTokens: input, CacheReadTokens: int64(read)}
}

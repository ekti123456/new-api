package service

import (
	"math"
	"strconv"
	"strings"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/tidwall/gjson"
)

// A receipt must establish its token counts without relying on zero-valued
// fields supplied by the Go decoder. Also check any provider-specific alias
// against the decoded value before it can override the billing snapshot.
func receiptCount(field gjson.Result, n int) bool {
	return n >= 0 && field.Type == gjson.Number && field.Raw == strconv.Itoa(n)
}

func receiptAliases(raw gjson.Result, a, b string, x, y int) (int, bool) {
	first, second := raw.Get(a), raw.Get(b)
	if first.Exists() {
		if !receiptCount(first, x) || second.Exists() && (!receiptCount(second, y) || x != y) {
			return 0, false
		}
		return x, true
	}
	return y, receiptCount(second, y)
}

// Only Gemini's original, unestimated counters can corroborate a placeholder
// in the other protocol's aliases. The caller checks the canonical fields.
func matchesGeminiBillingSnapshot(raw gjson.Result, u *dto.Usage, input, output, cached int) bool {
	b := u.BillingUsage
	if b == nil || b.Source != dto.BillingUsageSourceGeminiChat || b.Semantic != dto.BillingUsageSemanticGemini ||
		b.Estimated || b.OpenAIUsage != nil || b.ClaudeUsage != nil {
		return false
	}
	m := b.GeminiUsageMetadata
	if m == nil || m.BillingUsage != nil || m.CachedContentTokenCount != cached ||
		m.TotalTokenCount != input+output || !receiptCount(raw.Get("total_tokens"), m.TotalTokenCount) {
		return false
	}
	// Use differences so two untrusted counters cannot overflow on addition.
	if m.PromptTokenCount < 0 || m.PromptTokenCount > input || m.ToolUsePromptTokenCount != input-m.PromptTokenCount ||
		m.CandidatesTokenCount < 0 || m.CandidatesTokenCount > output || m.ThoughtsTokenCount != output-m.CandidatesTokenCount {
		return false
	}
	meta := raw.Get("billing_usage.gemini_usage_metadata")
	return receiptCount(meta.Get("cachedContentTokenCount"), m.CachedContentTokenCount) &&
		receiptCount(meta.Get("totalTokenCount"), m.TotalTokenCount) &&
		receiptCount(meta.Get("promptTokenCount"), m.PromptTokenCount) &&
		receiptCount(meta.Get("toolUsePromptTokenCount"), m.ToolUsePromptTokenCount) &&
		receiptCount(meta.Get("candidatesTokenCount"), m.CandidatesTokenCount) &&
		receiptCount(meta.Get("thoughtsTokenCount"), m.ThoughtsTokenCount)
}

// Older Gemini Responses bridges emitted an empty Chat cache detail object.
func matchesLegacyGeminiCache(raw gjson.Result, u *dto.Usage, input, output int) bool {
	details := u.InputTokensDetails
	return u.PromptTokensDetails == (dto.InputTokenDetails{}) && details != nil &&
		details.CachedTokens > 0 && details.CacheWriteTokens == 0 && details.CachedCreationTokens == 0 &&
		raw.Get("input_tokens").Exists() && raw.Get("output_tokens").Exists() &&
		raw.Get("input_tokens_details.cached_tokens").Exists() &&
		matchesGeminiBillingSnapshot(raw, u, input, output, details.CachedTokens)
}

// NormalizeChatReceipt also accepts the inverse bridge layout. A Chat
// completion can carry two literal zero Responses aliases on its final
// usage frame. Never apply this exception to a Responses or Compact event.
func NormalizeChatReceipt(raw gjson.Result, u *dto.Usage) bool {
	if u == nil || u.BillingUsage == nil || u.InputTokens != 0 || u.OutputTokens != 0 ||
		!receiptCount(raw.Get("input_tokens"), 0) || !receiptCount(raw.Get("output_tokens"), 0) {
		return NormalizeOpenAIReceipt(raw, u, false)
	}
	if u.PromptTokens == 0 && u.CompletionTokens == 0 {
		return NormalizeOpenAIReceipt(raw, u, false)
	}
	d := u.PromptTokensDetails
	if strings.EqualFold(strings.TrimSpace(u.UsageSource), "estimated") ||
		!receiptCount(raw.Get("prompt_tokens"), u.PromptTokens) || !receiptCount(raw.Get("completion_tokens"), u.CompletionTokens) ||
		u.PromptTokens > math.MaxInt-u.CompletionTokens || u.TotalTokens != u.PromptTokens+u.CompletionTokens ||
		!receiptCount(raw.Get("prompt_tokens_details.cached_tokens"), d.CachedTokens) ||
		d.CacheWriteTokens != 0 || d.CachedCreationTokens != 0 ||
		!matchesGeminiBillingSnapshot(raw, u, u.PromptTokens, u.CompletionTokens, d.CachedTokens) {
		return false
	}
	return normalizeReceiptDetails(raw, u, u.PromptTokens, u.CompletionTokens, false)
}

// NormalizeOpenAIReceipt is shared by Chat and Responses, including WS. Do
// not synthesize missing output on failed responses. Some normal Responses
// receipts prove an omitted zero output by a matching explicit total.
func NormalizeOpenAIReceipt(raw gjson.Result, u *dto.Usage, completedResponses bool) bool {
	if u == nil || !raw.IsObject() || strings.EqualFold(strings.TrimSpace(u.UsageSource), "estimated") || u.BillingUsage != nil && u.BillingUsage.Estimated {
		return false
	}
	input, ok := receiptAliases(raw, "input_tokens", "prompt_tokens", u.InputTokens, u.PromptTokens)
	if !ok {
		return false
	}
	output, ok := receiptAliases(raw, "output_tokens", "completion_tokens", u.OutputTokens, u.CompletionTokens)
	total := raw.Get("total_tokens")
	if !ok {
		if !completedResponses || raw.Get("output_tokens").Exists() || raw.Get("completion_tokens").Exists() || !receiptCount(total, input) || u.TotalTokens != input {
			return false
		}
		output = 0
	}
	if input > math.MaxInt-output || total.Exists() && (!receiptCount(total, u.TotalTokens) || u.TotalTokens != input+output) {
		return false
	}
	return normalizeReceiptDetails(raw, u, input, output, completedResponses)
}

func normalizeReceiptDetails(raw gjson.Result, u *dto.Usage, input, output int, completedResponses bool) bool {
	details := u.PromptTokensDetails
	if u.InputTokensDetails != nil {
		alt := *u.InputTokensDetails
		if !raw.Get("prompt_tokens_details").IsObject() {
			details = alt
		}
		if raw.Get("input_tokens_details.cached_tokens").Exists() {
			details.CachedTokens = alt.CachedTokens
		}
		if raw.Get("input_tokens_details.cache_write_tokens").Exists() {
			details.CacheWriteTokens = alt.CacheWriteTokens
		}
		if raw.Get("input_tokens_details.cached_creation_tokens").Exists() {
			details.CachedCreationTokens = alt.CachedCreationTokens
		}
	}
	if details.CachedTokens == 0 && u.PromptCacheHitTokens > 0 {
		details.CachedTokens = u.PromptCacheHitTokens
	}
	if details.CachedTokens < 0 || details.CachedTokens > input || details.CacheWriteTokens < 0 || details.CachedCreationTokens < 0 || u.PromptCacheHitTokens < 0 {
		return false
	}
	hasRead := raw.Get("prompt_cache_hit_tokens").Exists()
	for _, key := range []string{"input_tokens_details", "prompt_tokens_details"} {
		d := raw.Get(key)
		if !d.Exists() || d.Type == gjson.Null {
			continue
		}
		if !d.IsObject() {
			return false
		}
		if v := d.Get("cached_tokens"); v.Exists() {
			if !receiptCount(v, details.CachedTokens) {
				if !completedResponses || key != "prompt_tokens_details" || !receiptCount(v, 0) ||
					!matchesLegacyGeminiCache(raw, u, input, output) {
					return false
				}
				details = *u.InputTokensDetails
			}
			hasRead = true
		}
		if v := d.Get("cache_write_tokens"); v.Exists() && !receiptCount(v, details.CacheWriteTokens) {
			return false
		}
		if v := d.Get("cached_creation_tokens"); v.Exists() && !receiptCount(v, details.CachedCreationTokens) {
			return false
		}
	}
	if v := raw.Get("prompt_cache_hit_tokens"); v.Exists() && !receiptCount(v, details.CachedTokens) {
		return false
	}
	// A separately supplied OpenAI billing snapshot wins at settlement. Reject
	// contradictions instead of reporting one usage and charging for another.
	if b := u.BillingUsage; b != nil && b.OpenAIUsage != nil {
		snapshot := b.OpenAIUsage
		if snapshot.BillingUsage != nil || !NormalizeOpenAIReceipt(raw.Get("billing_usage.openai_usage"), snapshot, completedResponses) ||
			snapshot.PromptTokens != input || snapshot.CompletionTokens != output || snapshot.PromptTokensDetails.CachedTokens != details.CachedTokens ||
			snapshot.PromptTokensDetails.CacheWriteTokens != details.CacheWriteTokens || snapshot.PromptTokensDetails.CachedCreationTokens != details.CachedCreationTokens {
			return false
		}
		hasRead = hasRead || !snapshot.CacheReadUnreported
		snapshot.CacheReadUnreported = !hasRead
	}
	u.CacheReadUnreported = !hasRead
	u.PromptTokens, u.InputTokens = input, input
	u.CompletionTokens, u.OutputTokens = output, output
	u.TotalTokens = input + output
	u.PromptTokensDetails = details
	u.InputTokensDetails = &u.PromptTokensDetails
	return true
}

package service

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Older Gemini → Chat → Responses bridges serialized the empty Chat detail
// object even when both Responses and the original Gemini metadata report a hit.
const legacyGeminiUsage = `{
	"prompt_tokens":67,"input_tokens":67,"completion_tokens":36,"output_tokens":36,"total_tokens":103,
	"prompt_tokens_details":{"cached_tokens":0,"text_tokens":0,"audio_tokens":0,"image_tokens":0},
	"input_tokens_details":{"cached_tokens":50,"text_tokens":67,"audio_tokens":0,"image_tokens":0},
	"billing_usage":{"source":"gemini_chat","semantic":"gemini","gemini_usage_metadata":{
		"promptTokenCount":67,"toolUsePromptTokenCount":0,"candidatesTokenCount":36,
		"thoughtsTokenCount":0,"totalTokenCount":103,"cachedContentTokenCount":50
	}}
}`

func TestGeminiChatZeroAliasesNeedVerifiedChatCounts(t *testing.T) {
	const raw = `{"input_tokens":0,"output_tokens":0,"prompt_tokens":15,"completion_tokens":8,"total_tokens":23,
		"prompt_tokens_details":{"cached_tokens":10},"billing_usage":{"source":"gemini_chat","semantic":"gemini",
		"gemini_usage_metadata":{"promptTokenCount":12,"toolUsePromptTokenCount":3,"candidatesTokenCount":1,
		"thoughtsTokenCount":7,"totalTokenCount":23,"cachedContentTokenCount":10}}}`
	var u dto.Usage
	require.NoError(t, common.UnmarshalJsonStr(raw, &u))
	for _, completed := range []bool{true, false} {
		require.False(t, NormalizeOpenAIReceipt(gjson.Parse(raw), &u, completed))
	}
	require.True(t, NormalizeChatReceipt(gjson.Parse(raw), &u))
	assert.Equal(t, 15, u.InputTokens)
	assert.Equal(t, 8, u.OutputTokens)
	assert.Equal(t, 10, u.InputTokensDetails.CachedTokens)
	assert.Equal(t, 7, effectiveBillingUsage(&u).CompletionTokenDetails.ReasoningTokens)

	const meta = "billing_usage.gemini_usage_metadata."
	for _, tc := range []struct {
		path  string
		value any
	}{
		{"input_tokens", 1},
		{"input_tokens", nil},
		{"output_tokens", 1},
		{"completion_tokens", nil},
		{"total_tokens", 22},
		{"prompt_tokens_details.cached_tokens", 9},
		{"input_tokens_details.cached_tokens", 0},
		{"usage_source", "estimated"},
		{"billing_usage", nil},
		{"billing_usage.semantic", "openai"},
		{"billing_usage.estimated", true},
		{meta + "toolUsePromptTokenCount", 2},
		{meta + "thoughtsTokenCount", 6},
		{meta + "cachedContentTokenCount", 11},
		{meta + "totalTokenCount", 24},
	} {
		t.Run(tc.path, func(t *testing.T) {
			data, err := sjson.Set(raw, tc.path, tc.value)
			require.NoError(t, err)
			var usage dto.Usage
			require.NoError(t, common.UnmarshalJsonStr(data, &usage))
			require.False(t, NormalizeChatReceipt(gjson.Parse(data), &usage))
		})
	}
}

func TestGeminiResponsesLegacyCacheRequiresCorroboration(t *testing.T) {
	const meta = "billing_usage.gemini_usage_metadata."
	for _, tc := range []struct {
		path  string
		value any
	}{
		{"prompt_tokens_details.cached_tokens", 49},
		{"prompt_tokens_details.cached_tokens", nil},
		{"prompt_tokens_details.text_tokens", 67},
		{"input_tokens_details.cached_tokens", 68},
		{"input_tokens_details.cache_write_tokens", 1},
		{"prompt_cache_hit_tokens", 42},
		{"billing_usage", nil},
		{"billing_usage.source", "oai_responses"},
		{"billing_usage.semantic", "openai"},
		{"billing_usage.estimated", true},
		{"billing_usage.claude_usage", map[string]int{"input_tokens": 67}},
		{meta + "cachedContentTokenCount", 51},
		{meta + "promptTokenCount", 66},
		{meta + "toolUsePromptTokenCount", -1},
		{meta + "candidatesTokenCount", 35},
		{meta + "thoughtsTokenCount", 1},
		{meta + "thoughtsTokenCount", nil},
		{meta + "totalTokenCount", 102},
		{"total_tokens", nil},
	} {
		t.Run(tc.path, func(t *testing.T) {
			raw, err := sjson.Set(legacyGeminiUsage, tc.path, tc.value)
			require.NoError(t, err)
			var usage dto.Usage
			require.NoError(t, common.UnmarshalJsonStr(raw, &usage))
			require.False(t, NormalizeOpenAIReceipt(gjson.Parse(raw), &usage, true))
		})
	}

	// Tool prompts and thoughts are separate counters in the Gemini snapshot.
	raw := `{"status":"completed","usage":` + legacyGeminiUsage + `}`
	for key, n := range map[string]int{"promptTokenCount": 62, "toolUsePromptTokenCount": 5, "candidatesTokenCount": 15, "thoughtsTokenCount": 21} {
		var err error
		raw, err = sjson.Set(raw, "usage."+meta+key, n)
		require.NoError(t, err)
	}
	var response dto.OpenAIResponsesResponse
	require.NoError(t, common.UnmarshalJsonStr(raw, &response))
	require.False(t, NormalizeOpenAIReceipt(gjson.Get(raw, "usage"), response.Usage, false))
	require.False(t, ResponsesJSONPending(&response, []byte(raw)))
	require.Equal(t, 50, response.Usage.PromptTokensDetails.CachedTokens)
	require.Equal(t, 67, response.Usage.PromptTokensDetails.TextTokens)
	require.False(t, response.Usage.CacheReadUnreported)
	billed := effectiveBillingUsage(response.Usage)
	assert.Equal(t, dto.BillingUsageSemanticGemini, billed.UsageSemantic)
	assert.Equal(t, 67, billed.PromptTokens)
	assert.Equal(t, 36, billed.CompletionTokens)
	assert.Equal(t, 21, billed.CompletionTokenDetails.ReasoningTokens)
	assert.Equal(t, 50, billed.PromptTokensDetails.CachedTokens)
}

func TestResponsesWebSocketFinalUsage(t *testing.T) {
	for _, tc := range []struct {
		name, last            string
		pending               bool
		input, output, cached int
	}{
		{"closed", "", true, 0, 0, 0},
		{"Gemini cached", `{"type":"response.completed","response":{"id":"resp_a","status":"completed","usage":` + legacyGeminiUsage + `}}`, false, 67, 36, 50},
		{"Gemini incomplete", `{"type":"response.incomplete","response":{"id":"resp_a","status":"incomplete","usage":` + legacyGeminiUsage + `}}`, true, 0, 0, 0},
		{"failed without usage", `{"type":"response.failed","response":{"status":"failed"}}`, true, 0, 0, 0},
		{"explicit zero", `{"type":"response.incomplete","response":{"status":"incomplete","usage":{"input_tokens":0,"output_tokens":0}}}`, false, 0, 0, 0},
		{"missing output", `{"type":"response.failed","response":{"usage":{"input_tokens":9000}}}`, true, 0, 0, 0},
		{"proven zero output", `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"total_tokens":10}}}`, false, 10, 0, 0},
		{"unverified zero output", `{"type":"response.failed","response":{"status":"failed","usage":{"input_tokens":10,"total_tokens":10}}}`, true, 0, 0, 0},
		{"missing output and inconsistent total", `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"total_tokens":11}}}`, true, 0, 0, 0},
		{"null output", `{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":10,"total_tokens":10,"output_tokens":null}}}`, true, 0, 0, 0},
		{"estimate flagged", `{"type":"response.completed","response":{"usage":{"input_tokens":9000,"output_tokens":20,"usage_source":"estimated"}}}`, true, 0, 0, 0},
		{"conflicting receipt", `{"type":"response.completed","response":{"usage":{"input_tokens":100,"input_tokens":9000,"output_tokens":20}}}`, true, 0, 0, 0},
		{"conflicting cache", `{"type":"response.completed","response":{"usage":{"input_tokens":100,"output_tokens":20,"input_tokens_details":{"cached_tokens":80,"cached_tokens":0}}}}`, true, 0, 0, 0},
		{"bad status", `{"type":"response.completed","response":{"status":"in_progress"}}`, true, 0, 0, 0},
		{"error in completion", `{"type":"response.done","response":{"status":"completed","error":{"code":"partial"}}}`, true, 0, 0, 0},
		{"wrong id", `{"type":"response.failed","response":{"id":"resp_b","usage":{"input_tokens":3,"output_tokens":2}}}`, true, 0, 0, 0},
		{"confirmed failure", `{"type":"response.failed","response":{"id":"resp_a","usage":{"input_tokens":100,"output_tokens":3,"input_tokens_details":{"cached_tokens":89}}}}`, false, 100, 3, 89},
		{"receipt", `{"type":"response.completed","response":{"id":"resp_a","usage":{"input_tokens":9545,"output_tokens":97,"input_tokens_details":{"cached_tokens":8704}}}}`, false, 9545, 97, 8704},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-6.3-astra"}}
			info.SetEstimatePromptTokens(9000)
			a := NewResponsesUsageAccumulator(info)
			for _, raw := range []string{`{"type":"response.created","response":{"id":"resp_a","usage":{"input_tokens":9000}}}`, `{"type":"response.output_text.delta","delta":"partial reply"}`, `{"type":"response.output_item.done","item":{"type":"web_search_call","status":"completed"}}`, tc.last} {
				if raw == "" {
					continue
				}
				var event dto.ResponsesStreamResponse
				require.NoError(t, common.UnmarshalJsonStr(raw, &event))
				a.Observe(&event, []byte(raw))
			}
			if tc.name == "wrong id" {
				// Without a matching terminal we must finish pending. A later valid
				// terminal is covered independently by TestWSResponseIdentityCoversToolsAndTerminal.
				require.False(t, a.terminalSeen)
				require.True(t, info.StreamStatus.HasErrors())
			} else if tc.last != "" {
				require.True(t, a.terminalSeen)
				// No second terminal may replace the first receipt or reopen
				// a failed response for estimated billing.
				extra := `{"type":"response.completed","response":{"id":"resp_a","usage":{"input_tokens":7777,"output_tokens":1}}}`
				var duplicate dto.ResponsesStreamResponse
				require.NoError(t, common.UnmarshalJsonStr(extra, &duplicate))
				require.False(t, a.Observe(&duplicate, []byte(extra)))
			}
			got := a.Finish()
			require.NotNil(t, got)
			require.Same(t, got, a.Finish())
			assert.Equal(t, tc.pending, info.UsagePendingReview)
			assert.Equal(t, tc.input, got.PromptTokens)
			assert.Equal(t, tc.output, got.CompletionTokens)
			assert.Equal(t, tc.cached, got.PromptTokensDetails.CachedTokens)
			if tc.pending {
				assert.Equal(t, "missing", info.StreamStatus.DeliverySnapshot().UsageSource)
			}
			require.NotNil(t, info.ResponsesUsageInfo)
			require.Contains(t, info.ResponsesUsageInfo.BuiltInTools, dto.BuildInToolWebSearchPreview)
			assert.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearchPreview].CallCount)
		})
	}
}

func TestBoundWSNeedsFinalReceiptAndCountsToolsOnce(t *testing.T) {
	info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-test"}}
	info.SetEstimatePromptTokens(1300)
	a := NewResponsesUsageAccumulator(info)
	a.RequireReceipt()
	for _, raw := range []string{
		`{"type":"response.created","response":{"id":"a"}}`,
		`{"type":"response.output_item.done","response":{"id":"b"},"item":{"type":"web_search_call","id":"foreign","status":"completed"}}`,
		`{"type":"response.output_item.done","item":{"type":"web_search_call","id":"one","status":"completed"}}`,
		`{"type":"response.output_item.done","item":{"type":"web_search_call","id":"one","status":"completed"}}`,
		`{"type":"response.output_text.delta","delta":"partial"}`,
		`{"type":"response.completed","response":{"id":"a","status":"completed"}}`,
	} {
		var event dto.ResponsesStreamResponse
		require.NoError(t, common.UnmarshalJsonStr(raw, &event))
		a.Observe(&event, []byte(raw))
	}
	result := a.Finish()
	require.True(t, info.UsagePendingReview)
	require.Zero(t, result.TotalTokens)
	require.Equal(t, 1, info.ResponsesUsageInfo.BuiltInTools[dto.BuildInToolWebSearchPreview].CallCount)
}

func TestWSResponseIdentityCoversToolsAndTerminal(t *testing.T) {
	for _, tc := range []struct {
		name, foreign string
		real          bool
	}{
		{"late receipt", `"id":"previous",`, true},
		{"nested receipt", `"id":"previous",`, false},
		{"missing bound receipt", ``, false},
		{"conflicting IDs", `"id":"a",`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := &relaycommon.RelayInfo{StreamStatus: relaycommon.NewStreamStatus(), ChannelMeta: &relaycommon.ChannelMeta{UpstreamModelName: "gpt-test"}}
			a := NewResponsesUsageAccumulator(info)
			a.RequireReceipt()
			top := ""
			if tc.name == "conflicting IDs" {
				top = `"response_id":"b",`
			}
			events := []string{
				`{"type":"response.created","response":{"id":"a"}}`,
				`{"type":"response.output_item.done","response_id":"b","item":{"type":"web_search_call","id":"not-mine","status":"completed"}}`,
				`{"type":"response.completed",` + top + `"response":{` + tc.foreign + `"status":"completed","usage":{"input_tokens":999,"output_tokens":8},"output":[{"type":"image_generation_call","id":"img_not_mine","result":"foreign-image","status":"completed"}]}}`,
			}
			if tc.real {
				events = append(events, `{"type":"response.completed","response":{"id":"a","status":"completed","usage":{"input_tokens":20,"output_tokens":3,"input_tokens_details":{"cached_tokens":12}}}}`)
			}
			for _, raw := range events {
				var event dto.ResponsesStreamResponse
				require.NoError(t, common.UnmarshalJsonStr(raw, &event))
				a.Observe(&event, []byte(raw))
			}
			u := a.Finish()
			assert.Equal(t, !tc.real, info.UsagePendingReview)
			if tc.real {
				assert.Equal(t, 23, u.TotalTokens)
				assert.Equal(t, 12, u.PromptTokensDetails.CachedTokens)
			} else {
				assert.Zero(t, u.TotalTokens)
			}
			if info.ResponsesUsageInfo != nil {
				for _, tool := range info.ResponsesUsageInfo.BuiltInTools {
					assert.Zero(t, tool.CallCount)
				}
			}
		})
	}
}

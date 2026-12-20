package service

import (
	"testing"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesWebSocketFinalUsage(t *testing.T) {
	for _, tc := range []struct {
		name, last            string
		pending               bool
		input, output, cached int
	}{
		{"closed", "", true, 0, 0, 0},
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

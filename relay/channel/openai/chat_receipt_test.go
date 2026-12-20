package openai

import (
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/QuantumNous/new-api/service"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestChatStreamReceiptSettlement(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	operation_setting.SetToolPriceForTest("receipt_lookup", 2)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest("receipt_lookup") })
	const text = `{"id":"a","choices":[{"index":0,"delta":{"content":"visible"}}]}`
	const end = `{"id":"a","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`
	const tool = `{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"u","type":"function","function":{"name":"receipt_lookup","arguments":"{"}}]}}]}`
	const rest = `{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]}}]}`
	const toolEnd = `{"id":"a","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`
	const receipt = `{"id":"a","choices":[],"usage":{"prompt_tokens":10000,"completion_tokens":7,"total_tokens":10007,"prompt_tokens_details":{"cached_tokens":9000}}}`
	const partial = `{"id":"a","choices":[],"usage":{"prompt_tokens":931}}`
	const failure = `{"error":{"message":"upstream unavailable","type":"server_error"}}`
	const done = "[DONE]"
	for _, tc := range []struct {
		name             string
		tail             []string
		pending, success bool
		calls            int
	}{
		{"EOF during text", nil, true, false, 0},
		{"bare done", []string{done}, true, false, 0},
		{"explicit failure finish", []string{strings.Replace(end, `"stop"`, `"error"`, 1), done}, true, false, 0},
		{"early error wins over done", []string{failure, done}, true, false, 0},
		{"missing final count", []string{end, partial, done}, true, false, 0},
		{"incomplete tool", []string{tool}, true, false, 0},
		{"stop with truncated arguments", []string{tool, end}, true, false, 0},
		{"foreign choice cannot finish tool", []string{tool, rest, strings.Replace(toolEnd, `"a"`, `"b"`, 1)}, true, false, 0},
		{"duplicate tool start", []string{tool, tool, rest, toolEnd, receipt, done}, false, true, 1},
		{"unrelated tool before verified receipt", []string{strings.Replace(tool, `"a"`, `"b"`, 1), end, receipt, done}, false, false, 0},
		{"confirmed tool survives interruption", []string{tool, rest, toolEnd}, true, false, 1},
		{"repeated receipt settles once", []string{tool, rest, toolEnd, receipt, receipt, done}, false, true, 1},
		{"valid before EOF", []string{end, receipt}, false, false, 0},
		{"late error preserves usage", []string{end, receipt, failure}, false, false, 0},
		{"foreign tail", []string{end, receipt, strings.Replace(receipt, `"a"`, `"b"`, 1), done}, false, false, 0},
		{"partial after receipt", []string{end, receipt, partial, done}, false, false, 0},
		{"conflicting same response", []string{end, receipt, strings.Replace(receipt, "9000", "8000", 1), done}, true, false, 0},
		{"normal", []string{end, receipt, done}, false, true, 0},
		{"second choice incomplete", []string{strings.Replace(text, `"index":0`, `"index":1`, 1), end, done}, true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := "data: " + strings.Join(append([]string{text}, tc.tail...), "\n\ndata: ") + "\n\n"
			c, out, resp, info := newResponsesChatTestContext(t, body, true)
			info.SetEstimatePromptTokens(5000)
			u, f := OaiStreamHandler(c, info, resp)
			require.Nil(t, f)
			require.NotNil(t, u)
			assert.Equal(t, tc.pending, info.UsagePendingReview)
			assert.Contains(t, out.Body.String(), "visible")
			assert.Equal(t, tc.success, strings.Contains(out.Body.String(), done))
			assert.Equal(t, tc.success, info.StreamStatus.CompletedChatTurn())
			if !tc.success {
				assert.True(t, info.StreamStatus.HasErrors())
				assert.Equal(t, 1, strings.Count(out.Body.String(), `"error":`))
			}
			if tc.pending {
				assert.Zero(t, u.PromptTokens)
				assert.Zero(t, u.CompletionTokens)
			} else {
				assert.Equal(t, 9000, u.PromptTokensDetails.CachedTokens)
			}
			calls := 0
			if info.ResponsesUsageInfo != nil {
				if rec := info.ResponsesUsageInfo.BuiltInTools["receipt_lookup"]; rec != nil {
					calls = rec.CallCount
				}
			}
			assert.Equal(t, tc.calls, calls)
		})
	}
}

func TestChatToResponsesPrematureEOF(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	c, out, resp, info := newResponsesChatTestContext(t, `data: {"id":"a","choices":[{"delta":{"content":"partial"}}]}`+"\n\n", true)
	info.RelayFormat = types.RelayFormatOpenAIResponses
	info.SetEstimatePromptTokens(5000)
	u, f := OaiChatToResponsesStreamHandler(c, info, resp)
	require.Nil(t, f)
	require.NotNil(t, u)
	assert.True(t, info.UsagePendingReview)
	assert.NotContains(t, out.Body.String(), "response.completed")
	assert.Contains(t, out.Body.String(), "response.failed")
}

func TestChatJSONReceiptValidation(t *testing.T) {
	for _, tc := range []struct {
		name, raw              string
		pending                bool
		prompt, output, cached int
	}{
		{"zero input", `{"prompt_tokens":0,"completion_tokens":7,"total_tokens":7}`, false, 0, 7, 0},
		{"all zero", `{"prompt_tokens":0,"completion_tokens":0,"total_tokens":0}`, false, 0, 0, 0},
		{"native aliases", `{"input_tokens":100,"output_tokens":7,"input_tokens_details":{"cached_tokens":80}}`, false, 100, 7, 80},
		{"invalid cache", `{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":110}}`, true, 0, 0, 0},
		{"conflicting aliases", `{"prompt_tokens":100,"input_tokens":40,"completion_tokens":7}`, true, 0, 0, 0},
		{"partial", `{"prompt_tokens":100}`, true, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"id":"a","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":` + tc.raw + "}"
			c, out, resp, info := newResponsesChatTestContext(t, body, false)
			info.SetEstimatePromptTokens(64)
			u, f := OpenaiHandler(c, info, resp)
			require.Nil(t, f)
			require.NotNil(t, u)
			assert.Equal(t, tc.pending, info.UsagePendingReview)
			assert.Equal(t, tc.prompt, u.PromptTokens)
			assert.Equal(t, tc.output, u.CompletionTokens)
			assert.Equal(t, tc.cached, u.PromptTokensDetails.CachedTokens)
			if !tc.pending {
				assert.EqualValues(t, tc.prompt, gjson.Get(out.Body.String(), "usage.prompt_tokens").Int())
			}
		})
	}
}

func TestCompactAndResponsesSettleSameReceipt(t *testing.T) {
	for _, tc := range []struct {
		name, raw    string
		pending      bool
		input, cache int
	}{
		{"missing output", `{"input_tokens":100}`, true, 0, 0},
		{"negative cache", `{"input_tokens":100,"output_tokens":7,"input_tokens_details":{"cached_tokens":-1}}`, true, 0, 0},
		{"too much cache", `{"input_tokens":100,"output_tokens":7,"input_tokens_details":{"cached_tokens":101}}`, true, 0, 0},
		{"estimated", `{"input_tokens":100,"output_tokens":7,"usage_source":"estimated"}`, true, 0, 0},
		{"wrong total", `{"input_tokens":100,"output_tokens":7,"total_tokens":100}`, true, 0, 0},
		{"conflicting cache", `{"prompt_tokens":100,"completion_tokens":7,"input_tokens_details":{"cached_tokens":80},"prompt_tokens_details":{"cached_tokens":1}}`, true, 0, 0},
		{"competing snapshot", `{"input_tokens":100,"output_tokens":7,"billing_usage":{"source":"oai_responses","openai_usage":{"input_tokens":1,"output_tokens":1}}}`, true, 0, 0},
		{"explicit zero", `{"input_tokens":0,"output_tokens":0}`, false, 0, 0},
		{"chat alias", `{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":40}}`, false, 100, 40},
		{"responses", `{"input_tokens":100,"output_tokens":7,"input_tokens_details":{"cached_tokens":40}}`, false, 100, 40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, compact := range []bool{false, true} {
				body := `{"id":"ok","output":[],"usage":` + tc.raw + "}"
				c, _, resp, info := newResponsesChatTestContext(t, body, false)
				handler := OaiResponsesHandler
				if compact {
					handler = OaiResponsesCompactionHandler
				}
				u, f := handler(c, info, resp)
				require.Nil(t, f)
				require.NotNil(t, u)
				assert.Equal(t, tc.pending, info.UsagePendingReview)
				assert.Equal(t, tc.input, u.PromptTokens)
				assert.Equal(t, tc.cache, u.PromptTokensDetails.CachedTokens)
			}
		})
	}
}

func TestResponsesBoundOmissionAndConvertedAliases(t *testing.T) {
	service.InitTokenEncoders()
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	const start = `{"id":"response_a","object":"response","model":"gpt-test","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"result"}]}]`
	for _, tc := range []struct {
		tail           string
		bound, pending bool
		input, read    int
	}{
		{"", true, true, 0, 0},
		{`,"usage":null`, false, true, 0, 0},
		{`,"usage":{"prompt_tokens":100,"completion_tokens":7,"prompt_tokens_details":{"cached_tokens":90}}`, true, false, 100, 90},
	} {
		raw := start + tc.tail + "}"
		for _, mode := range []string{"native-json", "native-sse", "to-chat-json", "to-chat-buffered", "to-chat-sse"} {
			t.Run(mode, func(t *testing.T) {
				stream := !strings.HasSuffix(mode, "json")
				body := raw
				if stream {
					body = "data: " + `{"type":"response.output_text.delta","delta":"result"}` + "\n\ndata: " + `{"type":"response.completed","response":` + raw + "}\n\n"
				}
				c, _, resp, info := newResponsesChatTestContext(t, body, stream)
				info.SetEstimatePromptTokens(64)
				if tc.bound {
					info.CodexBilling = &relaycommon.CodexBillingObservation{}
				}
				handler := OaiResponsesHandler
				switch mode {
				case "native-sse":
					handler = OaiResponsesStreamHandler
				case "to-chat-json":
					handler = OaiResponsesToChatHandler
				case "to-chat-buffered":
					handler = OaiResponsesToChatBufferedStreamHandler
				case "to-chat-sse":
					handler = OaiResponsesToChatStreamHandler
				}
				u, e := handler(c, info, resp)
				require.Nil(t, e)
				require.NotNil(t, u)
				require.Equal(t, tc.pending, info.UsagePendingReview)
				require.Equal(t, tc.input, u.PromptTokens)
				require.Equal(t, tc.read, u.PromptTokensDetails.CachedTokens)
			})
		}
	}
}

func TestResponsesForeignCompletionCannotWinOrBill(t *testing.T) {
	old := constant.StreamingTimeout
	constant.StreamingTimeout = 30
	t.Cleanup(func() { constant.StreamingTimeout = old })
	for _, mode := range []string{"native-sse", "to-chat-sse", "to-chat-buffered"} {
		t.Run(mode, func(t *testing.T) {
			frames := []string{
				`{"type":"response.created","response":{"id":"a","model":"gpt-test"}}`,
				`{"type":"response.output_text.delta","delta":"correct"}`,
				`{"type":"response.output_item.done","response_id":"b","item":{"type":"web_search_call","id":"foreign-call","status":"completed"}}`,
				`{"type":"response.completed","response":{"id":"b","status":"completed","output":[{"id":"other","type":"image_generation_call","status":"completed","result":"foreign-image"}],"usage":{"input_tokens":999,"output_tokens":8}}}`,
				`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":998,"output_tokens":8}}}`,
				`{"type":"response.completed","response":{"id":"a","status":"completed","usage":{"input_tokens":20,"output_tokens":3,"input_tokens_details":{"cached_tokens":12}}}}`,
			}
			c, w, resp, info := newResponsesChatTestContext(t, "data: "+strings.Join(frames, "\n\ndata: ")+"\n\n", true)
			info.CodexBilling = &relaycommon.CodexBillingObservation{}
			handler := OaiResponsesStreamHandler
			if mode == "to-chat-sse" {
				handler = OaiResponsesToChatStreamHandler
			} else if mode == "to-chat-buffered" {
				handler = OaiResponsesToChatBufferedStreamHandler
			}
			u, e := handler(c, info, resp)
			require.Nil(t, e)
			require.NotNil(t, u)
			assert.Equal(t, 23, u.TotalTokens)
			assert.Equal(t, 12, u.PromptTokensDetails.CachedTokens)
			assert.False(t, info.UsagePendingReview)
			assert.NotContains(t, w.Body.String(), "foreign-")
			if info.ResponsesUsageInfo != nil {
				for _, tool := range info.ResponsesUsageInfo.BuiltInTools {
					assert.Zero(t, tool.CallCount)
				}
			}
		})
	}
}

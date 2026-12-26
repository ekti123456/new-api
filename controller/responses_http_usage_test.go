package controller

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestResponsesHTTPSettlesLegacyGeminiCache(t *testing.T) {
	const event = `{"type":"response.completed","response":{"id":"r","status":"completed","usage":{` +
		`"prompt_tokens":67,"input_tokens":67,"completion_tokens":36,"output_tokens":36,"total_tokens":103,` +
		`"prompt_tokens_details":{"cached_tokens":0},"input_tokens_details":{"cached_tokens":50},` +
		`"billing_usage":{"source":"gemini_chat","semantic":"gemini","gemini_usage_metadata":{` +
		`"promptTokenCount":67,"toolUsePromptTokenCount":0,"candidatesTokenCount":36,` +
		`"thoughtsTokenCount":0,"totalTokenCount":103,"cachedContentTokenCount":50}}}}}`
	f := newResponsesWSBillingTest(t, `tier("base", p * 2 + c * 10 + cr * 0.2)`, nil, event)
	require.NoError(t, model.DB.Model(f.channel).Update("type", constant.ChannelTypeNewAPI).Error)

	body := `{"model":"ws-billing","input":"test","stream":true}`
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.gatewayURL+"/v1/responses", strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer sk-"+f.token.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	reply, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(reply))
	require.Contains(t, string(reply), "response.completed")
	<-f.httpDone

	// One settlement for 17 uncached, 50 cached and 36 output tokens.
	log := assertResponsesWSAccounting(t, f, []int{202})[0]
	delivery := gjson.Get(log.Other, "stream_status.delivery")
	assert.EqualValues(t, len(reply), delivery.Get("downstream_bytes").Int())
	assert.Positive(t, delivery.Get("first_downstream_write_at_unix_ms").Int())
	assert.Equal(t, "flushed", delivery.Get("terminal_write").Str)
	assert.False(t, delivery.Get("client_canceled_at_unix_ms").Exists())
	assert.False(t, delivery.Get("usage_drain_started_at_unix_ms").Exists())
	assert.Equal(t, 67, log.PromptTokens)
	assert.Equal(t, 36, log.CompletionTokens)
	assert.EqualValues(t, 50, gjson.Get(log.Other, "cache_tokens").Int())
	assert.Equal(t, "billing-usage-gemini", gjson.Get(log.Other, "admin_info.usage_billing_path").String())
	assert.False(t, gjson.Get(log.Other, "usage_pending_review").Bool())
}

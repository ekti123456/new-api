package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/middleware"
	"github.com/QuantumNous/new-api/model"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestPlaygroundGeminiChatForwardsStopUsageAndDone(t *testing.T) {
	// The upstream Chat bridge emits a separate usage frame, with zero
	// placeholders for the Responses-only counts even when there is a hit.
	const receipt = `{"id":"chat-1","object":"chat.completion.chunk","choices":[],"usage":{` +
		`"prompt_tokens":12,"completion_tokens":1,"total_tokens":13,"billing_usage":{` +
		`"source":"gemini_chat","semantic":"gemini","gemini_usage_metadata":{` +
		`"promptTokenCount":12,"toolUsePromptTokenCount":0,"candidatesTokenCount":1,` +
		`"totalTokenCount":13,"thoughtsTokenCount":0,"cachedContentTokenCount":10}},` +
		`"prompt_tokens_details":{"cached_tokens":10,"text_tokens":12,"audio_tokens":0,"image_tokens":0},` +
		`"completion_tokens_details":{"text_tokens":1,"audio_tokens":0,"image_tokens":0,"reasoning_tokens":0},` +
		`"input_tokens":0,"output_tokens":0,"input_tokens_details":null}}`
	f := newResponsesWSBillingTest(t, `tier("base", p * 2 + c * 10 + cr * 0.2)`, nil,
		`{"id":"chat-1","choices":[{"index":0,"delta":{"role":"assistant","content":""}}]}`,
		`{"id":"chat-1","choices":[{"index":0,"delta":{"content":"OK"}}]}`,
		`{"id":"chat-1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`, receipt)
	require.NoError(t, model.DB.Model(f.channel).Updates(map[string]any{
		"type": constant.ChannelTypeNewAPI, "model_mapping": `{"ws-billing":"gemini-4-neon"}`,
	}).Error)
	app := gin.New()
	app.POST("/pg/chat/completions", func(c *gin.Context) {
		defer common.CleanupBodyStorage(c)
		c.Set("id", f.user.Id)
		common.SetContextKey(c, constant.ContextKeyUsingGroup, "default")
		c.Next()
	}, middleware.Distribute(), Playground)
	req := httptest.NewRequest(http.MethodPost, "/pg/chat/completions", strings.NewReader(`{"model":"ws-billing","group":"default","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	stream := rec.Body.String()
	require.Equal(t, http.StatusOK, rec.Code, stream)
	require.Contains(t, stream, `"content":"OK"`)
	require.NotContains(t, stream, `"error":`)
	require.Equal(t, 1, strings.Count(stream, `"finish_reason":"stop"`))
	require.Equal(t, 1, strings.Count(stream, "data: [DONE]"))
	require.True(t, strings.HasSuffix(stream, "data: [DONE]\n\n"), stream)
	require.Less(t, strings.Index(stream, `"finish_reason":"stop"`), strings.Index(stream, `"usage":{`))
	require.Equal(t, 1, strings.Count(stream, `"usage":{`))
	require.Contains(t, stream, `"input_tokens":12`)
	require.Contains(t, stream, `"output_tokens":1`)
	var logs []model.Log
	require.NoError(t, model.LOG_DB.Where("type = ?", model.LogTypeConsume).Find(&logs).Error)
	require.Len(t, logs, 1)
	entry := logs[0]
	assert.Equal(t, 12, entry.PromptTokens)
	assert.Equal(t, 1, entry.CompletionTokens)
	assert.EqualValues(t, 10, gjson.Get(entry.Other, "cache_tokens").Int())
	assert.Equal(t, 8, entry.Quota)
	assert.False(t, gjson.Get(entry.Other, "usage_pending_review").Bool())
	assert.Equal(t, "chat.completion.done", gjson.Get(entry.Other, "stream_status.delivery.terminal_event").String())
	assert.Equal(t, "billing-usage-gemini", gjson.Get(entry.Other, "admin_info.usage_billing_path").String())
	require.NoError(t, model.DB.First(f.user, f.user.Id).Error)
	assert.Equal(t, 100000-entry.Quota, f.user.Quota)
}

package controller

import (
	"fmt"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/pkg/billingexpr"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOfficialPricesGoogleEqualAudioInputBillsOnce(t *testing.T) {
	usage := &dto.Usage{PromptTokens: 100, CompletionTokens: 10}
	usage.PromptTokensDetails.AudioTokens = 30
	usage.PromptTokensDetails.CachedTokens = 20
	usage.PromptTokensDetails.CacheWriteTokens = 5
	for _, tc := range []struct {
		model string
		cost  string
		input float64
		want  float64
	}{
		{"gemini-3.8-flash", `{"input":0.75,"output":3.75,"cache_read":0.075,"input_audio":0.75}`, 0.75, 99},
		{"gemini-4-carbon", `{"input":4,"output":20,"cache_read":0.2,"input_audio":4}`, 4, 524},
		{"gemini-4-hydrogen", `{"input":1.5,"output":7.5,"cache_read":0.075,"input_audio":1.5}`, 1.5, 196.5},
		{"gemini-4-neon", `{"input":3,"output":15,"cache_read":0.15,"input_audio":3}`, 3, 393},
		{"gemini-no-cache-price", `{"input":1,"output":2,"input_audio":1}`, 1, 120},
		{"gemini-free-cache-read", `{"input":1,"output":2,"cache_read":0,"cache_write":2,"input_audio":1}`, 1, 105},
	} {
		t.Run(tc.model, func(t *testing.T) {
			source := fmt.Sprintf(`{"google":{"models":{"%s":{"modalities":{"output":["text"]},"cost":%s}}}}`, tc.model, tc.cost)
			prices, err := parseOfficialModelPrices(strings.NewReader(source))
			require.NoError(t, err)
			require.Len(t, prices, 1)
			price := prices[0]
			assert.False(t, price.ManualOnly)
			assert.Empty(t, price.ManualReason)
			assert.Equal(t, tc.input, price.Cost["input_audio"])
			require.NotEmpty(t, price.Expression)
			used := billingexpr.UsedVars(price.Expression)
			assert.False(t, used["ai"])
			params := service.BuildTieredTokenParams(usage, false, used)
			cost, trace, err := billingexpr.RunExpr(price.Expression, params)
			require.NoError(t, err)
			assert.Equal(t, "base", trace.MatchedTier)
			assert.InDelta(t, tc.want, cost, 1e-9)
		})
	}
}

func TestOfficialPricesGoogleAudioInputManualReasons(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields string
		reason string
	}{
		{"different audio price", `"input_audio":0.3`, "audio_input_price_differs"},
		{"free audio input", `"input_audio":0`, "audio_input_price_differs"},
		{"negative audio price", `"input_audio":-1`, "invalid_audio_input_price"},
		{"null audio price", `"input_audio":null`, "invalid_audio_input_price"},
		{"non-numeric audio price", `"input_audio":"0.1"`, "invalid_audio_input_price"},
		{"audio with explicit tier", `"input_audio":0.1,"tiers":[{"tier":{"type":"context","size":128000},"input":0.2,"output":0.8}]`, "audio_input_tiers_unsupported"},
		{"audio with legacy tier", `"input_audio":0.1,"context_over_200k":{"input":0.2,"output":0.8}`, "audio_input_tiers_unsupported"},
		{"equal audio and unknown price", `"input_audio":0.1,"input_video":1`, ""},
		{"different audio and unknown price", `"input_audio":0.3,"input_video":1`, ""},
		{"equal audio and separate reasoning price", `"input_audio":0.1,"reasoning":2`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := fmt.Sprintf(`{"google":{"models":{"gemini-test":{"modalities":{"output":["text"]},"cost":{"input":0.1,"output":0.4,%s}}}}}`, tc.fields)
			prices, err := parseOfficialModelPrices(strings.NewReader(source))
			require.NoError(t, err)
			require.Len(t, prices, 1)
			assert.True(t, prices[0].ManualOnly)
			assert.Equal(t, tc.reason, prices[0].ManualReason)
			assert.Empty(t, prices[0].Expression)
		})
	}
}

func TestOfficialPricesGoogleAudioInputScope(t *testing.T) {
	prices, err := parseOfficialModelPrices(strings.NewReader(`{
		"google":{"models":{
			"gemini-live":{"modalities":{"output":["text","audio"]},"cost":{"input":1,"output":2,"input_audio":1}},
			"gemini-text":{"modalities":{"output":["text"]},"cost":{"input":1,"output":2}}
		}},
		"openai":{"models":{"gpt-test":{"modalities":{"output":["text"]},"cost":{"input":1,"output":2,"input_audio":1}}}}
	}`))
	require.NoError(t, err)
	require.Len(t, prices, 2)
	byModel := make(map[string]officialModelPrice)
	for _, price := range prices {
		byModel[price.Model] = price
	}
	require.Contains(t, byModel, "gemini-text")
	assert.False(t, byModel["gemini-text"].ManualOnly)
	assert.Empty(t, byModel["gemini-text"].Expression)
	require.Contains(t, byModel, "gpt-test")
	assert.True(t, byModel["gpt-test"].ManualOnly)
	assert.Empty(t, byModel["gpt-test"].ManualReason)
	assert.NotContains(t, byModel["gpt-test"].Cost, "input_audio")
}

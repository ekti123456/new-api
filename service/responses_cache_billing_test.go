package service

import (
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
)

func TestResponsesBillingSnapshotCachePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name                string
		responses           bool
		input               *dto.InputTokenDetails
		wantRead, wantWrite int
	}{
		{"native responses", true, &dto.InputTokenDetails{CachedTokens: 48, CacheWriteTokens: 8}, 48, 8},
		{"legacy write field", true, &dto.InputTokenDetails{CachedCreationTokens: 7}, 0, 7},
		{"overlapping write fields", true, &dto.InputTokenDetails{CachedCreationTokens: 7, CacheWriteTokens: 8}, 0, 8},
		{"explicit zero", true, &dto.InputTokenDetails{}, 0, 0},
		{"absent input details", true, nil, 24, 5},
		{"chat uses prompt details", false, &dto.InputTokenDetails{CachedTokens: 48, CacheWriteTokens: 8}, 24, 5},
		{"negative counts", true, &dto.InputTokenDetails{CachedTokens: -5, CacheWriteTokens: -4, CachedCreationTokens: -2}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prompt := dto.InputTokenDetails{CachedTokens: 24, CacheWriteTokens: 5}
			source := &dto.Usage{InputTokens: 100, PromptTokensDetails: prompt, InputTokensDetails: tc.input}
			makeSnapshot := dto.NewOpenAIChatBillingUsage
			if tc.responses {
				makeSnapshot = dto.NewOpenAIResponsesBillingUsage
			}
			snapshot := makeSnapshot(source)
			outer := &dto.Usage{BillingUsage: snapshot, PromptTokensDetails: dto.InputTokenDetails{CachedTokens: 90}}
			bill := effectiveBillingUsage(outer)
			assert.Equal(t, tc.wantRead, bill.PromptTokensDetails.CachedTokens)
			assert.Equal(t, tc.wantWrite, bill.PromptTokensDetails.CacheCreationTokensTotal())
			assert.Equal(t, prompt, snapshot.OpenAIUsage.PromptTokensDetails)

			flat := BuildTieredTokenParams(bill, false, nil)
			assert.Equal(t, 100.0, flat.P)
			tiered := BuildTieredTokenParams(bill, false, map[string]bool{"cr": true, "cc": true})
			assert.Equal(t, float64(100-tc.wantRead-tc.wantWrite), tiered.P)
			assert.Equal(t, float64(tc.wantRead), tiered.CR)
			assert.Equal(t, float64(tc.wantWrite), tiered.CC)
			assert.Equal(t, 100.0, tiered.Len)
		})
	}
}

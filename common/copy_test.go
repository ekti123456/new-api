package common_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesCopyIsolatedForChannelRetry(t *testing.T) {
	var original dto.OpenAIResponsesRequest
	require.NoError(t, common.UnmarshalJsonStr(`{"model":"fixture","input":[{"role":"user","content":"message"}],"tools":[{"type":"web_search"}],"client_metadata":{"id":21},"reasoning":{"effort":"high","mode":{"name":"mode"},"context":[0]},"stream":false,"temperature":0,"generate":false,"max_output_tokens":0,"store":false}`, &original))
	want, err := common.Marshal(original)
	require.NoError(t, err)
	first, err := common.DeepCopy(&original)
	require.NoError(t, err)
	require.Equal(t, original, *first)
	first.Model = "attempt-one"
	first.Reasoning.Effort = "low"
	first.Input[0], first.Tools[0], first.ClientMetadata[0] = 'x', 'x', 'x'
	first.Reasoning.Mode[0], first.Reasoning.Context[0] = 'x', 'x'
	*first.Stream, *first.Generate, *first.MaxOutputTokens, *first.Temperature = true, true, 1, 0.5
	retry, err := common.DeepCopy(&original)
	require.NoError(t, err)
	got, err := common.Marshal(retry)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got))
	assert.Nil(t, retry.Metadata)
}

func BenchmarkResponsesRequestCopy(b *testing.B) {
	req := dto.OpenAIResponsesRequest{
		Model:     "fixture",
		Input:     json.RawMessage(`[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("AAAA", 1<<20) + `"}]}]`),
		Reasoning: &dto.Reasoning{Effort: "high"},
		Tools:     json.RawMessage(`[{"type":"web_search"}]`),
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(req.Input)))
	for b.Loop() {
		copy, err := common.DeepCopy(&req)
		if err != nil || len(copy.Input) != len(req.Input) {
			b.Fatalf("copy failed: %v", err)
		}
	}
}

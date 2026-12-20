package openai

import (
	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCollectStreamFunctionCallNamesDedupesSameIndex(t *testing.T) {
	var calls streamFunctionCalls
	observe := func(data string) {
		var frame dto.ChatCompletionsStreamResponse
		require.NoError(t, common.UnmarshalJsonStr(data, &frame))
		calls.add(&frame)
	}

	chunks := []string{
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"get_weather","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"c2","type":"function","function":{"name":"get_time","arguments":""}}]}}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"function":{"arguments":"{}"}}]}}]}`,
	}
	for _, chunk := range chunks {
		observe(chunk)
	}

	names := calls.names(false)
	require.Len(t, names, 2)
	assert.Equal(t, []string{"get_weather", "get_time"}, names)
	assert.Empty(t, calls.names(true), "partial tool names must not incur pending-review fees")
	observe(`{"choices":[{"index":1,"delta":{"tool_calls":[{"function":{"name":"partial"}}]}}]}`)
	observe(`{"choices":[{"index":0,"finish_reason":"tool_calls","delta":{}}]}`)
	assert.Equal(t, []string{"get_weather", "get_time"}, calls.names(true))
}

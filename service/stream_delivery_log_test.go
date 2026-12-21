package service

import (
	"context"
	"testing"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResponsesIncompleteLogDistinguishesUnexecutedAgentFromLimits(t *testing.T) {
	for _, tc := range []struct{ reason, logged, status string }{
		{"agent_task_unavailable", "agent_task_unavailable", "error"},
		{"max_output_tokens", "max_output_tokens", "ok"},
		{"content_filter", "content_filter", "ok"},
		{"private-provider-text", "other", "ok"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			info := &relaycommon.RelayInfo{IsStream: true, StreamStatus: relaycommon.NewStreamStatus()}
			raw := []byte(`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"` + tc.reason + `"},"usage":{"input_tokens":0,"output_tokens":0}}}`)
			var event dto.ResponsesStreamResponse
			require.NoError(t, common.Unmarshal(raw, &event))
			acc := NewResponsesUsageAccumulator(info)
			require.True(t, acc.Observe(&event, raw))
			info.StreamStatus.RecordTerminalWrite(nil)
			info.StreamStatus.SetEndReason(relaycommon.StreamEndReasonDone, nil)
			usage := acc.Finish()
			require.NotNil(t, usage)
			assert.Zero(t, usage.TotalTokens)
			assert.False(t, info.UsagePendingReview)
			out := make(map[string]any)
			appendStreamStatus(info, out)
			status, ok := out["stream_status"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, tc.status, status["status"])
			assert.Equal(t, tc.logged, info.StreamStatus.DeliverySnapshot().IncompleteReason)
		})
	}
}

func TestStreamLogKeepsIncompleteGenerationSeparateFromSuccessfulDelivery(test *testing.T) {
	status := relaycommon.NewStreamStatus()
	status.ObserveTerminal("response.incomplete", "incomplete", "max_output_tokens")
	status.SetEndReason(relaycommon.StreamEndReasonClientGone, context.Canceled)
	status.RecordTerminalWrite(nil)
	status.SetEndReason(relaycommon.StreamEndReasonDone, nil)
	status.SetUsageSource("upstream")
	other := make(map[string]interface{})
	appendStreamStatus(&relaycommon.RelayInfo{IsStream: true, StreamStatus: status}, other)
	stream, ok := other["stream_status"].(map[string]interface{})
	require.True(test, ok)
	assert.Equal(test, "ok", stream["status"])
	delivery, ok := stream["delivery"].(relaycommon.StreamDeliveryStatus)
	require.True(test, ok)
	assert.Equal(test, "incomplete", delivery.ResponseStatus)
	assert.Equal(test, "upstream", delivery.UsageSource)
	assert.Positive(test, delivery.ClientCanceledAt)
}

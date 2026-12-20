package common

import (
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/setting/operation_setting"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestResponsesToolReceiptsRejectPartialAndRepeatedItems(t *testing.T) {
	operation_setting.SetToolPriceForTest("priced_receipt", 1)
	t.Cleanup(func() { operation_setting.DeleteToolPriceForTest("priced_receipt") })
	var info RelayInfo
	var calls ResponsesToolReceipts
	position := 3
	item := &dto.ResponsesOutput{Type: dto.BuildInCallFunctionCall, Name: "priced_receipt", Status: "in_progress", CallId: "c1"}
	calls.Observe(&info, item, &position)
	item.Status = "completed"
	item.Arguments = []byte(`"{"`)
	calls.Observe(&info, item, &position)
	require.Nil(t, info.ResponsesUsageInfo)
	item.Arguments = []byte(`"{}"`)
	calls.Observe(&info, item, &position)
	calls.Observe(&info, item, nil)
	item.CallId = "c2"
	calls.Observe(&info, item, &position)
	position++
	calls.Observe(&info, item, &position)
	require.Equal(t, 2, info.ResponsesUsageInfo.BuiltInTools["priced_receipt"].CallCount)
}

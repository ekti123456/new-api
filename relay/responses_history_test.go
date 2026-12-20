package relay

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestResponsesHistoryCountsDoNotReadTextAsItems(t *testing.T) {
	raw := []byte(`[{"role":"user","content":[{"type":"input_text","text":"hi"}]},{"role":"assistant","content":"ack"}]`)
	pass := responsesHistoryCounts(raw, nil, true)
	require.NotNil(t, pass)
	assert.True(t, pass.PassThrough)
	assert.Equal(t, 2, pass.Received)
	assert.Equal(t, 2, pass.Forwarded)
	modified := responsesHistoryCounts(raw, []byte(`{"input":[{"role":"user","content":"hi"}]}`), false)
	require.NotNil(t, modified)
	assert.Equal(t, 2, modified.Received)
	assert.Equal(t, 1, modified.Forwarded)
	assert.Nil(t, responsesHistoryCounts([]byte(`"not an array"`), nil, true))
	assert.Nil(t, responsesHistoryCounts(raw, []byte(`{"input":"short"}`), false))
}

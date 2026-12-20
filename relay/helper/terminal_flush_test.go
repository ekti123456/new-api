package helper

import (
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type brokenTerminalFlush struct{ *httptest.ResponseRecorder }

func (w *brokenTerminalFlush) FlushError() error { return errors.New("peer closed while flushing") }

func TestResponseTerminalFlushReportsUnderlyingPeerError(t *testing.T) {
	writer := &brokenTerminalFlush{httptest.NewRecorder()}
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
	err := ResponseChunkData(c, dto.ResponsesStreamResponse{Type: "response.completed"}, `{"type":"response.completed"}`)
	require.ErrorContains(t, err, "peer closed while flushing")
}

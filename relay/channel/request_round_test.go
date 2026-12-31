package channel

import (
	"net/http/httptest"
	"testing"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Shared vectors with Codex2. A locally rejected request leaves a gap in the
// suffix. Frame sequence and request ID must remain separate.
func TestSignedNewAPIWSRoundMetadata(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	const handshake = "20261219123456000000000abcdefab1234ABCD-ws-0"
	body := []byte(`{"type":"response.create","input":"test"}`)
	c.Set(newAPIPolicyRequestContextGinKey, newAPIPolicyRequestContext{Secret: "test-binding", RequestID: handshake})
	c.Set("codex_review_frames", true)
	c.Set("codex_signed_rounds", true)
	conn := CaptureNewAPIPolicyConnection(c)
	for i, v := range []struct{ id, sig string }{{handshake, "283cd1ce6aaca05c84c4b4ee9fa3154411189e13d67d8f7dd80d9b49fedf8ad3"}, {"20261219123456000000000abcdefab1234ABCD-ws-2", "a7c215989d343a416ad4d6b5bf1934e4d68c5e5054ff41ead789e5e6ead15ec0"}} {
		c.Set(common.RequestIdKey, v.id)
		common.SetContextKey(c, constant.ContextKeyCYBCodexReview, i == 1)
		info := &relaycommon.RelayInfo{RetryIndex: 1 - i}
		payload, err := conn.ReviewFrameWithInfo(c, body, info)
		require.NoError(t, err)
		frame := gjson.GetBytes(payload, "__newapi_review")
		require.Equal(t, v.id, frame.Get("request_id").Str)
		require.Equal(t, v.sig, frame.Get("signature").Str)
		require.Equal(t, relaycommon.ResponsesRoundLink{Handshake: handshake, Request: v.id, Attempt: 2 - i, Turn: int64(i + 1), Link: "signed_round"}, *info.ResponsesRound)
		require.Equal(t, handshake, conn.request.RequestID)
	}
	c.Set("codex_signed_rounds", false)
	info := &relaycommon.RelayInfo{}
	wire, err := CaptureNewAPIPolicyConnection(c).ReviewFrameWithInfo(c, body, info)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(wire, "__newapi_review.request_id").Exists())
	require.Equal(t, "signed_handshake", info.ResponsesRound.Link)
	c.Set("codex_review_frames", false)
	info = &relaycommon.RelayInfo{}
	wire, err = CaptureNewAPIPolicyConnection(c).ReviewFrameWithInfo(c, body, info)
	require.NoError(t, err)
	require.Equal(t, body, wire)
	require.Nil(t, info.ResponsesRound)
}

func TestWSWindowScopeAndReceiptLifetime(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Set(newAPIPolicyRequestContextGinKey, newAPIPolicyRequestContext{Secret: "test-binding", RequestID: "upgrade", UserID: 7, ChannelID: 2})
	c.Set("codex_review_frames", true)
	c.Set("codex_signed_rounds", true)
	c.Set("codex_window_rounds", true)
	c.Set("codex_handshake_grant_id", "a")
	c.Set("window_billing_scope", "scope")
	c.Set(common.RequestIdKey, "req")
	conn := CaptureNewAPIPolicyConnection(c)
	body := []byte(`{"type":"response.create","input":"test"}`)
	info := &relaycommon.RelayInfo{UserId: 7, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 2}, WindowBilling: &relaycommon.WindowBillingGrant{ID: "a", Ticket: "first"}}
	sign := func() string {
		raw, err := conn.ReviewFrameWithInfo(c, body, info)
		require.NoError(t, err)
		frame := gjson.GetBytes(raw, "__newapi_review")
		require.Equal(t, info.WindowBilling.Ticket, frame.Get("window_grant").Str)
		return newAPIHMAC("test-binding", "window-retry-v1\n"+frame.Get("signature").Str)
	}
	stale := sign()
	info.WindowBilling = &relaycommon.WindowBillingGrant{ID: "b", Ticket: "next"}
	fresh := sign()
	require.False(t, conn.ConsumeWindowRetry(stale))
	require.True(t, conn.ConsumeWindowRetry(fresh))
	require.False(t, conn.ConsumeWindowRetry(fresh))
	rejected := func() {
		raw, err := conn.ReviewFrameWithInfo(c, body, info)
		require.ErrorIs(t, err, ErrWSWindowReconnect)
		require.Empty(t, raw)
	}
	info.UserId++
	rejected()
	info.UserId--
	info.ChannelId++
	rejected()
	info.ChannelId--
	c.Set("window_billing_scope", "other")
	rejected()
	c.Set("window_billing_scope", "scope")
	info.WindowBilling = nil
	rejected()
	require.Equal(t, int64(2), conn.nextTurn)
	c.Set("codex_window_rounds", false)
	conn = CaptureNewAPIPolicyConnection(c)
	rejected()
	info.WindowBilling = &relaycommon.WindowBillingGrant{ID: "b", Ticket: "next"}
	rejected()
	info.WindowBilling.ID = "a"
	raw, err := conn.ReviewFrameWithInfo(c, body, info)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(raw, "__newapi_review.window_grant").Exists())
}

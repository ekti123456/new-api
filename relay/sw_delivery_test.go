package relay

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/constant"
	"github.com/QuantumNous/new-api/model"
	"github.com/QuantumNous/new-api/relay/helper"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"
)

type deliveryBilling struct{ settlements, refunds, charged int }

func (b *deliveryBilling) Settle(amount int) error {
	b.settlements++
	b.charged += amount
	return nil
}
func (b *deliveryBilling) GetPreConsumedQuota() int { return 5 }
func (b *deliveryBilling) Reserve(int) error        { return nil }
func (b *deliveryBilling) NeedsRefund() bool        { return b.settlements == 0 }
func (b *deliveryBilling) Refund(*gin.Context)      { b.refunds++ }

type deliveryFailureWriter struct {
	gin.ResponseWriter
	partial bool
}

func (w *deliveryFailureWriter) WriteString(s string) (int, error) {
	if w.partial {
		n, _ := w.ResponseWriter.WriteString(s[:1])
		return n, io.ErrClosedPipe
	}
	return 0, io.ErrClosedPipe
}

func TestSWDeliverySettlesOnlyOriginalResponse(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "settlement.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.User{}, &model.Channel{}))
	user := model.User{Id: 42, Username: "delivery", Group: "default"}
	require.NoError(t, db.Create(&user).Error)
	prevDB, logs, batch, timeout := model.DB, common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout
	model.DB, common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout = db, false, false, 30
	t.Cleanup(func() {
		model.DB, common.LogConsumeEnabled, common.BatchUpdateEnabled, constant.StreamingTimeout = prevDB, logs, batch, timeout
		sqlDB, err := db.DB()
		require.NoError(t, err)
		require.NoError(t, sqlDB.Close())
	})
	const secret = "00000000000000000000000000000001"
	const receipt = "X-Codex2API-Response-Receipt"
	const first = `{"type":"response.created","response":{"id":"response_fixture","status":"in_progress","output":[]}}`
	const delta = `{"type":"response.output_text.delta","delta":"ok"}`
	const final = `{"type":"response.completed","response":{"id":"response_fixture","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":34,"output_tokens":2,"total_tokens":36}}}`
	const preamble = "event: response.metadata\ndata: {\"type\":\"response.metadata\",\"headers\":{}}\n\n"
	const stream = preamble + "event: response.created\ndata: " + first + "\n\nevent: response.output_text.delta\ndata: " + delta + "\n\nevent: response.completed\ndata: " + final + "\n\n"
	disconnected, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	var generated, acknowledged atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, e := io.ReadAll(r.Body)
		assert.NoError(t, e)
		assert.NotContains(t, string(raw), "sw_receipt")
		meta, e := base64.RawURLEncoding.DecodeString(r.Header.Get("X-NewAPI-Policy-Meta"))
		assert.NoError(t, e)
		prior := gjson.GetBytes(meta, "sw_receipt").Str
		mac := hmac.New(sha256.New, []byte(secret))
		fmt.Fprintf(mac, "sw-delivery-v1\n%s\n42\n1\n7\n%x\n%s", r.Header.Get("X-NewAPI-Request-ID"), sha256.Sum256(raw), prior)
		w.Header().Set(receipt, fmt.Sprintf("%x", mac.Sum(nil)))
		if prior != "" {
			acknowledged.Add(1)
			if r.Header.Get("X-NewAPI-Request-ID") == "unverified" {
				w.Header().Del(receipt)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		generated.Add(1)
		if r.Header.Get("X-NewAPI-Request-ID") == "early-disconnect" {
			disconnect()
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("OpenAI-Model", "gpt-6.1-sol")
		w.Header().Set("Set-Cookie", "never-copy=1")
		_, _ = io.WriteString(w, stream)
	}))
	t.Cleanup(upstream.Close)
	t.Setenv("CODEX2API_POLICY_ENABLED", "true")
	t.Setenv("CODEX2API_POLICY_IDENTITY_FORWARD_ENABLED", "true")
	t.Setenv("CODEX2API_POLICY_BINDINGS", fmt.Sprintf(`[{"platform_id":"newapi","target":%q,"codex_key_fingerprint":"%x","secret":%q,"enabled":true}]`, upstream.URL, sha256.Sum256([]byte("selected-channel-key")), secret))
	t.Setenv("CODEX2API_POLICY_SECRET", "")
	t.Setenv("CODEX2API_POLICY_TARGETS", "")

	const root = "01a06040-0000-7000-8000-000000000001"
	const turn = "01a06040-0000-7000-8000-000000000002"
	const body = `{"model":"gpt-6.1-sol","stream":true,"input":[{"type":"message","role":"user","content":"hello"}]}`
	run := func(key, requestID, mode string) (*httptest.ResponseRecorder, *deliveryBilling) {
		t.Helper()
		c, info := responsesFidelityContext(t, []byte(body), upstream.URL, false)
		c.Set("responses_websocket", false)
		rec := httptest.NewRecorder()
		writer, _ := gin.CreateTestContext(rec)
		c.Writer = writer.Writer
		if mode == "drop" || mode == "partial" {
			c.Writer = &deliveryFailureWriter{ResponseWriter: c.Writer, partial: mode == "partial"}
		}
		if mode == "disconnect" {
			c.Request = c.Request.WithContext(disconnected)
		}
		c.Request.Header.Set("X-Codex-Turn-Metadata", `{"session_id":"`+root+`","thread_id":"`+root+`","turn_id":"`+turn+`","request_kind":"turn","thread_source":"user"}`)
		c.Request.Header.Set("Session-Id", root)
		c.Request.Header.Set("X-Client-Request-Id", root)
		if key != "" {
			c.Request.Header.Set("Idempotency-Key", key)
		}
		req, e := helper.GetAndValidateResponsesRequest(c)
		require.NoError(t, e)
		bill := &deliveryBilling{}
		info.Request, info.IsStream, info.RequestId, info.UserId, info.TokenId, info.Billing, info.StartTime = req, true, requestID, 42, 7, bill, time.Now()
		info.UserQuota = 1000000000
		info.PriceData.ModelRatio, info.PriceData.CompletionRatio, info.PriceData.GroupRatioInfo.GroupRatio = 1, 1, 1
		failure := ResponsesHelper(c, info)
		if mode == "unverified" {
			require.NotNil(t, failure)
			require.Equal(t, http.StatusBadGateway, failure.StatusCode)
			require.True(t, types.IsSkipRetryError(failure))
		} else if mode == "duplicate" {
			require.NotNil(t, failure)
			require.Equal(t, http.StatusConflict, failure.StatusCode)
			require.True(t, types.IsSkipRetryError(failure))
		} else {
			require.Nil(t, failure)
		}
		require.Empty(t, rec.Header().Get(receipt))
		require.Empty(t, rec.Header().Get("Set-Cookie"))
		if mode == "drop" || mode == "disconnect" {
			require.Empty(t, rec.Body.Bytes())
			require.Equal(t, "skipped", info.StreamStatus.DeliverySnapshot().TerminalWrite)
		}
		return rec, bill
	}
	_, bill := run("retry-1", "first", "drop")
	assert.Equal(t, 1, bill.settlements)
	assert.Equal(t, 36, bill.charged)
	assert.Zero(t, bill.refunds)
	rec, bill := run("retry-1", "second", "receive")
	require.Equal(t, stream, rec.Body.String())
	assert.Equal(t, "gpt-6.1-sol", rec.Header().Get("OpenAI-Model"))
	assert.Equal(t, 1, bill.refunds)
	assert.Zero(t, bill.settlements)
	assert.Zero(t, bill.charged)
	require.Equal(t, int32(1), generated.Load())
	require.Equal(t, int32(1), acknowledged.Load())
	run("retry-1", "third", "duplicate")
	run("retry-2", "early-disconnect", "disconnect")
	rec, bill = run("retry-2", "early-retry", "receive")
	require.Equal(t, stream, rec.Body.String())
	assert.Equal(t, 1, bill.refunds)
	assert.Zero(t, bill.settlements)
	run("retry-3", "no-ack", "drop")
	rec, bill = run("retry-3", "unverified", "unverified")
	assert.Empty(t, rec.Body.Bytes())
	assert.Zero(t, bill.settlements)
	for _, mode := range []string{"partial", "receive", "keyless"} {
		k := "retry-" + mode
		if mode == "keyless" {
			k, mode = "", "drop"
		}
		run(k, "control-"+mode, mode)
		received, charged := run(k, "retry-"+mode, "receive")
		assert.Equal(t, 1, charged.settlements)
		assert.Zero(t, charged.refunds)
		assert.Contains(t, received.Body.String(), "response.completed")
	}
	assert.Equal(t, int32(9), generated.Load())
	assert.Equal(t, int32(3), acknowledged.Load())
	require.NoError(t, db.First(&user, 42).Error)
	assert.Equal(t, 9, user.RequestCount)
	assert.Equal(t, 9*36, user.UsedQuota)
}

package controller

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaychannel "github.com/QuantumNous/new-api/relay/channel"
	"github.com/QuantumNous/new-api/setting/config"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func wantsWindowRounds(r *http.Request) bool {
	meta, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("X-NewAPI-Policy-Meta"))
	return gjson.GetBytes(meta, "window_rounds").Bool()
}

func TestResponsesWebSocketWindowRenewal(t *testing.T) {
	const secret = "0123456789abcdef0123456789abcdef"
	sign := func(data string) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(data))
		return hex.EncodeToString(mac.Sum(nil))
	}
	for _, mode := range []string{"renew", "forged", "twice", "accepted"} {
		t.Run(mode, func(t *testing.T) {
			var quotes, calls atomic.Int32
			fixture := newResponsesWSBillingTest(t, `tier("base", p * 2)`, func(ws *websocket.Conn, r *http.Request) {
				for {
					_, raw, err := ws.ReadMessage()
					if err != nil {
						return
					}
					n := calls.Add(1)
					frame := gjson.GetBytes(raw, "__newapi_review")
					if !assert.True(t, wantsWindowRounds(r)) || !assert.NotEmpty(t, frame.Get("window_grant").Str) {
						return
					}
					if n == 1 || (n == 3 && mode == "renew") {
						if n == 3 {
							assert.Equal(t, int64(2), frame.Get("attempt").Int())
						}
						msg := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_%d","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":0,"total_tokens":10}}}`, n)
						if ws.WriteMessage(websocket.TextMessage, []byte(msg)) != nil {
							return
						}
						continue
					}
					if mode == "accepted" {
						if ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.created","response":{"id":"resp_started","status":"in_progress"}}`)) != nil {
							return
						}
					}
					proof := sign("window-retry-v1\n" + frame.Get("signature").Str)
					if mode == "forged" {
						proof = "untrusted"
					}
					msg := fmt.Sprintf(`{"type":"error","status":400,"error":{"code":"window_billing_refresh_required","message":"refresh","type":"invalid_request_error"},"__newapi_window_retry":"%s"}`, proof)
					if ws.WriteMessage(websocket.TextMessage, []byte(msg)) != nil {
						return
					}
				}
			})
			t.Setenv("CODEX2API_POLICY_ENABLED", "true")
			t.Setenv("CODEX2API_POLICY_SECRET", secret)
			t.Setenv("CODEX2API_POLICY_TARGETS", fixture.channel.GetBaseURL())
			require.NoError(t, config.GlobalConfig.LoadFromDB(map[string]string{"window_expansion_setting.policy": fmt.Sprintf(`{"enabled":true,"extra_limit":5,"multiplier":1.5,"multiplier_step":0.1,"channel_ids":[%d]}`, fixture.channel.Id)}))
			t.Cleanup(func() { relaychannel.InvalidateUserWindowBilling(fixture.user.Id) })
			fixture.httpUpstream = func(w http.ResponseWriter, r *http.Request) {
				meta, _ := base64.RawURLEncoding.DecodeString(r.Header.Get("X-NewAPI-Policy-Meta"))
				n := quotes.Add(1)
				grant := map[string]any{"id": fmt.Sprint(n), "root": "root", "confirmed": true, "multiplier": 1, "expires_at": time.Now().Add(time.Hour)}
				data, err := common.Marshal(map[string]any{"version": 1, "platform": gjson.GetBytes(meta, "platform_id").Str, "user_id": fmt.Sprint(fixture.user.Id), "root_fingerprint": gjson.GetBytes(meta, "root_session_fingerprint").Str, "grant": grant})
				if !assert.NoError(t, err) {
					return
				}
				payload := base64.RawURLEncoding.EncodeToString(data)
				fmt.Fprintf(w, `{"version":1,"ticket":"%s.%s"}`, payload, sign("codex2api-window-grant-v1\n"+payload))
			}
			const root = "01a06021-0000-7000-8000-000000000984"
			frame, err := common.Marshal(map[string]any{"type": "response.create", "model": "ws-billing", "input": "test", "client_metadata": map[string]string{"session_id": root, "thread_id": root, "window_id": root + ":10", "thread_source": "user", "request_kind": "turn"}})
			require.NoError(t, err)
			for round := 1; round <= 2; round++ {
				require.NoError(t, fixture.client.WriteMessage(websocket.TextMessage, frame))
				event := readResponsesWSTestEvent(t, fixture.client)
				if round == 1 || mode == "renew" {
					require.Equal(t, "response.completed", event["type"], event)
					continue
				}
				if mode == "accepted" {
					require.Equal(t, "response.created", event["type"], event)
					event = readResponsesWSTestEvent(t, fixture.client)
				}
				require.Equal(t, "error", event["type"], event)
				assert.NotContains(t, event, "__newapi_window_retry")
			}
			fixture.closeAndWait(t)
			assert.Equal(t, int32(1), fixture.connections.Load())
			if mode == "renew" || mode == "twice" {
				assert.Equal(t, int32(2), quotes.Load())
				assert.Equal(t, int32(3), calls.Load())
			} else {
				assert.Equal(t, int32(1), quotes.Load())
				assert.Equal(t, int32(2), calls.Load())
			}
			if mode == "renew" {
				assertResponsesWSAccounting(t, fixture, []int{10, 10})
			} else if mode == "accepted" {
				assertResponsesWSAccounting(t, fixture, []int{10, 0})
			} else {
				assertResponsesWSAccounting(t, fixture, []int{10})
			}
		})
	}
}

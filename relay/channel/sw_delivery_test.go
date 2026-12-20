package channel

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSWDeliveryConcurrentClaimsAndIsolation(t *testing.T) {
	store := swDeliveryStore{entries: make(map[[32]byte]*swPendingDelivery)}
	key := sha256.Sum256([]byte("operation A"))
	ready := store.begin(key)
	require.NotNil(t, ready)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := store.take(canceled, key, "raw")
	require.ErrorIs(t, err, context.Canceled)
	other := sha256.Sum256([]byte("operation B"))
	got, err := store.take(t.Context(), other, "raw")
	require.NoError(t, err)
	require.Nil(t, got)
	reply := &swPendingDelivery{original: "raw", events: []byte("synthetic text")}
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Go(func() {
			got, err := store.take(t.Context(), key, "raw")
			if err == nil {
				assert.Equal(t, reply, got)
			} else {
				assert.Nil(t, got)
			}
			results <- err
		})
	}
	require.True(t, store.finish(key, ready, reply))
	wg.Wait()
	close(results)
	claims := 0
	for err := range results {
		if err == nil {
			claims++
		} else {
			assert.ErrorIs(t, err, ErrSWDeliveryClaimed)
		}
	}
	assert.Equal(t, 1, claims)
	assert.Nil(t, store.begin(key))
	store.expire(key, reply.expires)
	next := store.begin(key)
	require.NotNil(t, next)
	require.False(t, store.finish(key, next, nil))
	got, err = store.take(t.Context(), key, "raw")
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestSWDeliveryDoesNotRetainUnsafeStreams(t *testing.T) {
	const start = `{"type":"response.created","response":{"id":"a","output":[]}}`
	const text = `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hello"}]}`
	const end = `{"type":"response.completed","response":{"id":"a","status":"completed","output":[` + text + `],"usage":{"input_tokens":1,"output_tokens":1}}}`
	for _, tc := range []struct{ name, event, payload string }{
		{"different SSE event", "response.function_call_arguments.done", `{"type":"response.output_text.delta","delta":"hi"}`},
		{"tool arguments", "", `{"type":"response.function_call_arguments.delta","delta":"arg"}`},
		{"tool followed by text", "", `{"type":"response.output_item.done","item":{"type":"function_call"}}`},
		{"tool in final", "", strings.Replace(end, text, `{"type":"web_search_call"}`, 1)},
		{"tool mixed with text", "", strings.Replace(end, text, text+`,{"type":"function_call"}`, 1)},
		{"refusal", "", strings.Replace(end, "output_text", "refusal", 1)},
		{"different response", "", strings.Replace(end, `"a"`, `"b"`, 1)},
		{"failed", "", strings.Replace(end, `"completed"`, `"failed"`, 1)},
		{"no usage", "", strings.Replace(end, "usage", "unknown", 1)},
		{"incomplete", "", strings.Replace(end, "response.completed", "response.incomplete", 1)},
		{"duplicate creation", "", start},
		{"invalid", "", `{"type":`},
		{"oversize", "", strings.Repeat("a", swDeliveryLimit+1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := swMissedStream{key: sha256.Sum256([]byte(t.Name()))}
			s.observe("response.created", start)
			t.Cleanup(func() { swDeliveries.finish(s.key, s.ready, nil) })
			s.observe(tc.event, tc.payload)
			s.observe("response.completed", end)
			assert.True(t, s.rejected)
			assert.Empty(t, s.events.Bytes())
		})
	}
}

func TestSWDeliveryBoundedRetention(t *testing.T) {
	store := swDeliveryStore{entries: make(map[[32]byte]*swPendingDelivery)}
	key := sha256.Sum256([]byte("large reply"))
	require.False(t, store.finish(key, store.begin(key), &swPendingDelivery{events: make([]byte, swDeliveryLimit+1)}))
	require.False(t, store.has(key))
	// Reuse one synthetic buffer to exercise the byte budget without
	// allocating an entire cache for this check.
	payload := make([]byte, swDeliveryLimit)
	var first [32]byte
	for n := 0; n < swDeliveryBudget/swDeliveryLimit; n++ {
		id := sha256.Sum256([]byte(fmt.Sprintf("reply-%d", n)))
		if n == 0 {
			first = id
		}
		require.True(t, store.finish(id, store.begin(id), &swPendingDelivery{original: "request", events: payload}))
	}
	require.False(t, store.finish(key, store.begin(key), &swPendingDelivery{original: "request", events: payload}))
	got, err := store.take(t.Context(), first, "request")
	require.NoError(t, err)
	require.NotNil(t, got)
	require.True(t, store.finish(key, store.begin(key), &swPendingDelivery{original: "request", events: payload}))
	store.Lock()
	store.entries[key].expires = time.Now().Add(-time.Minute)
	store.Unlock()
	got, err = store.take(t.Context(), key, "request")
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.False(t, store.has(key))
}

func TestSWDeliveryRequiresExactOperation(t *testing.T) {
	const root = "01a06040-0000-7000-8000-000000000001"
	const turn = "01a06040-0000-7000-8000-000000000002"
	const other = "01a06040-0000-7000-8000-000000000003"
	const standard = `{"input":"a","model":"m","stream":true}`
	attempt := func(tc string) *swDeliveryAttempt {
		t.Helper()
		raw := standard
		if tc == "equal length" {
			raw = strings.Replace(standard, `"a"`, `"b"`, 1)
		}
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", strings.NewReader(raw))
		c.Request.Header.Set("X-Client-Request-Id", root)
		c.Request.Header.Set("Idempotency-Key", "same operation")
		_, err := common.GetBodyStorage(c)
		require.NoError(t, err)
		t.Cleanup(func() { common.CleanupBodyStorage(c) })
		info := &relaycommon.RelayInfo{UserId: 5, TokenId: 7, IsStream: true, UsingGroup: "regular", RelayMode: relayconstant.RelayModeResponses, RelayFormat: types.RelayFormatOpenAIResponses,
			Request: &dto.OpenAIResponsesRequest{}, ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 9, ApiKey: "channel"}}
		native := newAPIPolicyRootSessionResolution{rootID: root, threadID: root, turnID: turn, state: "resolved"}
		meta := newAPIPolicyMeta{RequestKind: "turn", RootSessionID: root}
		binding := newAPIPolicyBinding{Secret: "fixture-only"}
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(standard)))
		switch tc {
		case "other key":
			c.Request.Header.Set("Idempotency-Key", "other")
		case "other token":
			info.TokenId++
		case "other user":
			info.UserId++
		case "other channel":
			info.ChannelId++
		case "key rotated":
			info.ApiKey = "rotated"
		case "group":
			info.UsingGroup = "split"
		case "other thread":
			native.threadID = other
		case "other turn":
			native.turnID = other
		case "other wire":
			digest = fmt.Sprintf("%x", sha256.Sum256([]byte("other wire")))
		case "policy":
			meta.Mode = "enforce"
		case "no key":
			c.Request.Header.Del("Idempotency-Key")
		case "per-call":
			c.Request.Header.Del("Idempotency-Key")
			c.Request.Header.Set("X-Codex-Inference-Call-Id", other)
		case "thread as call":
			c.Request.Header.Del("Idempotency-Key")
			c.Request.Header.Set("X-Codex-Inference-Call-Id", root)
		case "repeated":
			c.Request.Header.Add("Idempotency-Key", "other")
		case "ambiguous":
			native.turnLineageConflict = true
		case "missing turn":
			native.turnID = ""
		case "missing thread":
			native.threadID = ""
		case "prewarm":
			disabled := false
			info.Request = &dto.OpenAIResponsesRequest{Generate: &disabled}
		case "compaction":
			meta.RequestKind = "compaction"
		case "changed route":
			meta.RootSessionID = other
		}
		out, err := prepareSWDelivery(c, c.Request, info, binding, native, meta, digest)
		require.NoError(t, err)
		return out
	}
	noKey := attempt("no key")
	require.NotNil(t, noKey)
	assert.True(t, noKey.noRetryKey)
	assert.Nil(t, noKey.claim)
	for _, tc := range []string{"thread as call", "repeated", "ambiguous", "missing turn", "missing thread", "prewarm", "compaction", "changed route"} {
		assert.Nil(t, attempt(tc), tc)
	}
	orig := attempt("")
	require.NotNil(t, orig)
	saved := &swPendingDelivery{original: fmt.Sprintf("%x", sha256.Sum256([]byte(standard))), ticket: "synthetic", events: []byte("response")}
	ready := swDeliveries.begin(orig.key)
	require.True(t, swDeliveries.finish(orig.key, ready, saved))
	t.Cleanup(func() { swDeliveries.expire(orig.key, saved.expires) })
	for _, tc := range []string{"per-call", "equal length", "other key", "other token", "other user", "other channel", "key rotated", "group", "other thread", "other turn", "other wire", "policy"} {
		a := attempt(tc)
		require.NotNil(t, a, tc)
		assert.Nil(t, a.claim, tc)
	}
	assert.Equal(t, saved, attempt("").claim)
}

func TestSWDeliveryRejectsForgedAndExpiredAcknowledgment(t *testing.T) {
	for _, tc := range []string{"unbound", "invalid", "duplicate", "expired", "other user", "missing"} {
		t.Run(tc, func(t *testing.T) {
			const key = "bound"
			const secret = "0123456789abcdef0123456789abcdef"
			configurePolicyTest(t, []newAPIPolicyBinding{{Enabled: true, Target: "http://codex.local", CodexKeyFingerprint: fmt.Sprintf("%x", sha256.Sum256([]byte(key))), Secret: secret, PlatformID: "newapi"}})
			in := httptest.NewRequest("POST", "http://codex.local/v1/responses", nil)
			claim := &swPendingDelivery{ticket: "old", events: []byte("never expose"), expires: time.Now().Add(time.Minute)}
			a := &swDeliveryAttempt{body: "body", claim: claim}
			rc := newAPIPolicyRequestContext{RequestID: "new", UserID: 5, ChannelID: 9, Secret: secret, delivery: a}
			in = in.WithContext(context.WithValue(in.Context(), newAPIPolicyRequestContextKey{}, rc))
			info := &relaycommon.RelayInfo{UserId: 5, TokenId: 7, RequestId: "new", ChannelMeta: &relaycommon.ChannelMeta{ChannelId: 9, ApiKey: key}}
			resp := &http.Response{StatusCode: 204, Header: make(http.Header), Body: http.NoBody, Request: in}
			resp.Header.Set(swDeliveryHeader, newAPIHMAC(secret, "sw-delivery-v1\nnew\n5\n9\n7\nbody\nold"))
			switch tc {
			case "unbound":
				info.ApiKey = "unbound"
			case "invalid":
				resp.Header.Set(swDeliveryHeader, strings.Repeat("0", 64))
			case "duplicate":
				resp.Header[strings.ToLower(swDeliveryHeader)] = []string{"duplicate"}
			case "expired":
				claim.expires = time.Now().Add(-time.Minute)
			case "other user":
				info.UserId++
			case "missing":
				resp.Header.Del(swDeliveryHeader)
			}
			captureSWDelivery(resp, info)
			assert.Empty(t, resp.Header)
			assert.False(t, SWDeliveryRestored(resp))
			assert.True(t, SWDeliveryUnconfirmed(resp))
			raw, err := io.ReadAll(resp.Body)
			require.NoError(t, err)
			assert.Empty(t, raw)
		})
	}
}

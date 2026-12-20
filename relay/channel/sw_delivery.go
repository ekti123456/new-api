package channel

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/QuantumNous/new-api/common"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	relayconstant "github.com/QuantumNous/new-api/relay/constant"
	"github.com/QuantumNous/new-api/relaykit/dto"
	"github.com/QuantumNous/new-api/relaykit/types"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const (
	swDeliveryHeader = "X-Codex2API-Response-Receipt"
	swDeliveryTTL    = 8 * time.Minute
	swDeliveryLimit  = 256 << 10
	swDeliverySlots  = 128
	swDeliveryBudget = 8 << 20
)

var ErrSWDeliveryClaimed = errors.New("this undelivered response has already been claimed")
var swDeliveries = swDeliveryStore{entries: make(map[[32]byte]*swPendingDelivery)}

type swPendingDelivery struct {
	original string
	ticket   string
	headers  http.Header
	events   []byte
	expires  time.Time
	ready    chan struct{} // non-nil only while draining the first failed delivery
}

type swDeliveryStore struct {
	sync.Mutex
	entries map[[32]byte]*swPendingDelivery
	bytes   int
}

func (s *swDeliveryStore) begin(key [32]byte) chan struct{} {
	s.Lock()
	defer s.Unlock()
	if s.entries[key] != nil || len(s.entries) >= swDeliverySlots {
		return nil
	}
	ready := make(chan struct{})
	s.entries[key] = &swPendingDelivery{ready: ready}
	// Bound a reservation even if an adapter never reaches settlement.
	time.AfterFunc(30*time.Second, func() { s.finish(key, ready, nil) })
	return ready
}

func (s *swDeliveryStore) finish(key [32]byte, ready chan struct{}, reply *swPendingDelivery) bool {
	s.Lock()
	defer s.Unlock()
	if ready == nil || s.entries[key] == nil || s.entries[key].ready != ready {
		return false
	}
	defer close(ready)
	if reply == nil || len(reply.events) == 0 || len(reply.events) > swDeliveryLimit || s.bytes+len(reply.events) > swDeliveryBudget {
		delete(s.entries, key)
		return false
	}
	expires := time.Now().Add(swDeliveryTTL)
	reply.expires = expires
	s.entries[key] = reply
	s.bytes += len(reply.events)
	// Retain only a digest and deadline in the timer, never the stream.
	time.AfterFunc(swDeliveryTTL, func() { s.expire(key, expires) })
	return true
}

func (s *swDeliveryStore) expire(key [32]byte, expires time.Time) {
	s.Lock()
	defer s.Unlock()
	if current := s.entries[key]; current != nil && current.expires == expires {
		s.bytes -= len(current.events)
		delete(s.entries, key)
	}
}

func (s *swDeliveryStore) has(key [32]byte) bool {
	s.Lock()
	defer s.Unlock()
	return s.entries[key] != nil
}

func (s *swDeliveryStore) take(ctx context.Context, key [32]byte, original string) (*swPendingDelivery, error) {
	s.Lock()
	reply := s.entries[key]
	if reply != nil && reply.ready != nil {
		// Wait only for this exact operation, never under the cache lock.
		// Cap this at the scanner's existing disconnect grace period.
		s.Unlock()
		select {
		case <-reply.ready:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return nil, ErrSWDeliveryClaimed
		}
		s.Lock()
		reply = s.entries[key]
	}
	defer s.Unlock()
	if reply == nil {
		return nil, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if reply.ready != nil {
		return nil, ErrSWDeliveryClaimed
	}
	if !time.Now().Before(reply.expires) {
		s.bytes -= len(reply.events)
		delete(s.entries, key)
		return nil, nil
	}
	if original == "" || reply.original != original {
		return nil, nil
	}
	if len(reply.events) == 0 {
		return nil, ErrSWDeliveryClaimed
	}
	// A concurrent retry must not miss the entry and start another generation.
	s.entries[key] = &swPendingDelivery{expires: reply.expires, original: reply.original}
	s.bytes -= len(reply.events)
	return reply, nil
}

type swDeliveryAttempt struct {
	key           [32]byte
	body          string
	claim         *swPendingDelivery
	noRetryKey    bool
	verifiedOffer bool
	restored      bool
	missed        *swMissedStream
}

// Only a disconnected stream and a potential hit need a second digest.
// The ordinary signing path already hashes the entire outgoing request.
func swOriginalDigest(c *gin.Context, info *relaycommon.RelayInfo, wire string) string {
	if info.ResponsesHistory != nil && info.ResponsesHistory.PassThrough {
		return wire
	}
	value, _ := c.Get(common.KeyBodyStorage)
	storage, ok := value.(common.BodyStorage)
	if !ok || storage.Size() == 0 {
		return ""
	}
	digest, err := requestBodySHA256(nil, storage)
	if err != nil {
		return ""
	}
	return digest
}

// A thread ID (including X-Client-Request-Id) is never a retry key.
func prepareSWDelivery(c *gin.Context, req *http.Request, info *relaycommon.RelayInfo, binding newAPIPolicyBinding, native newAPIPolicyRootSessionResolution, meta newAPIPolicyMeta, digest string) (*swDeliveryAttempt, error) {
	if !info.IsStream || info.IsChannelTest || info.IsPlayground || info.RelayMode != relayconstant.RelayModeResponses ||
		info.RelayFormat != types.RelayFormatOpenAIResponses || info.TokenId <= 0 || info.ChannelId <= 0 ||
		req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/v1/responses") ||
		c.Request == nil || c.Request.URL.Path != "/v1/responses" || c.Request.Method != http.MethodPost ||
		meta.PassiveFeature != "" || meta.RequestKind != "turn" || native.state != newAPIPolicyRootSessionResolved ||
		native.rootID != meta.RootSessionID || native.turnLineageConflict || native.threadID == "" || native.turnID == "" ||
		c.GetBool(common.CodexProtocolCompactionKey) {
		return nil, nil
	}
	request, ok := info.Request.(*dto.OpenAIResponsesRequest)
	if !ok || request == nil || request.Generate != nil && !*request.Generate {
		return nil, nil
	}
	keys := c.Request.Header.Values("Idempotency-Key")
	calls := c.Request.Header.Values("X-Codex-Inference-Call-Id")
	if len(keys)+len(calls) == 0 {
		// Retain no frames. A verified SW offer can still explain a missed
		// delivery in the gateway log without disclosing a client identifier.
		return &swDeliveryAttempt{body: digest, noRetryKey: true}, nil
	}
	if len(keys) > 1 || len(calls) > 1 {
		return nil, nil
	}
	if len(keys) == 1 && (len(keys[0]) == 0 || len(keys[0]) > 256 || strings.TrimSpace(keys[0]) != keys[0] || strings.ContainsAny(keys[0], "\r\n\x00,")) {
		return nil, nil
	}
	if len(calls) == 1 {
		id, err := uuid.Parse(calls[0])
		if err != nil || id == uuid.Nil || id.String() == native.threadID || id.String() == native.turnID {
			return nil, nil
		}
	}
	// Window tickets renew independently. Both attempts still have to pass
	// the usual selected-channel and window checks at both gateways.
	meta.WindowGrant = ""
	meta.RootAccountWaitMillis = nil
	scope, err := common.Marshal([]any{info.UserId, info.TokenId, info.UsingGroup, info.TokenGroup, info.ChannelId,
		req.URL.String(), sha256.Sum256([]byte(info.ApiKey)), sha256.Sum256([]byte(info.TokenKey)), sha256.Sum256([]byte(binding.Secret)),
		native.threadID, native.turnID, native.windowID, meta, keys, calls, c.Request.Header.Values("X-Codex-Turn-State"),
		c.Request.Header.Values("X-Codex-Turn-Metadata"), c.Request.UserAgent(), digest})
	if err != nil {
		return nil, nil
	}
	attempt := &swDeliveryAttempt{key: sha256.Sum256(scope), body: digest}
	if swDeliveries.has(attempt.key) {
		attempt.claim, err = swDeliveries.take(c.Request.Context(), attempt.key, swOriginalDigest(c, info, digest))
	}
	return attempt, err
}

func swAttempt(resp *http.Response) *swDeliveryAttempt {
	if resp == nil || resp.Request == nil {
		return nil
	}
	ctx, _ := resp.Request.Context().Value(newAPIPolicyRequestContextKey{}).(newAPIPolicyRequestContext)
	return ctx.delivery
}

// Always strip the private hop header. Only a bound SW offer permits capture,
// and only a fresh signed 204 from the original socket permits redelivery.
func captureSWDelivery(resp *http.Response, info *relaycommon.RelayInfo) {
	var values []string
	for k, v := range resp.Header {
		if strings.EqualFold(k, swDeliveryHeader) {
			values = append(values, v...)
			delete(resp.Header, k)
		}
	}
	if len(values) != 1 || len(values[0]) != 64 || info == nil || info.ChannelMeta == nil || resp.Request == nil || resp.Request.URL == nil {
		return
	}
	ctx, _ := resp.Request.Context().Value(newAPIPolicyRequestContextKey{}).(newAPIPolicyRequestContext)
	d := ctx.delivery
	if d == nil || ctx.Secret == "" || ctx.RequestID == "" || ctx.RequestID != info.RequestId ||
		ctx.UserID != info.UserId || ctx.ChannelID != info.ChannelId || !IsCodex2APIPolicyDestination(resp.Request.URL.String(), info.ApiKey) ||
		resp.Header.Get("X-Codex2API-Policy-Violation") != "" {
		return
	}
	prior := ""
	switch resp.StatusCode {
	case http.StatusOK:
		if d.claim != nil || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			return
		}
	case http.StatusNoContent:
		if d.claim == nil || !time.Now().Before(d.claim.expires) {
			return
		}
		prior = d.claim.ticket
	default:
		return
	}
	signature := newAPIHMAC(ctx.Secret, fmt.Sprintf("sw-delivery-v1\n%s\n%d\n%d\n%d\n%s\n%s", ctx.RequestID, ctx.UserID, ctx.ChannelID, info.TokenId, d.body, prior))
	if !hmac.Equal([]byte(values[0]), []byte(signature)) {
		return
	}
	if d.claim == nil {
		d.verifiedOffer = true
		if !d.noRetryKey {
			d.missed = &swMissedStream{key: d.key, ticket: signature}
		}
		return
	}
	_ = resp.Body.Close()
	resp.StatusCode, resp.Status = http.StatusOK, "200 OK"
	resp.Body = io.NopCloser(bytes.NewReader(d.claim.events))
	resp.ContentLength = -1
	resp.Header.Del("Content-Length")
	resp.Header.Set("Content-Type", "text/event-stream")
	for k, v := range d.claim.headers {
		resp.Header[k] = v
	}
	d.restored = true
	d.claim = nil
}

func SWDeliveryRestored(resp *http.Response) bool {
	d := swAttempt(resp)
	return d != nil && d.restored
}

func SWDeliveryUnconfirmed(resp *http.Response) bool {
	d := swAttempt(resp)
	return d != nil && d.claim != nil && resp.StatusCode == http.StatusNoContent
}

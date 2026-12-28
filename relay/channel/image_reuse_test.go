package channel

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	appcommon "github.com/QuantumNous/new-api/common"
	"github.com/QuantumNous/new-api/pkg/imagewire"
	relaycommon "github.com/QuantumNous/new-api/relay/common"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestSignedImageRelayScopeAndMissRecovery(t *testing.T) {
	prior := relayImageSender
	testSender := imagewire.NewSender(1024, time.Minute)
	relayImageSender = func() *imagewire.Sender { return testSender }
	t.Cleanup(func() { relayImageSender = prior })
	const session = "01a06040-0000-7000-8000-000000000011"
	const peer = "https://gateway.example/v1/responses"
	data := []byte(`{"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,` + strings.Repeat("A", 8000) + `"}]}]}`)
	sum := fmt.Sprintf("%x", sha256.Sum256(data))
	meta := newAPIPolicyMeta{InstanceID: "instance", PlatformID: "test", TokenID: 31, ChannelID: 5, InstallationID: "a", ThreadSource: "user", RequestKind: "turn",
		RootSessionState: newAPIPolicyRootSessionResolved, RootSessionID: session, RootSessionFingerprint: "fp", RootSessionRelation: newAPIPolicyRootSessionRelationRoot}
	native := newAPIPolicyRootSessionResolution{rootID: session, threadID: session}
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(data))
	flow := appcommon.BeginTraffic(c)
	prepare := func(user int, m newAPIPolicyMeta, n newAPIPolicyRootSessionResolution, url string) (*imagewire.Plan, *http.Request) {
		body, size, closer, err := relaycommon.NewOutboundJSONBody(data)
		require.NoError(t, err)
		t.Cleanup(func() { _ = closer.Close() })
		req, err := http.NewRequest("POST", url, body)
		require.NoError(t, err)
		applyUpstreamContentLength(req, &relaycommon.RelayInfo{UpstreamRequestBodySize: size})
		req.Header.Set("X-NewAPI-Body-SHA256", sum)
		req.Header.Set("Authorization", "Bearer gateway-test")
		p := signedRelayImages(c, req, body, user, m, sum, n)
		ctx := context.WithValue(req.Context(), newAPIPolicyRequestContextKey{}, newAPIPolicyRequestContext{images: p})
		return p, req.WithContext(ctx)
	}
	commit := func(resp *http.Response, r *http.Request) {
		resp.Header.Set(imagewire.Stored, r.Header.Get(imagewire.Offer)+".124810163264abcd124810163264abcd")
	}
	exchange := func(req *http.Request, missing bool) (int64, int) {
		var upload int64
		attempts := 0
		resp, err := relayExchange(c, req, func(r *http.Request) (*http.Response, error) {
			attempts++
			raw, err := io.ReadAll(r.Body)
			require.NoError(t, err)
			_ = r.Body.Close()
			upload += int64(len(raw))
			require.Equal(t, int64(len(raw)), r.ContentLength)
			require.Equal(t, sum, r.Header.Get("X-NewAPI-Body-SHA256"))
			require.NotEmpty(t, r.Header.Get(imagewire.Offer))
			res := &http.Response{StatusCode: 200, Header: make(http.Header), ContentLength: 2, Body: io.NopCloser(strings.NewReader("ok"))}
			if r.Header.Get("Content-Encoding") != "" {
				require.Less(t, len(raw), 256)
				require.Equal(t, 1, attempts)
				if missing {
					res.Header.Set(imagewire.Missing, r.Header.Get(imagewire.Offer))
					res.StatusCode = 428
				}
			} else {
				require.True(t, bytes.Equal(raw, data))
				commit(res, r)
			}
			return res, nil
		})
		require.NoError(t, err)
		require.Equal(t, 200, resp.StatusCode)
		require.Empty(t, resp.Header.Get(imagewire.Stored))
		require.Empty(t, resp.Header.Get(imagewire.Missing))
		_, err = io.Copy(io.Discard, resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		return upload, attempts
	}
	first, r := prepare(7, meta, native, peer)
	require.NotNil(t, first)
	require.Nil(t, first.Wire())
	sent, attempts := exchange(r, false)
	require.Equal(t, 1, attempts)
	require.Equal(t, int64(len(data)), sent)
	for _, mutate := range []func(*newAPIPolicyMeta){
		func(m *newAPIPolicyMeta) { m.ChannelID++ }, func(m *newAPIPolicyMeta) { m.TokenID++ },
		func(m *newAPIPolicyMeta) { m.InstanceID = "different" }, func(m *newAPIPolicyMeta) { m.InstallationID = "b" },
	} {
		m := meta
		mutate(&m)
		cold, _ := prepare(7, m, native, peer)
		require.NotNil(t, cold)
		require.Nil(t, cold.Wire())
	}
	for _, mutate := range []func(*newAPIPolicyMeta){
		func(m *newAPIPolicyMeta) { m.SubagentKind = "worker" }, func(m *newAPIPolicyMeta) { m.UserSideChat = true },
		func(m *newAPIPolicyMeta) { m.RootSessionState = "" }, func(m *newAPIPolicyMeta) { m.IndependentRootVersion = 1 },
		func(m *newAPIPolicyMeta) { m.PassiveFeature = "title" }, func(m *newAPIPolicyMeta) { m.RequestKind = "system" },
	} {
		m := meta
		mutate(&m)
		plan, _ := prepare(7, m, native, peer)
		require.Nil(t, plan)
	}
	other, _ := prepare(8, meta, native, peer)
	require.Nil(t, other.Wire())
	invalid := native
	invalid.turnLineageConflict = true
	ambiguous, _ := prepare(7, meta, invalid, peer)
	require.Nil(t, ambiguous)
	plain, _ := prepare(7, meta, native, "http://gateway.example/v1/responses")
	require.Nil(t, plain)
	miss, r := prepare(7, meta, native, peer)
	small := int64(len(miss.Wire()))
	require.Positive(t, small)
	sent, attempts = exchange(r, true)
	require.Equal(t, 2, attempts)
	require.Equal(t, int64(len(data))+small, sent)
	require.Equal(t, int64(1), flow.Misses.Load())
	require.Zero(t, flow.ForwardSaved.Load())
	require.Zero(t, flow.Reused.Load())
	_, r = prepare(7, meta, native, peer)
	sent, attempts = exchange(r, false)
	require.Equal(t, 1, attempts)
	require.Equal(t, small, sent)
	require.Equal(t, int64(1), flow.Reused.Load())
	require.Equal(t, int64(len(data))-small, flow.ForwardSaved.Load())
	require.Equal(t, 2*(int64(len(data))+small), flow.UpstreamOut.Load())
	require.Equal(t, int64(8), flow.UpstreamIn.Load())
}

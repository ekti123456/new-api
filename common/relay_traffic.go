package common

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/gin-gonic/gin"
)

const trafficKey = "relay.traffic.v1"

// Traffic is request-local. Counters sit outside decompression, JSON parsing,
// signing and billing. A transport may still be reading a request on a
// different goroutine when its peer sends an early response.
type Traffic struct {
	AccessURL                                         string
	PendingCompression, CompressionSaved              atomic.Int64
	ClientIn, UpstreamOut, UpstreamIn, ClientOut      atomic.Int64
	RepeatedImages                                    atomic.Int64
	UploadSaved, ForwardSaved, Images, Reused, Misses atomic.Int64
	Session                                           string
	Route                                             string
	UserID                                            int
	WebSocket, ClientMiss                             bool
}

type trafficContextKey struct{}

// Attach one counter to the synthetic HTTP request for each response.create.
// The synthetic body must not be counted in addition to the original frame.
func WithWebSocketTraffic(ctx context.Context, t *Traffic) context.Context {
	t.WebSocket = true
	t.Route = "WS /v1/responses"
	return context.WithValue(ctx, trafficContextKey{}, t)
}

func BeginTraffic(c *gin.Context) *Traffic {
	// FullPath is the matched Gin template, never a raw path or query.
	t := &Traffic{AccessURL: TrafficOrigin(c.Request)}
	if route := c.FullPath(); route != "" && len(route) <= 144 && len(c.Request.Method) <= 12 {
		t.Route = c.Request.Method + " " + route
	}
	c.Set(trafficKey, t)
	c.Request.Body = MeasuredBody(c.Request.Body, &t.ClientIn)
	return t
}

func TrafficOrigin(req *http.Request) string {
	origin := GetRequestOrigin(req)
	if len(origin) > 272 {
		return ""
	}
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return ""
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

func RequestTraffic(c *gin.Context) *Traffic {
	if c == nil {
		return nil
	}
	v, _ := c.Get(trafficKey)
	t, _ := v.(*Traffic)
	if t == nil && c.Request != nil {
		t, _ = c.Request.Context().Value(trafficContextKey{}).(*Traffic)
	}
	return t
}

// Keep raw client identifiers, tokens and URLs out of the reporting table.
func (t *Traffic) SetSession(user, token int, session string) {
	if t == nil || user <= 0 {
		return
	}
	t.UserID = user
	session = strings.TrimSpace(session)
	if session == "" || len(session) > 256 {
		return
	}
	hash := sha256.Sum256([]byte(strconv.Itoa(user) + "/" + strconv.Itoa(token) + "/" + session))
	t.Session = hex.EncodeToString(hash[:12])
}

type measuredBody struct {
	io.ReadCloser
	n *atomic.Int64
}

func (r *measuredBody) Read(b []byte) (int, error) {
	n, err := r.ReadCloser.Read(b)
	r.n.Add(int64(n))
	return n, err
}
func MeasuredBody(body io.ReadCloser, n *atomic.Int64) io.ReadCloser {
	if body == nil || body == http.NoBody || n == nil {
		return body
	}
	return &measuredBody{body, n}
}

// MeteredClient is for dedicated clients that do not pass through the
// regular relay exchange. Clone the client so concurrent requests keep their
// own counters. Meter actual reads after request preparation and signing.
func (t *Traffic) MeteredClient(client *http.Client) *http.Client {
	if t == nil || client == nil {
		return client
	}
	clone := *client
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	clone.Transport = trafficTransport{base: base, traffic: t}
	return &clone
}

type trafficTransport struct {
	base    http.RoundTripper
	traffic *Traffic
}

func (m trafficTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	attempt := req.Clone(req.Context())
	attempt.Body = MeasuredBody(req.Body, &m.traffic.UpstreamOut)
	resp, err := m.base.RoundTrip(attempt)
	if resp != nil {
		resp.Body = MeasuredBody(resp.Body, &m.traffic.UpstreamIn)
	}
	return resp, err
}

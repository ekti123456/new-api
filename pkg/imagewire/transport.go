package imagewire

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"strings"
)

// SafeOrigin permits HTTPS and loopback-only development servers.
func SafeOrigin(req *http.Request) bool {
	if req == nil || req.URL == nil || req.URL.User != nil || req.URL.Host == "" {
		return false
	}
	return req.URL.Scheme == "https" || req.URL.Scheme == "http" && net.ParseIP(req.URL.Hostname()).IsLoopback()
}

// Exchange keeps the signed request immutable, including its full-body
// digest, until the receiver has acknowledged the lossless encoding.
func (p *Plan) Exchange(req *http.Request, send func(*http.Request) (*http.Response, error)) (*http.Response, bool, error) {
	if p == nil {
		resp, err := send(req)
		return resp, false, err
	}
	compact := p.wire != nil
	if compact {
		defer func() { p.wire = nil }()
	}
	missed := false
	for {
		attempt := req.Clone(req.Context())
		p.Header(attempt.Header)
		if p.wire != nil {
			attempt.Body = io.NopCloser(bytes.NewReader(p.wire))
			attempt.GetBody = nil
			attempt.ContentLength = int64(len(p.wire))
			attempt.TransferEncoding = nil
			attempt.Header.Del("Content-Length")
		}
		resp, err := send(attempt)
		if err == nil && !missed && p.RetryFull(resp) {
			if resp.Body != nil {
				// Count and release the peer's bounded pre-dispatch error.
				if resp.ContentLength > 0 && resp.ContentLength <= 4096 {
					_, _ = io.CopyN(io.Discard, resp.Body, resp.ContentLength)
				}
				_ = resp.Body.Close()
			}
			missed = true
			if cause := req.Context().Err(); cause != nil {
				_ = req.Body.Close()
				return nil, true, cause
			}
			continue
		}
		if compact && !missed {
			_ = req.Body.Close()
		}
		if resp != nil {
			if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
				p.Accept(resp.Header)
			}
			ClearHeaders(resp.Header)
		}
		return resp, missed, err
	}
}

// ClientScope accepts only explicit session identifiers. A conversation
// inferred from model input or a prompt cache key cannot grant access.
func ClientScope(h http.Header, identity ...string) Scope {
	session, thread := strings.TrimSpace(h.Get("Session-Id")), strings.TrimSpace(h.Get("Thread-Id"))
	alias := strings.TrimSpace(h.Get("Session_id"))
	if (session == "" && thread == "" && alias == "") || (alias != "" && session != "" && alias != session) ||
		len(h.Values("Authorization")) != 1 || strings.TrimSpace(h.Get("Authorization")) == "" {
		return Scope{}
	}
	fields := append([]string{"client", h.Get("Authorization")}, identity...)
	for _, name := range []string{"Session-Id", "Session_id", "Thread-Id", "X-Codex-Installation-Id", "X-Codex-Parent-Thread-Id", "X-OpenAI-Subagent"} {
		if len(h.Values(name)) > 1 || len(h.Get(name)) > 256 {
			return Scope{}
		}
		fields = append(fields, h.Get(name))
	}
	return NewScope(fields...)
}

// Transport is an optional client-side adapter for POST /v1/responses.
// Configure Origin explicitly, e.g. "https://gateway.example". A positive
// BufferLimit permits a loopback adapter to read a non-replayable body.
type Transport struct {
	Base        http.RoundTripper
	Origin      string
	Sender      *Sender
	BufferLimit int64
}

func (t *Transport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	if t.Sender == nil || !SafeOrigin(req) || req.Method != http.MethodPost || req.URL.Path != "/v1/responses" ||
		req.URL.Scheme+"://"+req.URL.Host != strings.TrimSuffix(t.Origin, "/") || (req.Host != "" && req.Host != req.URL.Host) ||
		req.Header.Get("Content-Encoding") != "" || req.ContentLength < minPart || req.ContentLength > maxBody ||
		req.Body == nil || len(req.Trailer) > 0 || req.Header.Get(Offer) != "" {
		return base.RoundTrip(req)
	}
	scope := ClientScope(req.Header, req.URL.Host)
	if scope == (Scope{}) {
		return base.RoundTrip(req)
	}
	var source io.ReadCloser
	var err error
	buffer := req.GetBody == nil
	if buffer {
		if req.ContentLength > t.BufferLimit {
			return base.RoundTrip(req)
		}
		source = req.Body
	} else {
		source, err = req.GetBody()
		if err != nil {
			return base.RoundTrip(req)
		}
	}
	raw := make([]byte, int(req.ContentLength))
	_, err = io.ReadFull(source, raw)
	_ = source.Close()
	if err != nil {
		if buffer {
			return nil, err
		}
		return base.RoundTrip(req)
	}
	if buffer {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(raw))
	}
	p := t.Sender.Prepare(scope, raw)
	resp, _, err := p.Exchange(req, base.RoundTrip)
	return resp, err
}

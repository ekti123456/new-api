// image-relay is an optional, loopback-only client for a single New API
// origin. It has no credentials or settings file. Each request supplies
// its own normal Authorization header and is authenticated by the gateway.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/QuantumNous/new-api/internal/responsefiles"
	"github.com/QuantumNous/new-api/pkg/imagewire"
)

func gateway(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || (u.EscapedPath() != "" && u.EscapedPath() != "/") {
		return nil, errors.New("provide one HTTPS origin without a path, query or credentials")
	}
	u.Path = ""
	return u, nil
}

func relayHandler(local string, origin *url.URL, base http.RoundTripper) http.Handler {
	transport := &imagewire.Transport{Base: base, Origin: origin.String(), Sender: imagewire.NewSender(8192, imagewire.Lifetime), BufferLimit: 48 << 20}
	// Buffer at most two uploads concurrently. Other requests still stream.
	slots := make(chan struct{}, 2)
	makeProxy := func(tr http.RoundTripper) *httputil.ReverseProxy {
		return &httputil.ReverseProxy{
			Rewrite: func(p *httputil.ProxyRequest) {
				p.SetURL(origin)
				imagewire.ClearHeaders(p.Out.Header)
				for _, name := range []string{"Cookie", "Proxy-Authorization", "X-Real-IP", "X-Original-URL", "X-Rewrite-URL"} {
					p.Out.Header.Del(name)
				}
			},
			Transport: tr, FlushInterval: -1,
			ModifyResponse: func(resp *http.Response) error {
				imagewire.ClearHeaders(resp.Header)
				resp.Header.Del("Set-Cookie")
				return nil
			},
			ErrorLog: log.New(io.Discard, "", 0),
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				http.Error(w, "Gateway unavailable", http.StatusBadGateway)
			},
		}
	}
	adapter, plain := makeProxy(transport), makeProxy(base)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(peer).IsLoopback() || r.Host != local || r.URL.IsAbs() || r.URL.User != nil ||
			r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" || r.URL.RawPath != "" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		path := r.URL.Path
		// Uploads keep their original multipart framing. Only delete a single
		// validated ID. File list, content and arbitrary paths stay private.
		files := path == "/v1/files" || path == "/files"
		id, deletePath := strings.CutPrefix(path, "/v1/files/")
		if !deletePath {
			id, deletePath = strings.CutPrefix(path, "/files/")
		}
		allowed := r.Method == http.MethodPost && (path == "/v1/responses" || path == "/v1/responses/compact") ||
			r.Method == http.MethodPost && files ||
			r.Method == http.MethodDelete && deletePath && responsefiles.ValidID(id) ||
			r.Method == http.MethodGet && (path == "/v1/models" || path == "/v1/responses" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket"))
		if !allowed {
			http.NotFound(w, r)
			return
		}
		if len(r.Header.Values("Authorization")) != 1 || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			http.Error(w, "Missing API authorization", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost && path == "/v1/responses" && r.Header.Get("Content-Encoding") == "" && r.ContentLength >= 4096 && r.ContentLength <= transport.BufferLimit {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
				adapter.ServeHTTP(w, r)
				return
			default:
			}
		}
		plain.ServeHTTP(w, r)
	})
}

func main() {
	address := flag.String("origin", "", "HTTPS origin of your New API gateway")
	port := flag.Int("port", 18470, "loopback port")
	flag.Parse()
	origin, err := gateway(*address)
	if err != nil {
		log.Fatal(err)
	}
	if *port < 1 || *port > 65535 {
		log.Fatal("invalid port")
	}
	local := net.JoinHostPort("127.0.0.1", strconv.Itoa(*port))
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil
	tr.DisableCompression = true
	server := &http.Server{Addr: local, Handler: relayHandler(local, origin, tr), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 5 * time.Minute, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10}
	fmt.Printf("http://%s/v1 -> %s/v1\n", local, origin.String())
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

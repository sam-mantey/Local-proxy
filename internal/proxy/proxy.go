// Package proxy implements LightProxy's intercepting HTTP/HTTPS proxy.
package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"lightproxy/internal/ca"
	"lightproxy/internal/httpmsg"
	"lightproxy/internal/sender"
)

// Exchange is the state of one request/response passing through the proxy.
type Exchange struct {
	Target   sender.Target
	Request  *httpmsg.Request
	Response *httpmsg.Response
	Start    time.Time
	Duration time.Duration
	Err      error
	// ReqEdited/RespEdited are set by hooks when the message was modified.
	ReqEdited  bool
	RespEdited bool
	// OrigRequest/OrigResponse are the messages as they were before the
	// edits (set together with ReqEdited/RespEdited).
	OrigRequest  []byte
	OrigResponse []byte
	// Truncated is set when the response body was too large to buffer and
	// only a prefix was captured.
	Truncated bool
	// InterceptResponse can be set by OnRequest to force response interception.
	InterceptResponse bool
	// RemoteIP is the address the request was sent to; ListenerPort is the
	// proxy listener that accepted it.
	RemoteIP     string
	ListenerPort int
	// ClientProto is the HTTP version of the client → LightProxy
	// connection, as negotiated (ALPN "h2" → "HTTP/2") or, for HTTP/1.x, as
	// written in the client's request line. It is captured before any hook
	// runs, so edits never change it.
	ClientProto string
	// UpstreamProto is the HTTP version LightProxy used towards the server
	// (the request line it sent). It differs from ClientProto when an HTTP/2
	// request was translated for an HTTP/1.1 upstream; empty if nothing was
	// sent upstream.
	UpstreamProto string
}

// Hooks connect the proxy to the rest of the application. All are optional.
type Hooks struct {
	// OnRequest runs before the request is sent upstream. It may replace
	// ex.Request. Returning false drops the request.
	OnRequest func(ctx context.Context, ex *Exchange) bool
	// WantResponse reports whether the response should be buffered and passed
	// to OnResponse (i.e. response interception is active for this exchange).
	WantResponse func(ex *Exchange) bool
	// OnResponse may replace ex.Response. Returning false drops it.
	OnResponse func(ctx context.Context, ex *Exchange) bool
	// OnComplete is called once the exchange is finished (also on errors).
	OnComplete func(ex *Exchange)
	// Passthrough reports whether TLS for host should be tunnelled untouched.
	Passthrough func(host string) bool
}

// Config for a Proxy.
type Config struct {
	CA      *ca.Authority
	Sender  *sender.Sender
	Hooks   Hooks
	MaxBody int64 // max buffered body size (request & response); larger responses stream
	Logger  *slog.Logger
	// HTTP2 offers HTTP/2 to clients: "h2" in the MITM TLS handshake (ALPN)
	// and cleartext HTTP/2 with prior knowledge. Without it every client is
	// held to HTTP/1.1.
	HTTP2 bool
}

// Proxy is an intercepting HTTP proxy server.
type Proxy struct {
	cfg Config

	mu       sync.Mutex
	ln       net.Listener
	conns    map[net.Conn]struct{}
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	addr     string
	selfPort int
}

// New creates a proxy (not yet listening).
func New(cfg Config) *Proxy {
	if cfg.MaxBody <= 0 {
		cfg.MaxBody = 32 << 20
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Proxy{cfg: cfg, conns: map[net.Conn]struct{}{}}
}

// Start listens on addr ("127.0.0.1:8080") and serves in the background.
func (p *Proxy) Start(addr string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln != nil {
		return errors.New("proxy already running")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	p.ln = ln
	p.addr = ln.Addr().String()
	if _, port, err := net.SplitHostPort(p.addr); err == nil {
		p.selfPort, _ = strconv.Atoi(port)
	}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.wg.Add(1)
	go p.acceptLoop(ln)
	p.cfg.Logger.Info("proxy listening", "addr", p.addr)
	return nil
}

// Addr returns the listening address, or "" if stopped.
func (p *Proxy) Addr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ln == nil {
		return ""
	}
	return p.addr
}

// Running reports whether the proxy is listening.
func (p *Proxy) Running() bool { return p.Addr() != "" }

// Stop closes the listener and all client connections.
func (p *Proxy) Stop() error {
	p.mu.Lock()
	ln := p.ln
	if ln == nil {
		p.mu.Unlock()
		return nil
	}
	p.ln = nil
	p.cancel()
	for c := range p.conns {
		c.Close()
	}
	p.mu.Unlock()
	err := ln.Close()
	p.wg.Wait()
	return err
}

func (p *Proxy) acceptLoop(ln net.Listener) {
	defer p.wg.Done()
	ctx := p.ctx
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			if errors.Is(err, net.ErrClosed) {
				return
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		p.track(c, true)
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			defer p.track(c, false)
			defer c.Close()
			defer func() {
				if r := recover(); r != nil {
					p.cfg.Logger.Error("proxy: panic in connection handler", "err", r)
				}
			}()
			p.serve(ctx, c, bufio.NewReaderSize(c, 32<<10), nil)
		}()
	}
}

func (p *Proxy) track(c net.Conn, add bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if add {
		p.conns[c] = struct{}{}
	} else {
		delete(p.conns, c)
	}
}

const clientIdle = 120 * time.Second

// serve handles HTTP requests on a client connection. fixed is the target for
// connections inside a CONNECT tunnel; nil for the outer proxy connection.
func (p *Proxy) serve(ctx context.Context, c net.Conn, br *bufio.Reader, fixed *sender.Target) {
	for {
		_ = c.SetReadDeadline(time.Now().Add(clientIdle))
		req, err := httpmsg.ReadRequestHead(br)
		if err != nil {
			if !isClosedErr(err) {
				p.cfg.Logger.Debug("proxy: read request", "err", err)
				if errors.Is(err, httpmsg.ErrMalformed) || errors.Is(err, httpmsg.ErrHeaderTooLarge) {
					writeSimple(c, 400, "Bad Request", err.Error(), true)
				}
			}
			return
		}
		_ = c.SetReadDeadline(time.Time{})
		if p.cfg.HTTP2 && isH2Preface(req) {
			// Cleartext HTTP/2 with prior knowledge: "PRI * HTTP/2.0" plus
			// a blank line has been read; "SM\r\n\r\n" completes the preface.
			rest := make([]byte, len(h2PrefaceTail))
			if _, err := io.ReadFull(br, rest); err != nil || string(rest) != h2PrefaceTail {
				return
			}
			p.serveH2(ctx, c, br, fixed)
			return
		}
		if fixed == nil && req.Method == "CONNECT" {
			p.handleConnect(ctx, c, br, req)
			return
		}
		if !p.handleRequest(ctx, c, br, req, fixed) {
			return
		}
	}
}

func isClosedErr(err error) bool {
	if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "connection reset") || strings.Contains(s, "broken pipe")
}

func splitHostPortDefault(hp string, def int) (string, int, error) {
	host, ps, err := net.SplitHostPort(hp)
	if err != nil {
		// no port
		return strings.Trim(hp, "[]"), def, nil
	}
	port, err := strconv.Atoi(ps)
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("invalid port %q", ps)
	}
	return host, port, nil
}

func (p *Proxy) handleConnect(ctx context.Context, c net.Conn, br *bufio.Reader, req *httpmsg.Request) {
	host, port, err := splitHostPortDefault(req.Target, 443)
	if err != nil || host == "" {
		writeSimple(c, 400, "Bad Request", "invalid CONNECT target", true)
		return
	}
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if p.cfg.Hooks.Passthrough != nil && p.cfg.Hooks.Passthrough(host) {
		p.tunnel(ctx, c, br, net.JoinHostPort(host, strconv.Itoa(port)))
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(clientIdle))
	first, err := br.Peek(1)
	if err != nil {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	if first[0] != 0x16 { // not a TLS handshake: plain HTTP inside the tunnel
		p.serve(ctx, c, br, &sender.Target{Host: host, Port: port})
		return
	}
	alpn := []string{"http/1.1"}
	if p.cfg.HTTP2 {
		alpn = []string{"h2", "http/1.1"}
	}
	tc := tls.Server(&prefixConn{Conn: c, r: br}, &tls.Config{
		NextProtos: alpn,
		MinVersion: tls.VersionTLS10,
		GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := hello.ServerName
			if name == "" {
				name = host
			}
			return p.cfg.CA.LeafFor(name)
		},
	})
	hctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	err = tc.HandshakeContext(hctx)
	cancel()
	if err != nil {
		p.cfg.Logger.Debug("proxy: client TLS handshake failed (is the LightProxy CA trusted?)", "host", host, "err", err)
		return
	}
	target := sender.Target{Host: host, Port: port, TLS: true}
	// Prefer SNI as the upstream host when CONNECT used an IP address.
	if sni := tc.ConnectionState().ServerName; sni != "" && net.ParseIP(host) != nil {
		target.Host = sni
	}
	if tc.ConnectionState().NegotiatedProtocol == "h2" {
		br := bufio.NewReaderSize(tc, 32<<10)
		preface := make([]byte, len(h2ClientPreface))
		_ = tc.SetReadDeadline(time.Now().Add(clientIdle))
		if _, err := io.ReadFull(br, preface); err != nil || string(preface) != h2ClientPreface {
			p.cfg.Logger.Debug("proxy: bad HTTP/2 client preface", "host", host, "err", err)
			return
		}
		_ = tc.SetReadDeadline(time.Time{})
		p.serveH2(ctx, tc, br, &target)
		return
	}
	p.serve(ctx, tc, bufio.NewReaderSize(tc, 32<<10), &target)
}

// tunnel blindly relays bytes between client and addr.
func (p *Proxy) tunnel(ctx context.Context, c net.Conn, br *bufio.Reader, addr string) {
	d := net.Dialer{Timeout: 30 * time.Second}
	up, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return
	}
	relay(c, br, up, bufio.NewReader(up))
}

// relay copies in both directions until either side closes.
func relay(a net.Conn, ar io.Reader, b net.Conn, brd io.Reader) {
	_ = a.SetDeadline(time.Time{})
	_ = b.SetDeadline(time.Time{})
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(b, ar); closeWrite(b); done <- struct{}{} }()
	go func() { _, _ = io.Copy(a, brd); closeWrite(a); done <- struct{}{} }()
	<-done
	// Give the other direction a moment to flush, then tear down.
	t := time.NewTimer(2 * time.Second)
	select {
	case <-done:
	case <-t.C:
	}
	t.Stop()
	a.Close()
	b.Close()
}

func closeWrite(c net.Conn) {
	type cw interface{ CloseWrite() error }
	if x, ok := c.(cw); ok {
		_ = x.CloseWrite()
	}
}

type prefixConn struct {
	net.Conn
	r io.Reader
}

func (p *prefixConn) Read(b []byte) (int, error) { return p.r.Read(b) }

// resolveTarget determines where a request goes and rewrites the request to
// origin-form.
func (p *Proxy) resolveTarget(req *httpmsg.Request, fixed *sender.Target) (sender.Target, bool, error) {
	if fixed != nil {
		t := *fixed
		if strings.HasPrefix(req.Target, "http://") || strings.HasPrefix(req.Target, "https://") {
			req.Target = (&httpmsg.Request{Target: req.Target}).Path()
		}
		return t, false, nil
	}
	if strings.HasPrefix(req.Target, "http://") || strings.HasPrefix(req.Target, "https://") {
		u, err := url.Parse(req.Target)
		if err != nil || u.Host == "" {
			return sender.Target{}, false, fmt.Errorf("invalid request URL")
		}
		t := sender.Target{TLS: u.Scheme == "https"}
		def := 80
		if t.TLS {
			def = 443
		}
		t.Host, t.Port, err = splitHostPortDefault(u.Host, def)
		if err != nil {
			return sender.Target{}, false, err
		}
		req.Target = req.Path()
		if !req.Headers.Has("Host") {
			req.Headers = append(httpmsg.Headers{{Name: "Host", Value: u.Host}}, req.Headers...)
		}
		return t, false, nil
	}
	// Origin-form sent directly to the proxy port: serve the built-in page.
	return sender.Target{}, true, nil
}

// handleRequest processes one request. It returns false if the client
// connection must be closed afterwards.
func (p *Proxy) handleRequest(ctx context.Context, c net.Conn, br *bufio.Reader, req *httpmsg.Request, fixed *sender.Target) bool {
	// An HTTP/1.x connection: the version is the one in the request line.
	clientProto := httpmsg.NormalizeProto(req.Proto)
	clientClose := req.Headers.HasToken("Connection", "close") ||
		req.Headers.HasToken("Proxy-Connection", "close") ||
		(req.Proto == "HTTP/1.0" && !req.Headers.HasToken("Connection", "keep-alive") && !req.Headers.HasToken("Proxy-Connection", "keep-alive"))

	if req.Headers.HasToken("Expect", "100-continue") {
		_, _ = io.WriteString(c, "HTTP/1.1 100 Continue\r\n\r\n")
		req.Headers = req.Headers.Del("Expect")
	}
	wasChunked := req.Headers.HasToken("Transfer-Encoding", "chunked")
	body, err := httpmsg.ReadAllLimited(httpmsg.RequestBodyReader(br, req), p.cfg.MaxBody)
	if err != nil {
		if err == httpmsg.ErrBodyTooLarge {
			writeSimple(c, 413, "Payload Too Large", "request body exceeds LightProxy's buffer limit", true)
		} else {
			writeSimple(c, 400, "Bad Request", err.Error(), true)
		}
		return false
	}
	req.Body = body
	if wasChunked {
		req.Headers = req.Headers.Del("Transfer-Encoding").Set("Content-Length", strconv.Itoa(len(body)))
	}

	target, local, err := p.resolveTarget(req, fixed)
	if err != nil {
		writeSimple(c, 400, "Bad Request", err.Error(), true)
		return false
	}
	if fixed == nil {
		req.Headers = req.Headers.Del("Proxy-Connection").Del("Proxy-Authorization")
	}
	if local || p.isSelf(target) {
		return p.serveLocal(c, req) && !clientClose
	}

	ex := &Exchange{Target: target, Request: req, Start: time.Now(), ListenerPort: p.selfPort, ClientProto: clientProto}
	completed := false
	complete := func() {
		if completed {
			return
		}
		completed = true
		if ex.Duration == 0 {
			ex.Duration = time.Since(ex.Start)
		}
		if p.cfg.Hooks.OnComplete != nil {
			p.cfg.Hooks.OnComplete(ex)
		}
	}
	defer complete()

	if p.cfg.Hooks.OnRequest != nil && !p.cfg.Hooks.OnRequest(ctx, ex) {
		ex.Err = errDropped
		writeSimple(c, 403, "Forbidden", "Request dropped by LightProxy", true)
		return false
	}
	req = ex.Request
	ex.Start = time.Now()
	upClose := clientClose || req.Headers.HasToken("Connection", "close")
	isUpgrade := req.Headers.Has("Upgrade") && req.Headers.HasToken("Connection", "upgrade")

	// A request edited into HTTP/2 form while intercepted is translated,
	// like requests arriving over HTTP/2.
	up := req.ToHTTP1()
	ex.UpstreamProto = httpmsg.NormalizeProto(up.Proto)
	xch, err := p.cfg.Sender.RoundTrip(ctx, target, up.Bytes(), up.Method, upClose)
	if err != nil {
		ex.Err = err
		writeSimple(c, 502, "Bad Gateway", "LightProxy could not reach "+target.Addr()+": "+err.Error(), true)
		return false
	}
	ex.Response = xch.Response
	ex.RemoteIP = xch.RemoteIP

	// Protocol upgrade (WebSocket): relay raw frames.
	if xch.Response.StatusCode == 101 && isUpgrade {
		ex.Duration = time.Since(ex.Start)
		if _, err := c.Write(xch.Response.Head()); err != nil {
			xch.Close(false)
			return false
		}
		xch.Detach()
		uc, ubr := xch.Conn()
		cr := io.Reader(br)
		if br.Buffered() == 0 {
			cr = c
		}
		complete() // record now; relaying can last for a long time
		relay(c, cr, uc, ubr)
		return false
	}

	wantResp := p.cfg.Hooks.WantResponse != nil && p.cfg.Hooks.WantResponse(ex)
	streamable := isStreamingType(xch.Response) && !wantResp

	if streamable || (xch.Kind == httpmsg.BodyLength && xch.Length > p.cfg.MaxBody && !wantResp) {
		return p.streamResponse(c, ex, xch, nil, clientClose)
	}

	respBody, err := httpmsg.ReadAllLimited(xch.Body, p.cfg.MaxBody)
	if err == httpmsg.ErrBodyTooLarge {
		// Too big to buffer: stream it, recording only the prefix.
		return p.streamResponse(c, ex, xch, respBody, clientClose)
	}
	if err != nil {
		xch.Close(false)
		ex.Err = fmt.Errorf("reading upstream response: %w", err)
		writeSimple(c, 502, "Bad Gateway", ex.Err.Error(), true)
		return false
	}
	xch.Close(true)
	ex.Duration = time.Since(ex.Start)
	resp := xch.Response
	resp.Body = respBody
	if xch.Kind == httpmsg.BodyChunked || xch.Kind == httpmsg.BodyUntilClose {
		resp.Headers = resp.Headers.Del("Transfer-Encoding").Set("Content-Length", strconv.Itoa(len(respBody)))
	}
	ex.Response = resp

	if wantResp && p.cfg.Hooks.OnResponse != nil {
		if !p.cfg.Hooks.OnResponse(ctx, ex) {
			ex.Err = errDropped
			return false // close without answering, like a dropped packet
		}
		resp = ex.Response
	}

	out := *resp
	out.Headers = append(httpmsg.Headers(nil), resp.Headers...)
	if clientClose {
		out.Headers = out.Headers.Set("Connection", "close")
	} else if out.Headers.HasToken("Connection", "close") {
		// Upstream closing its connection does not mean we close ours.
		out.Headers = out.Headers.Del("Connection")
	}
	if _, err := c.Write(out.Bytes()); err != nil {
		return false
	}
	return !clientClose
}

var errDropped = errors.New("dropped by user")

// IsDropped reports whether an exchange was dropped by a hook.
func IsDropped(err error) bool { return errors.Is(err, errDropped) }

func isStreamingType(r *httpmsg.Response) bool {
	mt := httpmsg.MediaType(r.Headers.Get("Content-Type"))
	return mt == "text/event-stream" || strings.HasPrefix(mt, "video/") || strings.HasPrefix(mt, "audio/") ||
		mt == "application/grpc" || mt == "application/x-ndjson"
}

const captureLimit = 1 << 20 // bytes of streamed bodies kept for history

// streamResponse relays the response body without buffering it. prefix holds
// body bytes already read.
func (p *Proxy) streamResponse(c net.Conn, ex *Exchange, xch *sender.Exchange, prefix []byte, clientClose bool) bool {
	resp := xch.Response
	head := *resp
	head.Headers = append(httpmsg.Headers(nil), resp.Headers...)
	closeAfter := clientClose || xch.Kind == httpmsg.BodyUntilClose
	if closeAfter {
		head.Headers = head.Headers.Set("Connection", "close")
	}
	capture := &limitedBuffer{max: captureLimit}
	capture.Write(prefix)
	ok := func() bool {
		if _, err := c.Write(head.Head()); err != nil {
			return false
		}
		var w io.Writer = c
		var cw httpmsg.ChunkedWriter
		if xch.Kind == httpmsg.BodyChunked {
			cw = httpmsg.ChunkedWriter{W: c}
			w = cw
		}
		if len(prefix) > 0 {
			if _, err := w.Write(prefix); err != nil {
				return false
			}
		}
		if _, err := io.Copy(io.MultiWriter(w, capture), xch.Body); err != nil {
			if !(xch.Kind == httpmsg.BodyUntilClose && isClosedErr(err)) {
				ex.Err = err
				return false
			}
		}
		if xch.Kind == httpmsg.BodyChunked {
			if err := cw.Close(); err != nil {
				return false
			}
		}
		return true
	}()
	xch.Close(ok && xch.Kind != httpmsg.BodyUntilClose)
	ex.Duration = time.Since(ex.Start)
	r := *resp
	r.Body = capture.Bytes()
	ex.Response = &r
	ex.Truncated = capture.truncated || len(prefix) > 0
	return ok && !closeAfter
}

type limitedBuffer struct {
	buf       []byte
	max       int
	truncated bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	room := l.max - len(l.buf)
	if room <= 0 {
		if len(p) > 0 {
			l.truncated = true
		}
		return len(p), nil
	}
	if len(p) > room {
		l.buf = append(l.buf, p[:room]...)
		l.truncated = true
		return len(p), nil
	}
	l.buf = append(l.buf, p...)
	return len(p), nil
}

func (l *limitedBuffer) Bytes() []byte { return l.buf }

func (p *Proxy) isSelf(t sender.Target) bool {
	if t.Host == "lightproxy" || t.Host == "lightproxy.local" {
		return true
	}
	if t.Port != p.selfPort {
		return false
	}
	if t.Host == "localhost" {
		return true
	}
	ip := net.ParseIP(t.Host)
	return ip != nil && ip.IsLoopback()
}

func writeSimple(w io.Writer, code int, reason, msg string, closeConn bool) {
	_, _ = w.Write(simpleResponse(code, reason, msg, closeConn).Bytes())
}

// simpleResponse is a short plain-text answer generated by LightProxy.
func simpleResponse(code int, reason, msg string, closeConn bool) *httpmsg.Response {
	body := msg + "\n"
	conn := "keep-alive"
	if closeConn {
		conn = "close"
	}
	return &httpmsg.Response{Proto: httpmsg.ProtoHTTP11, StatusCode: code, Reason: reason, Body: []byte(body), Headers: httpmsg.Headers{
		{Name: "Content-Type", Value: "text/plain; charset=utf-8"},
		{Name: "Content-Length", Value: strconv.Itoa(len(body))},
		{Name: "Connection", Value: conn},
		{Name: "X-LightProxy", Value: "1"},
	}}
}

// Package sender delivers raw HTTP/1.x requests to a target over TCP or TLS
// with keep-alive connection pooling and optional upstream proxy chaining.
package sender

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	"lightproxy/internal/httpmsg"
)

// Target identifies the origin server.
type Target struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	TLS  bool   `json:"tls"`
}

func (t Target) Addr() string { return net.JoinHostPort(t.Host, strconv.Itoa(t.Port)) }

func (t Target) key() string { return fmt.Sprintf("%s|%v", t.Addr(), t.TLS) }

// Scheme returns "https" or "http".
func (t Target) Scheme() string {
	if t.TLS {
		return "https"
	}
	return "http"
}

// Options configure a Sender.
type Options struct {
	Timeout       time.Duration // dial + idle read timeout
	UpstreamProxy string        // "", "http://host:port", "socks5://host:port"
	MaxIdlePerKey int
}

// Sender sends raw requests. It is safe for concurrent use.
type Sender struct {
	mu   sync.Mutex
	opts Options
	idle map[string][]*pconn
}

type pconn struct {
	net.Conn
	br       *bufio.Reader
	lastUsed time.Time
	timeout  time.Duration
}

// Read extends the deadline before every read, implementing an idle timeout.
func (c *pconn) Read(p []byte) (int, error) {
	if c.timeout > 0 {
		_ = c.Conn.SetReadDeadline(time.Now().Add(c.timeout))
	}
	return c.Conn.Read(p)
}

// New creates a Sender.
func New(opts Options) *Sender {
	if opts.Timeout <= 0 {
		opts.Timeout = 60 * time.Second
	}
	if opts.MaxIdlePerKey <= 0 {
		opts.MaxIdlePerKey = 6
	}
	s := &Sender{opts: opts, idle: map[string][]*pconn{}}
	return s
}

// SetOptions updates options; existing idle connections are dropped.
func (s *Sender) SetOptions(opts Options) {
	if opts.Timeout <= 0 {
		opts.Timeout = 60 * time.Second
	}
	if opts.MaxIdlePerKey <= 0 {
		opts.MaxIdlePerKey = 6
	}
	s.mu.Lock()
	s.opts = opts
	old := s.idle
	s.idle = map[string][]*pconn{}
	s.mu.Unlock()
	for _, l := range old {
		for _, c := range l {
			c.Close()
		}
	}
}

func (s *Sender) options() Options {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opts
}

// CloseIdle closes all idle connections.
func (s *Sender) CloseIdle() { s.SetOptions(s.options()) }

func (s *Sender) getIdle(key string) *pconn {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.idle[key]
	for len(l) > 0 {
		c := l[len(l)-1]
		l = l[:len(l)-1]
		if time.Since(c.lastUsed) < 90*time.Second {
			s.idle[key] = l
			return c
		}
		c.Close()
	}
	delete(s.idle, key)
	return nil
}

func (s *Sender) putIdle(key string, c *pconn) {
	c.lastUsed = time.Now()
	_ = c.Conn.SetDeadline(time.Time{})
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.idle[key]) >= s.opts.MaxIdlePerKey {
		c.Close()
		return
	}
	s.idle[key] = append(s.idle[key], c)
}

func (s *Sender) dial(ctx context.Context, t Target) (*pconn, error) {
	opts := s.options()
	d := &net.Dialer{Timeout: opts.Timeout, KeepAlive: 30 * time.Second}
	var conn net.Conn
	var err error
	switch {
	case opts.UpstreamProxy == "":
		conn, err = d.DialContext(ctx, "tcp", t.Addr())
	default:
		conn, err = dialViaProxy(ctx, d, opts.UpstreamProxy, t.Addr())
	}
	if err != nil {
		return nil, err
	}
	if t.TLS {
		cfg := &tls.Config{
			InsecureSkipVerify: true, // intercepting proxy: we inspect, the user decides trust
			NextProtos:         []string{"http/1.1"},
			MinVersion:         tls.VersionTLS10,
		}
		if net.ParseIP(t.Host) == nil {
			cfg.ServerName = t.Host
		}
		tc := tls.Client(conn, cfg)
		hctx, cancel := context.WithTimeout(ctx, opts.Timeout)
		defer cancel()
		if err := tc.HandshakeContext(hctx); err != nil {
			conn.Close()
			return nil, fmt.Errorf("tls handshake with %s: %w", t.Addr(), err)
		}
		conn = tc
	}
	pc := &pconn{Conn: conn, timeout: opts.Timeout}
	pc.br = bufio.NewReaderSize(pc, 32<<10)
	return pc, nil
}

func dialViaProxy(ctx context.Context, d *net.Dialer, proxyURL, addr string) (net.Conn, error) {
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("bad upstream proxy: %w", err)
	}
	switch u.Scheme {
	case "socks5", "socks5h":
		var auth *proxy.Auth
		if u.User != nil {
			p, _ := u.User.Password()
			auth = &proxy.Auth{User: u.User.Username(), Password: p}
		}
		sd, err := proxy.SOCKS5("tcp", u.Host, auth, d)
		if err != nil {
			return nil, err
		}
		if cd, ok := sd.(proxy.ContextDialer); ok {
			return cd.DialContext(ctx, "tcp", addr)
		}
		return sd.Dial("tcp", addr)
	case "http", "":
		conn, err := d.DialContext(ctx, "tcp", u.Host)
		if err != nil {
			return nil, err
		}
		req := "CONNECT " + addr + " HTTP/1.1\r\nHost: " + addr + "\r\n"
		if u.User != nil {
			p, _ := u.User.Password()
			req += "Proxy-Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+p)) + "\r\n"
		}
		req += "\r\n"
		_ = conn.SetDeadline(time.Now().Add(d.Timeout))
		if _, err := io.WriteString(conn, req); err != nil {
			conn.Close()
			return nil, err
		}
		br := bufio.NewReader(conn)
		resp, err := httpmsg.ReadResponseHead(br)
		if err != nil {
			conn.Close()
			return nil, fmt.Errorf("upstream proxy: %w", err)
		}
		if resp.StatusCode != 200 {
			conn.Close()
			return nil, fmt.Errorf("upstream proxy CONNECT failed: %d %s", resp.StatusCode, resp.Reason)
		}
		_ = conn.SetDeadline(time.Time{})
		if br.Buffered() > 0 {
			conn.Close()
			return nil, errors.New("upstream proxy sent unexpected data after CONNECT")
		}
		return conn, nil
	default:
		return nil, fmt.Errorf("unsupported upstream proxy scheme %q", u.Scheme)
	}
}

// Exchange is an in-flight response whose body may be streamed.
type Exchange struct {
	Response *httpmsg.Response // head only; Body is nil
	Kind     httpmsg.BodyKind
	Length   int64
	Body     io.Reader // de-chunked body
	Reused   bool
	Start    time.Time
	TTFB     time.Duration
	RemoteIP string // address actually connected to (the upstream proxy's, if one is set)

	conn     *pconn
	key      string
	s        *Sender
	reusable bool
	once     sync.Once
}

// Conn exposes the underlying connection (used for protocol upgrades).
func (e *Exchange) Conn() (net.Conn, *bufio.Reader) { return e.conn, e.conn.br }

// Close releases the connection. If the body was fully consumed and the
// connection is reusable it is returned to the pool.
func (e *Exchange) Close(bodyConsumed bool) {
	e.once.Do(func() {
		if bodyConsumed && e.reusable {
			e.s.putIdle(e.key, e.conn)
			return
		}
		e.conn.Close()
	})
}

// Detach hands ownership of the connection to the caller (e.g. WebSocket).
func (e *Exchange) Detach() { e.once.Do(func() {}) }

// RoundTrip writes raw request bytes and reads the response head. method is
// needed to know whether the response carries a body.
func (s *Sender) RoundTrip(ctx context.Context, t Target, raw []byte, method string, closeAfter bool) (*Exchange, error) {
	key := t.key()
	for attempt := 0; attempt < 2; attempt++ {
		var c *pconn
		reused := false
		if attempt == 0 {
			c = s.getIdle(key)
			reused = c != nil
		}
		if c == nil {
			var err error
			c, err = s.dial(ctx, t)
			if err != nil {
				return nil, err
			}
		}
		start := time.Now()
		_ = c.Conn.SetWriteDeadline(time.Now().Add(s.options().Timeout))
		if _, err := c.Conn.Write(raw); err != nil {
			c.Close()
			if reused {
				continue
			}
			return nil, err
		}
		_ = c.Conn.SetWriteDeadline(time.Time{})
		// Cancel the blocking read if ctx is cancelled.
		stop := context.AfterFunc(ctx, func() { _ = c.Conn.SetReadDeadline(time.Unix(1, 0)) })
		var resp *httpmsg.Response
		var err error
		for {
			resp, err = httpmsg.ReadResponseHead(c.br)
			// Skip interim 1xx responses except 101 Switching Protocols.
			if err == nil && resp.StatusCode >= 100 && resp.StatusCode < 200 && resp.StatusCode != 101 {
				continue
			}
			break
		}
		stop()
		if err != nil {
			c.Close()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if reused && (errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || isConnReset(err)) {
				continue
			}
			return nil, err
		}
		kind, length, body := httpmsg.ResponseBody(c.br, method, resp)
		reusable := !closeAfter && kind != httpmsg.BodyUntilClose && resp.StatusCode != 101 &&
			!resp.Headers.HasToken("Connection", "close") &&
			!(resp.Proto == "HTTP/1.0" && !resp.Headers.HasToken("Connection", "keep-alive"))
		return &Exchange{
			Response: resp, Kind: kind, Length: length, Body: body, Reused: reused,
			Start: start, TTFB: time.Since(start), RemoteIP: remoteIP(c.Conn),
			conn: c, key: key, s: s, reusable: reusable,
		}, nil
	}
	return nil, errors.New("sender: connection retry failed")
}

func isConnReset(err error) bool {
	s := err.Error()
	return strings.Contains(s, "connection reset") || strings.Contains(s, "broken pipe")
}

func remoteIP(c net.Conn) string {
	if a := c.RemoteAddr(); a != nil {
		if h, _, err := net.SplitHostPort(a.String()); err == nil {
			return h
		}
	}
	return ""
}

// Result is a fully buffered response.
type Result struct {
	Response *httpmsg.Response
	Duration time.Duration
	TTFB     time.Duration
	Reused   bool
	RemoteIP string
}

// Do sends a request and buffers the whole response (up to maxBody bytes).
func (s *Sender) Do(ctx context.Context, t Target, req *httpmsg.Request, maxBody int64) (*Result, error) {
	closeAfter := req.Headers.HasToken("Connection", "close")
	ex, err := s.RoundTrip(ctx, t, req.Bytes(), req.Method, closeAfter)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = ex.conn.Conn.SetReadDeadline(time.Unix(1, 0)) })
	body, err := httpmsg.ReadAllLimited(ex.Body, maxBody)
	stop()
	consumed := err == nil
	ex.Close(consumed && ex.Response.StatusCode != 101)
	if err != nil && err != httpmsg.ErrBodyTooLarge {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("reading response body: %w", err)
	}
	resp := ex.Response
	resp.Body = body
	if ex.Kind == httpmsg.BodyChunked {
		// Body is now de-chunked; make the stored message self-consistent.
		resp.Headers = resp.Headers.Del("Transfer-Encoding").Set("Content-Length", strconv.Itoa(len(body)))
	}
	return &Result{Response: resp, Duration: time.Since(ex.Start), TTFB: ex.TTFB, Reused: ex.Reused, RemoteIP: ex.RemoteIP}, nil
}

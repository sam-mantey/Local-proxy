package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/http2"

	"lightproxy/internal/intercept"
)

// protoOrigin is an HTTP/1.1-only server that reports what it received.
func protoOrigin(t *testing.T, useTLS bool) *httptest.Server {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(bytes.Repeat([]byte("x"), 5<<20))
		case "/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			for i := 0; i < 3; i++ {
				fmt.Fprintf(w, "data: %d\n\n", i)
				w.(http.Flusher).Flush()
			}
		default:
			b, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprintf(w, "proto=%s host=%s cookie=%s x=%s len=%d", r.Proto, r.Host, r.Header.Get("Cookie"), r.Header.Get("X-Test"), len(b))
		}
	})
	var s *httptest.Server
	if useTLS {
		s = httptest.NewTLSServer(h) // ALPN http/1.1 only
	} else {
		s = httptest.NewServer(h)
	}
	t.Cleanup(s.Close)
	return s
}

func h2ClientFor(t *testing.T, e *Engine) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(e.CA.CertPEM)
	pu, _ := url.Parse("http://" + e.Status().ProxyAddr)
	tr := &http.Transport{
		Proxy:              http.ProxyURL(pu),
		TLSClientConfig:    &tls.Config{RootCAs: pool},
		ForceAttemptHTTP2:  true, // offer h2 in ALPN, as browsers do
		DisableCompression: true,
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Timeout: 20 * time.Second, Transport: tr}
}

func lastFlow(t *testing.T, e *Engine, n int) FlowDetail {
	t.Helper()
	flows := waitFlows(t, e, n) // oldest first
	d, err := e.Flow(context.Background(), flows[len(flows)-1].ID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestHTTP2ClientIsRecordedAsHTTP2(t *testing.T) {
	e := newTestEngine(t)
	o := protoOrigin(t, true)
	c := h2ClientFor(t, e)

	req, _ := http.NewRequest("POST", o.URL+"/echo?q=1", strings.NewReader("hello"))
	req.Header.Set("X-Test", "abc")
	req.Header.Add("Cookie", "a=1")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("client ↔ proxy should be HTTP/2, got %s", resp.Proto)
	}
	host := strings.TrimPrefix(o.URL, "https://")
	want := "proto=HTTP/1.1 host=" + host + " cookie=a=1 x=abc len=5"
	if string(body) != want {
		t.Fatalf("origin saw %q, want %q", body, want)
	}

	d := lastFlow(t, e, 1)
	if d.ClientProto != "HTTP/2" || d.UpstreamProto != "HTTP/1.1" {
		t.Fatalf("protocols: client=%q upstream=%q", d.ClientProto, d.UpstreamProto)
	}
	raw := d.Request.Raw
	if !strings.HasPrefix(raw, "POST /echo?q=1 HTTP/2\r\n") {
		t.Fatalf("request start line: %q", raw)
	}
	for _, s := range []string{":scheme: https\r\n", ":authority: " + host + "\r\n", "x-test: abc\r\n"} {
		if !strings.Contains(raw, s) {
			t.Fatalf("request lacks %q:\n%s", s, raw)
		}
	}
	if strings.Contains(strings.ToLower(raw), "\r\nhost:") {
		t.Fatalf(":authority must not be rewritten into Host in the captured request:\n%s", raw)
	}
	if !strings.HasPrefix(d.Response.Raw, "HTTP/1.1 200") {
		t.Fatalf("response is stored as the server sent it: %q", d.Response.StartLine)
	}
}

func TestHTTP1ClientsKeepTheirVersion(t *testing.T) {
	e := newTestEngine(t)
	o := protoOrigin(t, true)
	resp, err := clientFor(t, e).Get(o.URL + "/x") // no ForceAttemptHTTP2: HTTP/1.1
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.ProtoMajor != 1 {
		t.Fatalf("got %s", resp.Proto)
	}
	d := lastFlow(t, e, 1)
	if d.ClientProto != "HTTP/1.1" || d.UpstreamProto != "HTTP/1.1" || !strings.HasSuffix(d.Request.StartLine, " HTTP/1.1") {
		t.Fatalf("client=%q upstream=%q start=%q", d.ClientProto, d.UpstreamProto, d.Request.StartLine)
	}

	// HTTP/1.0 is recorded as HTTP/1.0, not upgraded.
	plain := protoOrigin(t, false)
	conn, err := net.Dial("tcp", e.Status().ProxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET %s/old HTTP/1.0\r\n\r\n", plain.URL)
	r, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(r.Body)
	d = lastFlow(t, e, 2)
	if d.ClientProto != "HTTP/1.0" || d.UpstreamProto != "HTTP/1.0" {
		t.Fatalf("HTTP/1.0: client=%q upstream=%q", d.ClientProto, d.UpstreamProto)
	}
	// Go's server answers an HTTP/1.0 request with an HTTP/1.0 status line;
	// the response keeps the server's own version.
	if !strings.HasPrefix(d.Response.Raw, "HTTP/1.0 200") {
		t.Fatalf("the server's own version is kept in the response: %q", d.Response.StartLine)
	}
}

func TestHTTP2CanBeTurnedOff(t *testing.T) {
	e := newTestEngine(t)
	s := e.Settings()
	s.HTTP2 = false
	if err := e.UpdateSettings(s); err != nil {
		t.Fatal(err)
	}
	o := protoOrigin(t, true)
	resp, err := h2ClientFor(t, e).Get(o.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.ProtoMajor != 1 {
		t.Fatalf("with HTTP/2 off the client must get HTTP/1.1, got %s", resp.Proto)
	}
	if d := lastFlow(t, e, 1); d.ClientProto != "HTTP/1.1" {
		t.Fatalf("client=%q", d.ClientProto)
	}
}

func TestHTTP2LargeBodiesAndStreaming(t *testing.T) {
	e := newTestEngine(t)
	o := protoOrigin(t, true)
	c := h2ClientFor(t, e)

	// 5 MiB down (more than the client's stream window) and 3 MiB up (more
	// than LightProxy's): exercises flow control in both directions.
	resp, err := c.Get(o.URL + "/big")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.ProtoMajor != 2 || len(b) != 5<<20 {
		t.Fatalf("download: %s, %d bytes", resp.Proto, len(b))
	}
	resp, err = c.Post(o.URL+"/up", "application/octet-stream", bytes.NewReader(bytes.Repeat([]byte("y"), 3<<20)))
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.HasSuffix(string(b), fmt.Sprintf("len=%d", 3<<20)) {
		t.Fatalf("upload: %q", b)
	}
	resp, err = c.Get(o.URL + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "data: 0\n\ndata: 1\n\ndata: 2\n\n" {
		t.Fatalf("stream: %q", b)
	}
	for _, f := range waitFlows(t, e, 3) {
		if f.ClientProto != "HTTP/2" || f.UpstreamProto != "HTTP/1.1" {
			t.Fatalf("%s: client=%q upstream=%q", f.Path, f.ClientProto, f.UpstreamProto)
		}
	}
}

func TestInterceptHTTP2Request(t *testing.T) {
	e := newTestEngine(t)
	o := protoOrigin(t, true)
	if err := e.SetIntercept(true, false); err != nil {
		t.Fatal(err)
	}
	done := make(chan string, 1)
	go func() {
		resp, err := h2ClientFor(t, e).Get(o.URL + "/edit")
		if err != nil {
			done <- err.Error()
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		done <- string(b)
	}()
	it := waitQueue(t, e)
	if it.ClientProto != "HTTP/2" || it.UpstreamProto != "HTTP/1.1" || !strings.HasPrefix(it.Raw, "GET /edit HTTP/2\r\n") {
		t.Fatalf("intercepted item: client=%q upstream=%q raw=%q", it.ClientProto, it.UpstreamProto, it.Raw)
	}
	// Edit it as a user would (bare \n line endings) and forward.
	edited := strings.ReplaceAll(it.Raw, "\r\n", "\n")
	edited = strings.Replace(edited, "\n\n", "\nx-test: edited\n\n", 1)
	if err := e.Queue.Resolve(it.ID, intercept.Decision{Action: intercept.Forward, Raw: []byte(edited)}); err != nil {
		t.Fatal(err)
	}
	if got := <-done; !strings.Contains(got, "x=edited") || !strings.Contains(got, "proto=HTTP/1.1") {
		t.Fatalf("origin saw %q", got)
	}
	d := lastFlow(t, e, 1)
	if !d.Edited || d.ClientProto != "HTTP/2" || !strings.HasPrefix(d.Request.Raw, "GET /edit HTTP/2\r\n") ||
		d.OriginalRequest == nil || !strings.HasPrefix(d.OriginalRequest.Raw, "GET /edit HTTP/2\r\n") {
		t.Fatalf("edited flow: %+v", d.FlowSummary)
	}
}

func TestCleartextHTTP2PriorKnowledge(t *testing.T) {
	e := newTestEngine(t)
	o := protoOrigin(t, false)
	addr := e.Status().ProxyAddr
	tr := &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, _, _ string, _ *tls.Config) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
		},
	}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, Timeout: 10 * time.Second}).Get(o.URL + "/h2c")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.ProtoMajor != 2 || !strings.HasPrefix(string(b), "proto=HTTP/1.1") {
		t.Fatalf("%s %q", resp.Proto, b)
	}
	d := lastFlow(t, e, 1)
	if d.ClientProto != "HTTP/2" || d.Scheme != "http" || !strings.Contains(d.Request.Raw, ":scheme: http\r\n") {
		t.Fatalf("h2c flow: client=%q scheme=%q\n%s", d.ClientProto, d.Scheme, d.Request.Raw)
	}
}

func TestRepeaterTranslatesHTTP2AndSaysSo(t *testing.T) {
	e := newTestEngine(t)
	o := protoOrigin(t, false)
	u, _ := url.Parse(o.URL)
	host, port, _ := net.SplitHostPort(u.Host)
	var p int
	fmt.Sscan(port, &p)
	raw := "POST /r HTTP/2\n:scheme: http\n:authority: " + u.Host + "\ncookie: a=1\ncookie: b=2\n\nbody"
	res, err := e.Send(context.Background(), SendRequest{Host: host, Port: p, Raw: raw, FixLength: true})
	if err != nil || res.Error != "" {
		t.Fatal(err, res.Error)
	}
	if res.RequestProto != "HTTP/2" || res.SentProto != "HTTP/1.1" || res.ResponseProto != "HTTP/1.1" {
		t.Fatalf("protos: %q %q %q", res.RequestProto, res.SentProto, res.ResponseProto)
	}
	if !strings.HasPrefix(res.Sent, "POST /r HTTP/1.1\r\nhost: "+u.Host+"\r\ncookie: a=1; b=2\r\ncontent-length: 4\r\n\r\nbody") {
		t.Fatalf("sent: %q", res.Sent)
	}
	if !strings.Contains(res.Response.Raw, "cookie=a=1; b=2") || !strings.Contains(res.Response.Raw, "len=4") {
		t.Fatalf("response: %q", res.Response.Raw)
	}
	f, err := e.RawFlow(context.Background(), res.FlowID)
	if err != nil {
		t.Fatal(err)
	}
	if f.ClientProto != "HTTP/2" || f.UpstreamProto != "HTTP/1.1" || !strings.HasPrefix(string(f.Request), "POST /r HTTP/2\r\n") {
		t.Fatalf("recorded: %q %q %q", f.ClientProto, f.UpstreamProto, f.Request)
	}
	// Reopening it in Repeater keeps the HTTP/2 form.
	tab, _ := e.TabFromFlow(context.Background(), res.FlowID)
	if !strings.HasPrefix(tab.Raw, "POST /r HTTP/2\r\n:scheme: http\r\n") {
		t.Fatalf("tab: %q", tab.Raw)
	}
}

// A client sending an out-of-range setting gets a GOAWAY instead of a stuck
// connection (MAX_FRAME_SIZE 0 would make every DATA write wait forever).
func TestHTTP2InvalidSettingIsConnectionError(t *testing.T) {
	e := newTestEngine(t)
	conn, err := net.Dial("tcp", e.Status().ProxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	io.WriteString(conn, http2.ClientPreface)
	fr := http2.NewFramer(conn, conn)
	if err := fr.WriteSettings(http2.Setting{ID: http2.SettingMaxFrameSize, Val: 0}); err != nil {
		t.Fatal(err)
	}
	for {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatalf("no GOAWAY before %v", err)
		}
		if ga, ok := f.(*http2.GoAwayFrame); ok {
			if ga.ErrCode != http2.ErrCodeProtocol {
				t.Fatalf("GOAWAY code %v", ga.ErrCode)
			}
			return
		}
	}
}

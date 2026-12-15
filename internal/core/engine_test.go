package core

import (
	"bufio"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"lightproxy/internal/intercept"
	"lightproxy/internal/store"
)

func newTestEngine(t *testing.T) *Engine {
	t.Helper()
	dir := t.TempDir()
	e, err := New(Options{ConfigDir: dir + "/cfg", DataDir: dir + "/data", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	s := e.Settings()
	s.ProxyAddr = "127.0.0.1:0"
	s.InterceptSkipExt = nil
	if err := e.UpdateSettings(s); err != nil {
		t.Fatal(err)
	}
	if err := e.StartProxy(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}

func clientFor(t *testing.T, e *Engine) *http.Client {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(e.CA.CertPEM)
	pu, _ := url.Parse("http://" + e.Status().ProxyAddr)
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			Proxy:              http.ProxyURL(pu),
			TLSClientConfig:    &tls.Config{RootCAs: pool},
			DisableCompression: true,
		},
	}
}

func origin(t *testing.T, useTLS bool) *httptest.Server {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/echo":
			b, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("X-Seen-Header", r.Header.Get("X-Test"))
			fmt.Fprintf(w, "method=%s q=%s body=%s", r.Method, r.URL.RawQuery, b)
		case "/chunked":
			w.Header().Set("Content-Type", "text/plain")
			f := w.(http.Flusher)
			for i := 0; i < 3; i++ {
				fmt.Fprintf(w, "part%d;", i)
				f.Flush()
			}
		case "/gzip":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Content-Encoding", "gzip")
			gz := gzip.NewWriter(w)
			io.WriteString(gz, "<html>secret-needle</html>")
			gz.Close()
		case "/ws":
			// minimal upgrade + echo of one line
			hj := w.(http.Hijacker)
			c, brw, _ := hj.Hijack()
			defer c.Close()
			io.WriteString(c, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n")
			line, _ := brw.ReadString('\n')
			io.WriteString(c, "echo:"+line)
		default:
			http.NotFound(w, r)
		}
	})
	var s *httptest.Server
	if useTLS {
		s = httptest.NewTLSServer(h)
	} else {
		s = httptest.NewServer(h)
	}
	t.Cleanup(s.Close)
	return s
}

func waitFlows(t *testing.T, e *Engine, n int) []FlowSummary {
	t.Helper()
	for i := 0; i < 100; i++ {
		fl, _, err := e.History(context.Background(), store.Filter{Ascending: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(fl) >= n {
			return fl
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("expected %d flows", n)
	return nil
}

func TestHTTPAndHTTPSProxying(t *testing.T) {
	e := newTestEngine(t)
	c := clientFor(t, e)
	for _, useTLS := range []bool{false, true} {
		srv := origin(t, useTLS)
		resp, err := c.Post(srv.URL+"/echo?a=1", "text/plain", strings.NewReader("hello"))
		if err != nil {
			t.Fatalf("tls=%v: %v", useTLS, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "method=POST q=a=1 body=hello" {
			t.Fatalf("tls=%v: unexpected body %q", useTLS, b)
		}
		// chunked response is relayed intact
		resp, err = c.Get(srv.URL + "/chunked")
		if err != nil {
			t.Fatal(err)
		}
		b, _ = io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "part0;part1;part2;" {
			t.Fatalf("chunked: %q", b)
		}
	}
	flows := waitFlows(t, e, 4)
	if flows[0].Scheme != "http" || flows[2].Scheme != "https" || flows[0].Status != 200 {
		t.Fatalf("unexpected flows: %+v", flows)
	}
	d, err := e.Flow(context.Background(), flows[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Request.Raw, "POST /echo?a=1 HTTP/1.1") || d.Response.Body != "method=POST q=a=1 body=hello" {
		t.Fatalf("detail: %+v", d)
	}
	if len(d.Params) != 1 || d.Params[0].Name != "a" {
		t.Fatalf("params: %+v", d.Params)
	}
}

func TestSearchDecodedBody(t *testing.T) {
	e := newTestEngine(t)
	c := clientFor(t, e)
	srv := origin(t, true)
	resp, err := c.Get(srv.URL + "/gzip")
	if err != nil {
		t.Fatal(err)
	}
	io.ReadAll(resp.Body)
	resp.Body.Close()
	waitFlows(t, e, 1)
	fl, total, err := e.History(context.Background(), store.Filter{Query: "secret-needle"})
	if err != nil || total != 1 || len(fl) != 1 {
		t.Fatalf("search failed: %v %d", err, total)
	}
	d, _ := e.Flow(context.Background(), fl[0].ID)
	if d.Response.Body != "<html>secret-needle</html>" {
		t.Fatalf("decoded body: %q", d.Response.Body)
	}
}

func TestInterceptEditAndDrop(t *testing.T) {
	e := newTestEngine(t)
	if err := e.SetIntercept(true, false); err != nil {
		t.Fatal(err)
	}
	c := clientFor(t, e)
	srv := origin(t, true)

	type result struct {
		body string
		err  error
	}
	done := make(chan result, 1)
	go func() {
		resp, err := c.Get(srv.URL + "/echo?orig=1")
		if err != nil {
			done <- result{err: err}
			return
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		done <- result{body: string(b) + "|" + resp.Header.Get("X-Seen-Header")}
	}()
	it := waitQueue(t, e)
	if it.Kind != intercept.KindRequest || !strings.Contains(it.Raw, "GET /echo?orig=1") {
		t.Fatalf("unexpected item: %+v", it)
	}
	// Edit with bare \n line endings, as from a textarea.
	edited := strings.ReplaceAll(strings.Replace(it.Raw, "/echo?orig=1", "/echo?edited=1", 1), "\r\n", "\n")
	edited = strings.Replace(edited, "\n\n", "\nX-Test: injected\n\n", 1)
	if err := e.ForwardIntercepted(it.ID, edited, true); err != nil {
		t.Fatal(err)
	}
	// Response was requested to be intercepted too.
	rit := waitQueue(t, e)
	if rit.Kind != intercept.KindResponse || rit.Status != 200 {
		t.Fatalf("expected response item, got %+v", rit)
	}
	newResp := strings.Replace(rit.Raw, "method=GET", "method=TAMPERED", 1)
	if err := e.ForwardIntercepted(rit.ID, newResp, false); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.body != "method=TAMPERED q=edited=1 body=|injected" {
		t.Fatalf("got %+v", r)
	}

	// Drop
	go func() {
		_, err := c.Get(srv.URL + "/echo?drop=1")
		done <- result{err: err}
	}()
	it = waitQueue(t, e)
	if err := e.DropIntercepted(it.ID); err != nil {
		t.Fatal(err)
	}
	<-done
	flows := waitFlows(t, e, 2)
	if !flows[0].Edited || flows[1].Error != "dropped" {
		t.Fatalf("flags: %+v", flows)
	}
	// History keeps what was sent and, separately, the original as captured.
	d, err := e.Flow(context.Background(), flows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Request.Raw, "/echo?edited=1") || d.OriginalRequest == nil || !strings.Contains(d.OriginalRequest.Raw, "/echo?orig=1") {
		t.Fatalf("request/original: %q / %+v", d.Request.Raw, d.OriginalRequest)
	}
	if !strings.Contains(d.Response.Body, "TAMPERED") || d.OriginalResponse == nil || !strings.Contains(d.OriginalResponse.Body, "method=GET") {
		t.Fatalf("response/original: %q / %+v", d.Response.Body, d.OriginalResponse)
	}
	// Unedited traffic has no originals.
	if d2, _ := e.Flow(context.Background(), flows[1].ID); d2.OriginalRequest != nil || d2.OriginalResponse != nil {
		t.Fatal("original stored for an unedited request")
	}
}

func waitQueue(t *testing.T, e *Engine) intercept.Item {
	t.Helper()
	for i := 0; i < 200; i++ {
		if l := e.Queue.List(); len(l) > 0 {
			return l[0]
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("nothing intercepted")
	return intercept.Item{}
}

func TestDisablingInterceptReleasesQueue(t *testing.T) {
	e := newTestEngine(t)
	e.SetIntercept(true, false)
	c := clientFor(t, e)
	srv := origin(t, false)
	done := make(chan error, 1)
	go func() {
		resp, err := c.Get(srv.URL + "/echo")
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	waitQueue(t, e)
	e.SetIntercept(false, false)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request still blocked")
	}
}

func TestRepeaterSendAndReplay(t *testing.T) {
	e := newTestEngine(t)
	srv := origin(t, true)
	u, _ := url.Parse(srv.URL)
	host, port, _ := net.SplitHostPort(u.Host)
	var p int
	fmt.Sscan(port, &p)
	raw := "POST /echo HTTP/1.1\nHost: " + u.Host + "\nContent-Type: text/plain\nContent-Length: 1\n\nabc"
	res, err := e.Send(context.Background(), SendRequest{Host: host, Port: p, TLS: true, Raw: raw, FixLength: true})
	if err != nil || res.Error != "" {
		t.Fatalf("send: %v %s", err, res.Error)
	}
	if res.Status != 200 || res.Response.Body != "method=POST q= body=abc" || res.FlowID == 0 {
		t.Fatalf("result: %+v", res)
	}
	body := "xyz"
	res2, err := e.Replay(context.Background(), res.FlowID, Modification{Method: "PUT", Body: &body, SetHeaders: map[string]string{"X-Test": "1"}}, "mcp")
	if err != nil || res2.Response == nil || res2.Response.Body != "method=PUT q= body=xyz" {
		t.Fatalf("replay: %v %+v", err, res2)
	}
	rep, err := e.Analyze(context.Background(), res2.FlowID)
	if err != nil {
		t.Fatal(err)
	}
	_ = rep
}

func TestWebSocketPassthrough(t *testing.T) {
	e := newTestEngine(t)
	srv := origin(t, false)
	u, _ := url.Parse(srv.URL)
	c, err := net.Dial("tcp", e.Status().ProxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "GET http://%s/ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n", u.Host, u.Host)
	br := bufio.NewReader(c)
	status, _ := br.ReadString('\n')
	if !strings.Contains(status, "101") {
		t.Fatalf("status %q", status)
	}
	for {
		l, _ := br.ReadString('\n')
		if l == "\r\n" {
			break
		}
	}
	io.WriteString(c, "ping\n")
	c.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := br.ReadString('\n')
	if err != nil || line != "echo:ping\n" {
		t.Fatalf("ws echo: %q %v", line, err)
	}
}

func TestLocalCAPage(t *testing.T) {
	e := newTestEngine(t)
	c := clientFor(t, e)
	resp, err := c.Get("http://lightproxy/cert.pem")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "BEGIN CERTIFICATE") {
		t.Fatalf("cert page: %q", b)
	}
}

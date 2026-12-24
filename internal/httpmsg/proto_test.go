package httpmsg

import "testing"

func TestHTTP2TextFormParses(t *testing.T) {
	raw := "GET /a?b=1 HTTP/2\r\n:scheme: https\r\n:authority: ex.test\r\ncookie: a=1\r\n\r\n"
	r, err := ParseStoredRequest([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if r.Proto != "HTTP/2" || r.Headers.Get(":authority") != "ex.test" || r.Headers[0].Name != ":scheme" || r.Authority() != "ex.test" {
		t.Fatalf("%+v", r)
	}
	if string(r.Bytes()) != raw {
		t.Fatalf("round trip: %q", r.Bytes())
	}
	if _, err := ParseStoredRequest([]byte("GET / HTTP/1.1\r\n:: x\r\n\r\n")); err == nil {
		t.Fatal("a bare colon is not a header name")
	}
}

func TestToHTTP1(t *testing.T) {
	r, _ := ParseEditedRequest([]byte("POST /p HTTP/2\n:scheme: https\n:authority: ex.test:8443\nCookie: a=1\nx-y: 1\ncookie: b=2\n\nabc"), true)
	if r.Headers.Has("content-length") {
		t.Fatal("HTTP/2 needs no content-length; fixLength must not invent one")
	}
	up := r.ToHTTP1()
	want := "POST /p HTTP/1.1\r\nhost: ex.test:8443\r\nCookie: a=1; b=2\r\nx-y: 1\r\ncontent-length: 3\r\n\r\nabc"
	if string(up.Bytes()) != want {
		t.Fatalf("got  %q\nwant %q", up.Bytes(), want)
	}
	if r.Proto != "HTTP/2" || len(r.Headers) != 5 {
		t.Fatal("ToHTTP1 must not modify the original")
	}
	// An explicit Host and framing headers written by the user are kept.
	r, _ = ParseEditedRequest([]byte("POST / HTTP/2\n:authority: a\nhost: b\ntransfer-encoding: chunked\n\n0\r\n\r\n"), false)
	if got := string(r.ToHTTP1().Bytes()); got != "POST / HTTP/1.1\r\nhost: b\r\ntransfer-encoding: chunked\r\n\r\n0\r\n\r\n" {
		t.Fatalf("got %q", got)
	}
	// HTTP/1.x requests are untouched.
	h1, _ := ParseEditedRequest([]byte("GET / HTTP/1.0\n\n"), true)
	if h1.ToHTTP1() != h1 {
		t.Fatal("HTTP/1.0 must be sent as written")
	}
}

func TestNormalizeProto(t *testing.T) {
	for in, want := range map[string]string{"HTTP/1.1": "HTTP/1.1", "http/1.0": "HTTP/1.0", "HTTP/2.0": "HTTP/2", "HTTP/2": "HTTP/2", "HTTP/3": "HTTP/3", " HTTP/9.9 ": "HTTP/9.9"} {
		if got := NormalizeProto(in); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
	if ProtoFromALPN("h2") != "HTTP/2" || ProtoFromALPN("http/1.1") != "" {
		t.Error("ALPN mapping")
	}
}

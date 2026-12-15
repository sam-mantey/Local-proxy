package httpmsg

import (
	"bufio"
	"bytes"
	"strings"
	"testing"
)

func TestPreservesHeaderOrderAndCase(t *testing.T) {
	raw := "GET /a?b=1 HTTP/1.1\r\nhost: x\r\nX-lower: 1\r\nAccept: */*\r\nX-lower: 2\r\n\r\n"
	r, err := ReadRequest(bufio.NewReader(strings.NewReader(raw)), 0)
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Bytes()) != raw {
		t.Fatalf("round trip changed message:\n%q", r.Bytes())
	}
	if got := r.Headers.Values("x-LOWER"); len(got) != 2 {
		t.Fatalf("values: %v", got)
	}
}

func TestChunkedRequestIsDechunked(t *testing.T) {
	raw := "POST / HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n\r\n4;ext=1\r\nWiki\r\n5\r\npedia\r\n0\r\nTrailer: v\r\n\r\nNEXT"
	br := bufio.NewReader(strings.NewReader(raw))
	r, err := ReadRequest(br, 0)
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Body) != "Wikipedia" || r.Headers.Get("Content-Length") != "9" || r.Headers.Has("Transfer-Encoding") {
		t.Fatalf("got body %q headers %v", r.Body, r.Headers)
	}
	rest, _ := br.ReadString(0)
	if rest != "NEXT" {
		t.Fatalf("over/under-read, rest=%q", rest)
	}
}

func TestParseEditedRequestFixesLength(t *testing.T) {
	r, err := ParseEditedRequest([]byte("POST /x HTTP/1.1\nHost: h\nContent-Length: 999\n\nhello\nworld"), true)
	if err != nil {
		t.Fatal(err)
	}
	if r.Headers.Get("Content-Length") != "11" || string(r.Body) != "hello\nworld" {
		t.Fatalf("%v %q", r.Headers, r.Body)
	}
	if !bytes.HasPrefix(r.Bytes(), []byte("POST /x HTTP/1.1\r\nHost: h\r\n")) {
		t.Fatalf("head not CRLF-normalised: %q", r.Bytes())
	}
	// No fix: length left as typed (useful for smuggling research).
	r, _ = ParseEditedRequest([]byte("POST /x HTTP/1.1\nHost: h\nContent-Length: 999\n\nhi"), false)
	if r.Headers.Get("Content-Length") != "999" {
		t.Fatal("length should be untouched")
	}
}

func TestResponseBodyFraming(t *testing.T) {
	cases := []struct {
		raw, method string
		kind        BodyKind
		body        string
	}{
		{"HTTP/1.1 200 OK\r\nContent-Length: 3\r\n\r\nabcdef", "GET", BodyLength, "abc"},
		{"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n", "GET", BodyChunked, "abc"},
		{"HTTP/1.0 200 OK\r\n\r\nuntil-close", "GET", BodyUntilClose, "until-close"},
		{"HTTP/1.1 204 No Content\r\n\r\n", "GET", BodyNone, ""},
		{"HTTP/1.1 200 OK\r\nContent-Length: 10\r\n\r\n", "HEAD", BodyNone, ""},
	}
	for _, c := range cases {
		br := bufio.NewReader(strings.NewReader(c.raw))
		resp, err := ReadResponseHead(br)
		if err != nil {
			t.Fatal(err)
		}
		kind, _, r := ResponseBody(br, c.method, resp)
		b, err := ReadAllLimited(r, 0)
		if err != nil || kind != c.kind || string(b) != c.body {
			t.Fatalf("%q: kind=%v body=%q err=%v", c.raw, kind, b, err)
		}
	}
}

func TestRejectsGarbage(t *testing.T) {
	for _, raw := range []string{"NOT HTTP\r\n\r\n", "GET / HTTP/1.1\r\nbadheader\r\n\r\n"} {
		if _, err := ReadRequestHead(bufio.NewReader(strings.NewReader(raw))); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
	big := "GET / HTTP/1.1\r\nX: " + strings.Repeat("a", MaxLineBytes+10) + "\r\n\r\n"
	if _, err := ReadRequestHead(bufio.NewReader(strings.NewReader(big))); err != ErrHeaderTooLarge {
		t.Fatalf("expected ErrHeaderTooLarge, got %v", err)
	}
}

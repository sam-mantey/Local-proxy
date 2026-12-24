package httpmsg

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"fmt"
	"io"
	"mime"
	"net/url"
	"strconv"
	"strings"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

// NormalizeEditedHead converts a user-edited message (as typed into a text
// editor, often with bare \n line endings) into wire format. The header
// section gets CRLF line endings; the body is left untouched.
func NormalizeEditedHead(raw []byte) (head []byte, body []byte) {
	// Find the end of the header section: first blank line in either style.
	idx, sepLen := -1, 0
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i >= 0 {
		idx, sepLen = i, 4
	}
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 && (idx < 0 || i < idx) {
		idx, sepLen = i, 2
	}
	if i := bytes.Index(raw, []byte("\n\r\n")); i >= 0 && (idx < 0 || i < idx) {
		idx, sepLen = i, 3
	}
	var h []byte
	if idx < 0 {
		h = raw
	} else {
		h, body = raw[:idx], raw[idx+sepLen:]
	}
	lines := strings.Split(strings.ReplaceAll(string(h), "\r\n", "\n"), "\n")
	var b bytes.Buffer
	for _, l := range lines {
		b.WriteString(strings.TrimRight(l, "\r"))
		b.WriteString("\r\n")
	}
	b.WriteString("\r\n")
	return b.Bytes(), body
}

// ParseEditedRequest parses a user-edited raw request. If fixLength is true,
// Content-Length is updated to match the body (unless the request is chunked).
func ParseEditedRequest(raw []byte, fixLength bool) (*Request, error) {
	head, body := NormalizeEditedHead(raw)
	r, err := ReadRequestHead(bufio.NewReader(bytes.NewReader(head)))
	if err != nil {
		return nil, err
	}
	r.Body = append([]byte(nil), body...)
	if fixLength && !r.Headers.HasToken("Transfer-Encoding", "chunked") {
		// HTTP/2 frames the body itself, so content-length is optional
		// there: only an existing one is corrected (ToHTTP1 adds one for
		// HTTP/1.1 servers).
		if r.Headers.Has("Content-Length") || (!IsHTTP2(r.Proto) && (len(r.Body) > 0 || methodExpectsBody(r.Method))) {
			r.Headers = r.Headers.Set("Content-Length", strconv.Itoa(len(r.Body)))
		}
	}
	return r, nil
}

// ParseEditedResponse parses a user-edited raw response, fixing Content-Length.
func ParseEditedResponse(raw []byte, fixLength bool) (*Response, error) {
	head, body := NormalizeEditedHead(raw)
	r, err := ReadResponseHead(bufio.NewReader(bytes.NewReader(head)))
	if err != nil {
		return nil, err
	}
	r.Body = append([]byte(nil), body...)
	if fixLength {
		r.Headers = r.Headers.Del("Transfer-Encoding").Set("Content-Length", strconv.Itoa(len(r.Body)))
	}
	return r, nil
}

func methodExpectsBody(m string) bool {
	switch strings.ToUpper(m) {
	case "POST", "PUT", "PATCH":
		return true
	}
	return false
}

// SplitRaw splits a stored raw message into head and body at the first CRLFCRLF.
func SplitRaw(raw []byte) (head, body []byte) {
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i >= 0 {
		return raw[:i+4], raw[i+4:]
	}
	return raw, nil
}

// ParseStoredRequest parses a request previously serialised by Request.Bytes.
func ParseStoredRequest(raw []byte) (*Request, error) {
	head, body := SplitRaw(raw)
	r, err := ReadRequestHead(bufio.NewReader(bytes.NewReader(head)))
	if err != nil {
		return nil, err
	}
	r.Body = body
	return r, nil
}

// ParseStoredResponse parses a response previously serialised by Response.Bytes.
func ParseStoredResponse(raw []byte) (*Response, error) {
	head, body := SplitRaw(raw)
	r, err := ReadResponseHead(bufio.NewReader(bytes.NewReader(head)))
	if err != nil {
		return nil, err
	}
	r.Body = body
	return r, nil
}

// DecodeBody removes Content-Encoding (gzip, deflate, br, zstd; stacked
// encodings are supported). Unknown encodings return an error.
func DecodeBody(body []byte, contentEncoding string, max int64) ([]byte, error) {
	encs := strings.Split(contentEncoding, ",")
	out := body
	for i := len(encs) - 1; i >= 0; i-- {
		enc := strings.ToLower(strings.TrimSpace(encs[i]))
		var r io.Reader
		var err error
		switch enc {
		case "", "identity":
			continue
		case "gzip", "x-gzip":
			r, err = gzip.NewReader(bytes.NewReader(out))
		case "deflate":
			// Servers send either zlib-wrapped or raw deflate.
			if zr, zerr := zlib.NewReader(bytes.NewReader(out)); zerr == nil {
				r = zr
			} else {
				r = flate.NewReader(bytes.NewReader(out))
			}
		case "br":
			r = brotli.NewReader(bytes.NewReader(out))
		case "zstd":
			d, derr := zstd.NewReader(bytes.NewReader(out))
			if derr != nil {
				return nil, derr
			}
			defer d.Close()
			r = d
		default:
			return nil, fmt.Errorf("unsupported content-encoding %q", enc)
		}
		if err != nil {
			return nil, err
		}
		dec, err := ReadAllLimited(r, max)
		if err != nil && err != ErrBodyTooLarge {
			return nil, err
		}
		out = dec
	}
	return out, nil
}

// MediaType returns the lower-case media type of a Content-Type header.
func MediaType(ct string) string {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		if i := strings.IndexByte(ct, ';'); i >= 0 {
			ct = ct[:i]
		}
		return strings.ToLower(strings.TrimSpace(ct))
	}
	return mt
}

// IsTextual guesses whether a media type is human-readable text.
func IsTextual(mediaType string) bool {
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	for _, s := range []string{"json", "xml", "javascript", "ecmascript", "x-www-form-urlencoded", "graphql", "yaml", "csv", "html"} {
		if strings.Contains(mediaType, s) {
			return true
		}
	}
	return false
}

// Param is a request parameter extracted from the URL, body or cookies.
type Param struct {
	Source string `json:"source"` // "query", "body", "cookie", "json"
	Name   string `json:"name"`
	Value  string `json:"value"`
}

// Params extracts query, urlencoded body and cookie parameters from a request.
func (r *Request) Params() []Param {
	var out []Param
	target := r.Target
	if i := strings.IndexByte(target, '?'); i >= 0 {
		out = append(out, parseQuery("query", target[i+1:])...)
	}
	for _, c := range r.Headers.Values("Cookie") {
		for _, kv := range strings.Split(c, ";") {
			kv = strings.TrimSpace(kv)
			if kv == "" {
				continue
			}
			k, v, _ := strings.Cut(kv, "=")
			out = append(out, Param{Source: "cookie", Name: k, Value: v})
		}
	}
	mt := MediaType(r.Headers.Get("Content-Type"))
	if mt == "application/x-www-form-urlencoded" && len(r.Body) > 0 {
		out = append(out, parseQuery("body", string(r.Body))...)
	}
	return out
}

func parseQuery(source, q string) []Param {
	var out []Param
	for _, kv := range strings.Split(q, "&") {
		if kv == "" {
			continue
		}
		k, v, _ := strings.Cut(kv, "=")
		if dk, err := url.QueryUnescape(k); err == nil {
			k = dk
		}
		if dv, err := url.QueryUnescape(v); err == nil {
			v = dv
		}
		out = append(out, Param{Source: source, Name: k, Value: v})
	}
	return out
}

// Path returns the path+query portion of the request target.
func (r *Request) Path() string {
	t := r.Target
	if strings.HasPrefix(t, "http://") || strings.HasPrefix(t, "https://") {
		if u, err := url.Parse(t); err == nil {
			p := u.EscapedPath()
			if p == "" {
				p = "/"
			}
			if u.RawQuery != "" {
				p += "?" + u.RawQuery
			}
			return p
		}
	}
	return t
}

// Package httpmsg implements an order- and case-preserving HTTP message
// model: HTTP/1.x as on the wire, HTTP/2 in the textual form described in
// proto.go. Unlike net/http it never canonicalises or reorders headers, so what
// a user edits is exactly what is sent on the wire.
package httpmsg

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Limits protect the proxy from unbounded memory use.
const (
	MaxHeaderBytes = 1 << 20 // 1 MiB of request/status line + headers
	MaxLineBytes   = 64 << 10
)

var (
	ErrHeaderTooLarge = errors.New("httpmsg: header section too large")
	ErrMalformed      = errors.New("httpmsg: malformed message")
)

// Header is a single header line. Duplicates are allowed and order matters.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// Headers is an ordered list of header lines.
type Headers []Header

// Get returns the first value for name (case-insensitive).
func (h Headers) Get(name string) string {
	for _, x := range h {
		if strings.EqualFold(x.Name, name) {
			return x.Value
		}
	}
	return ""
}

// Has reports whether a header with name exists.
func (h Headers) Has(name string) bool {
	for _, x := range h {
		if strings.EqualFold(x.Name, name) {
			return true
		}
	}
	return false
}

// Values returns all values for name.
func (h Headers) Values(name string) []string {
	var out []string
	for _, x := range h {
		if strings.EqualFold(x.Name, name) {
			out = append(out, x.Value)
		}
	}
	return out
}

// Set replaces the first occurrence of name (keeping its position and the
// original spelling) and removes any further occurrences. If absent, the
// header is appended.
func (h Headers) Set(name, value string) Headers {
	out := h[:0:0]
	found := false
	for _, x := range h {
		if strings.EqualFold(x.Name, name) {
			if found {
				continue
			}
			found = true
			x.Value = value
		}
		out = append(out, x)
	}
	if !found {
		out = append(out, Header{Name: name, Value: value})
	}
	return out
}

// Del removes all occurrences of name.
func (h Headers) Del(name string) Headers {
	out := h[:0:0]
	for _, x := range h {
		if !strings.EqualFold(x.Name, name) {
			out = append(out, x)
		}
	}
	return out
}

// HasToken reports whether a comma-separated header contains token.
func (h Headers) HasToken(name, token string) bool {
	for _, v := range h.Values(name) {
		for _, t := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), token) {
				return true
			}
		}
	}
	return false
}

func (h Headers) writeTo(b *bytes.Buffer) {
	for _, x := range h {
		b.WriteString(x.Name)
		b.WriteString(": ")
		b.WriteString(x.Value)
		b.WriteString("\r\n")
	}
}

// Request is an HTTP request. For HTTP/2, Target is :path and Headers start
// with the other pseudo-headers (see proto.go).
type Request struct {
	Method  string
	Target  string // request-target as sent: origin-form, absolute-form or authority-form
	Proto   string // version as received: "HTTP/1.0", "HTTP/1.1" or "HTTP/2"
	Headers Headers
	Body    []byte // decoded from chunked transfer encoding if it was chunked
}

// Response is an HTTP response.
type Response struct {
	Proto      string
	StatusCode int
	Reason     string
	Headers    Headers
	Body       []byte
}

// Head serialises the request line and headers (including the blank line).
func (r *Request) Head() []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s %s %s\r\n", r.Method, r.Target, r.Proto)
	r.Headers.writeTo(&b)
	b.WriteString("\r\n")
	return b.Bytes()
}

// Bytes serialises the full request.
func (r *Request) Bytes() []byte {
	h := r.Head()
	out := make([]byte, 0, len(h)+len(r.Body))
	return append(append(out, h...), r.Body...)
}

// Head serialises the status line and headers (including the blank line).
func (r *Response) Head() []byte {
	var b bytes.Buffer
	if r.Reason != "" {
		fmt.Fprintf(&b, "%s %d %s\r\n", r.Proto, r.StatusCode, r.Reason)
	} else {
		fmt.Fprintf(&b, "%s %d\r\n", r.Proto, r.StatusCode)
	}
	r.Headers.writeTo(&b)
	b.WriteString("\r\n")
	return b.Bytes()
}

// Bytes serialises the full response.
func (r *Response) Bytes() []byte {
	h := r.Head()
	out := make([]byte, 0, len(h)+len(r.Body))
	return append(append(out, h...), r.Body...)
}

// readHead reads the start line and header lines up to the blank line.
func readHead(br *bufio.Reader) (string, Headers, error) {
	total := 0
	var start string
	// Skip leading empty lines (RFC 9112 §2.2 robustness).
	for {
		line, err := readLine(br, &total)
		if err != nil {
			return "", nil, err
		}
		if line != "" {
			start = line
			break
		}
	}
	var hs Headers
	for {
		line, err := readLine(br, &total)
		if err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return "", nil, err
		}
		if line == "" {
			break
		}
		// obs-fold continuation line
		if (line[0] == ' ' || line[0] == '\t') && len(hs) > 0 {
			hs[len(hs)-1].Value += " " + strings.TrimSpace(line)
			continue
		}
		i := strings.IndexByte(line, ':')
		if i == 0 && len(line) > 1 {
			// HTTP/2 pseudo-header (":authority: example.com"): the name
			// starts with a colon, the separator is the next one.
			if j := strings.IndexByte(line[1:], ':'); j > 0 {
				i = j + 1
			}
		}
		if i <= 0 {
			return "", nil, fmt.Errorf("%w: bad header line %q", ErrMalformed, truncate(line, 80))
		}
		hs = append(hs, Header{Name: line[:i], Value: strings.TrimLeft(line[i+1:], " \t")})
	}
	return start, hs, nil
}

func readLine(br *bufio.Reader, total *int) (string, error) {
	var buf []byte
	for {
		chunk, isPrefix, err := br.ReadLine()
		if err != nil {
			if len(buf) > 0 && err == io.EOF {
				return "", io.ErrUnexpectedEOF
			}
			return "", err
		}
		buf = append(buf, chunk...)
		*total += len(chunk) + 2
		if len(buf) > MaxLineBytes || *total > MaxHeaderBytes {
			return "", ErrHeaderTooLarge
		}
		if !isPrefix {
			break
		}
	}
	return strings.TrimRight(string(buf), " \t"), nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ReadRequestHead reads a request line and headers. The body is not read.
func ReadRequestHead(br *bufio.Reader) (*Request, error) {
	start, hs, err := readHead(br)
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(start, " ", 3)
	if len(parts) != 3 || !strings.HasPrefix(parts[2], "HTTP/") {
		return nil, fmt.Errorf("%w: bad request line %q", ErrMalformed, truncate(start, 80))
	}
	return &Request{Method: parts[0], Target: parts[1], Proto: parts[2], Headers: hs}, nil
}

// ReadRequest reads a full request; bodies larger than maxBody are rejected.
func ReadRequest(br *bufio.Reader, maxBody int64) (*Request, error) {
	r, err := ReadRequestHead(br)
	if err != nil {
		return nil, err
	}
	body, err := ReadAllLimited(RequestBodyReader(br, r), maxBody)
	if err != nil {
		return nil, err
	}
	r.Body = body
	if r.Headers.HasToken("Transfer-Encoding", "chunked") {
		r.Headers = r.Headers.Del("Transfer-Encoding").Set("Content-Length", strconv.Itoa(len(body)))
	}
	return r, nil
}

// ReadResponseHead reads a status line and headers. The body is not read.
func ReadResponseHead(br *bufio.Reader) (*Response, error) {
	start, hs, err := readHead(br)
	if err != nil {
		return nil, err
	}
	parts := strings.SplitN(start, " ", 3)
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/") {
		return nil, fmt.Errorf("%w: bad status line %q", ErrMalformed, truncate(start, 80))
	}
	code, err := strconv.Atoi(parts[1])
	if err != nil || code < 100 || code > 999 {
		return nil, fmt.Errorf("%w: bad status code %q", ErrMalformed, parts[1])
	}
	resp := &Response{Proto: parts[0], StatusCode: code, Headers: hs}
	if len(parts) == 3 {
		resp.Reason = parts[2]
	}
	return resp, nil
}

// RequestBodyReader returns a reader over the request body (de-chunked).
func RequestBodyReader(br *bufio.Reader, r *Request) io.Reader {
	if r.Headers.HasToken("Transfer-Encoding", "chunked") {
		return NewChunkedReader(br)
	}
	if cl := r.Headers.Get("Content-Length"); cl != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(cl), 10, 64)
		if err != nil || n < 0 {
			return errReader{fmt.Errorf("%w: bad Content-Length %q", ErrMalformed, cl)}
		}
		return io.LimitReader(br, n)
	}
	return bytes.NewReader(nil)
}

// ResponseHasBody reports whether a response to method may carry a body.
func ResponseHasBody(method string, code int) bool {
	if method == "HEAD" || (code >= 100 && code < 200) || code == 204 || code == 304 {
		return false
	}
	if method == "CONNECT" && code >= 200 && code < 300 {
		return false
	}
	return true
}

// BodyKind describes how a response body is delimited.
type BodyKind int

const (
	BodyNone BodyKind = iota
	BodyLength
	BodyChunked
	BodyUntilClose
)

// ResponseBody returns how the body is framed and a reader for it (de-chunked).
func ResponseBody(br *bufio.Reader, method string, resp *Response) (BodyKind, int64, io.Reader) {
	if !ResponseHasBody(method, resp.StatusCode) {
		return BodyNone, 0, bytes.NewReader(nil)
	}
	if resp.Headers.HasToken("Transfer-Encoding", "chunked") {
		return BodyChunked, -1, NewChunkedReader(br)
	}
	if cl := resp.Headers.Get("Content-Length"); cl != "" {
		n, err := strconv.ParseInt(strings.TrimSpace(cl), 10, 64)
		if err != nil || n < 0 {
			return BodyLength, 0, errReader{fmt.Errorf("%w: bad Content-Length %q", ErrMalformed, cl)}
		}
		return BodyLength, n, io.LimitReader(br, n)
	}
	return BodyUntilClose, -1, br
}

// ErrBodyTooLarge is returned when a body exceeds the configured limit.
var ErrBodyTooLarge = errors.New("httpmsg: body too large")

// ReadAllLimited reads r fully, failing if more than max bytes (max<=0: unlimited).
func ReadAllLimited(r io.Reader, max int64) ([]byte, error) {
	if max <= 0 {
		return io.ReadAll(r)
	}
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return b, err
	}
	if int64(len(b)) > max {
		return b[:max], ErrBodyTooLarge
	}
	return b, nil
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// chunkedReader decodes chunked transfer coding, consuming trailers.
type chunkedReader struct {
	br    *bufio.Reader
	n     int64 // bytes left in current chunk
	done  bool
	err   error
	total int
}

// NewChunkedReader returns a reader decoding a chunked body from br.
func NewChunkedReader(br *bufio.Reader) io.Reader { return &chunkedReader{br: br} }

func (c *chunkedReader) Read(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if c.done {
		return 0, io.EOF
	}
	if c.n == 0 {
		line, err := readLine(c.br, &c.total)
		c.total = 0
		if err != nil {
			c.err = unexpected(err)
			return 0, c.err
		}
		if i := strings.IndexByte(line, ';'); i >= 0 {
			line = line[:i]
		}
		n, err := strconv.ParseInt(strings.TrimSpace(line), 16, 64)
		if err != nil || n < 0 {
			c.err = fmt.Errorf("%w: bad chunk size %q", ErrMalformed, truncate(line, 40))
			return 0, c.err
		}
		if n == 0 {
			// trailers until blank line
			for {
				l, err := readLine(c.br, &c.total)
				if err != nil {
					c.err = unexpected(err)
					return 0, c.err
				}
				if l == "" {
					break
				}
			}
			c.done = true
			return 0, io.EOF
		}
		c.n = n
	}
	if int64(len(p)) > c.n {
		p = p[:c.n]
	}
	k, err := c.br.Read(p)
	c.n -= int64(k)
	if c.n == 0 && err == nil {
		// consume CRLF after chunk data
		if _, err2 := readLine(c.br, &c.total); err2 != nil {
			c.err = unexpected(err2)
		}
		c.total = 0
	}
	if err != nil {
		c.err = unexpected(err)
		return k, c.err
	}
	return k, nil
}

func unexpected(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// ChunkedWriter re-chunks a stream: every Write becomes one chunk.
type ChunkedWriter struct{ W io.Writer }

func (c ChunkedWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if _, err := fmt.Fprintf(c.W, "%x\r\n", len(p)); err != nil {
		return 0, err
	}
	if _, err := c.W.Write(p); err != nil {
		return 0, err
	}
	if _, err := io.WriteString(c.W, "\r\n"); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close writes the terminating zero-length chunk.
func (c ChunkedWriter) Close() error {
	_, err := io.WriteString(c.W, "0\r\n\r\n")
	return err
}

package httpmsg

import (
	"strconv"
	"strings"
)

// Protocol versions as LightProxy records and displays them. HTTP/2 and
// HTTP/3 have no minor version, so they are written without one (as browsers'
// developer tools do).
const (
	ProtoHTTP10 = "HTTP/1.0"
	ProtoHTTP11 = "HTTP/1.1"
	ProtoHTTP2  = "HTTP/2"
	ProtoHTTP3  = "HTTP/3"
)

// HTTP/2 messages are represented as text so they can be shown and edited
// like HTTP/1 ones, but the representation keeps what HTTP/2 actually sent:
//
//	GET /path?q=1 HTTP/2          ← :method, :path and the negotiated version
//	:scheme: https                ← the remaining pseudo-headers, in wire order
//	:authority: example.com
//	user-agent: …                 ← regular fields, in wire order, lower-case
//
// The start line says "HTTP/2", never "HTTP/1.1", and :authority is not
// rewritten into a Host header. ToHTTP1 performs that translation separately,
// only for the copy sent to an HTTP/1.1 server.

// NormalizeProto returns the canonical spelling of an HTTP version string
// ("http/2.0" → "HTTP/2"). Unknown values are returned trimmed but otherwise
// unchanged, so nothing is ever replaced by a guess.
func NormalizeProto(p string) string {
	p = strings.TrimSpace(p)
	switch strings.ToUpper(p) {
	case "HTTP/1.0":
		return ProtoHTTP10
	case "HTTP/1.1":
		return ProtoHTTP11
	case "HTTP/2", "HTTP/2.0":
		return ProtoHTTP2
	case "HTTP/3", "HTTP/3.0":
		return ProtoHTTP3
	}
	return p
}

// IsHTTP2 reports whether p names HTTP/2.
func IsHTTP2(p string) bool { return NormalizeProto(p) == ProtoHTTP2 }

// ProtoFromALPN maps a negotiated ALPN protocol ID to an HTTP version. It
// returns "" for IDs that do not determine the version on their own
// ("http/1.1" also covers HTTP/1.0 request lines, so callers use the
// request line in that case).
func ProtoFromALPN(id string) string {
	switch id {
	case "h2":
		return ProtoHTTP2
	case "h3":
		return ProtoHTTP3
	}
	return ""
}

// IsPseudoHeader reports whether name is an HTTP/2 (or HTTP/3) pseudo-header
// such as ":authority".
func IsPseudoHeader(name string) bool { return len(name) > 1 && name[0] == ':' }

// Authority returns the request's authority: the :authority pseudo-header for
// HTTP/2, otherwise (or if absent) the Host header.
func (r *Request) Authority() string {
	if a := r.Headers.Get(":authority"); a != "" {
		return a
	}
	return r.Headers.Get("Host")
}

// connectionSpecific lists HTTP/1 connection-level fields, which HTTP/2
// forbids (RFC 9113 §8.2.2).
var connectionSpecific = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-connection": true, "transfer-encoding": true, "upgrade": true,
}

// IsConnectionSpecific reports whether name is a connection-specific
// header that must not be sent in an HTTP/2 message.
func IsConnectionSpecific(name string) bool { return connectionSpecific[strings.ToLower(name)] }

// ToHTTP1 returns the HTTP/1.1 request to send upstream for an HTTP/2
// request (RFC 9113 §8.3.1): pseudo-headers are removed, :authority becomes
// Host unless a Host field is present, split Cookie fields are joined with
// "; " (§8.2.3) and Content-Length is added when the body needs framing.
// Regular fields keep their order and spelling. Fields that HTTP/2 forbids
// are passed on unchanged if a user added them while editing: LightProxy is
// a testing tool, and sending what was written is what makes H2→H1 downgrade
// testing possible. The receiver is not modified. Requests that are not
// HTTP/2 are returned unchanged.
func (r *Request) ToHTTP1() *Request {
	if !IsHTTP2(r.Proto) {
		return r
	}
	out := &Request{Method: r.Method, Target: r.Target, Proto: ProtoHTTP11, Body: r.Body}
	authority := r.Headers.Get(":authority")
	if r.Method == "CONNECT" && authority != "" {
		out.Target = authority
	}
	if out.Target == "" {
		out.Target = "/"
	}
	var cookies []string
	cookieAt := -1
	hasHost, framed := false, false
	for _, h := range r.Headers {
		if IsPseudoHeader(h.Name) {
			continue
		}
		switch strings.ToLower(h.Name) {
		case "cookie":
			if cookieAt < 0 {
				cookieAt = len(out.Headers)
				out.Headers = append(out.Headers, h)
			}
			cookies = append(cookies, h.Value)
			continue
		case "host":
			hasHost = true
		case "content-length", "transfer-encoding":
			framed = true
		}
		out.Headers = append(out.Headers, h)
	}
	if cookieAt >= 0 {
		out.Headers[cookieAt].Value = strings.Join(cookies, "; ")
	}
	if !hasHost && authority != "" {
		out.Headers = append(Headers{{Name: "host", Value: authority}}, out.Headers...)
	}
	if !framed && (len(r.Body) > 0 || methodExpectsBody(r.Method)) {
		out.Headers = append(out.Headers, Header{Name: "content-length", Value: strconv.Itoa(len(r.Body))})
	}
	return out
}

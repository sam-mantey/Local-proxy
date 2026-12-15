package core

import (
	"bytes"
	"strings"
	"unicode/utf8"

	"lightproxy/internal/httpmsg"
	"lightproxy/internal/store"
)

// FlowSummary is a history row.
type FlowSummary struct {
	store.Flow
	URL string `json:"url"`
}

func summary(f *store.Flow) FlowSummary { return FlowSummary{Flow: *f, URL: f.URL()} }

// MessageView is a request or response prepared for display.
type MessageView struct {
	Raw       string           `json:"raw"`  // head + body (body decoded if Content-Encoding was set and body is text)
	Head      string           `json:"head"` // start line + headers
	StartLine string           `json:"startLine"`
	Headers   []httpmsg.Header `json:"headers"`
	// Body is the decoded body text ("" when binary). It is not sent to the
	// UI, which reads it from Raw; HTML is sent separately for rendering.
	Body        string `json:"-"`
	HTML        string `json:"html,omitempty"`
	IsBinary    bool   `json:"isBinary"`
	BodySize    int    `json:"bodySize"`    // size on the wire
	DecodedSize int    `json:"decodedSize"` // size after removing Content-Encoding
	ContentType string `json:"contentType"`
	Encoding    string `json:"encoding"`
	Truncated   bool   `json:"truncated"` // body text cut for display
}

// FlowDetail is a flow with parsed request and response.
type FlowDetail struct {
	FlowSummary
	Request  MessageView     `json:"request"`
	Response *MessageView    `json:"response"`
	Params   []httpmsg.Param `json:"params"`
	// The messages as captured, before they were edited while intercepted.
	OriginalRequest  *MessageView `json:"originalRequest"`
	OriginalResponse *MessageView `json:"originalResponse"`
}

const maxDisplayBody = 4 << 20

func viewOf(head []byte, headers httpmsg.Headers, body []byte) MessageView {
	v := MessageView{
		Head:        string(head),
		Headers:     headers,
		BodySize:    len(body),
		ContentType: headers.Get("Content-Type"),
		Encoding:    headers.Get("Content-Encoding"),
	}
	if v.Headers == nil {
		v.Headers = []httpmsg.Header{}
	}
	if i := bytes.Index(head, []byte("\r\n")); i >= 0 {
		v.StartLine = string(head[:i])
	}
	decoded := body
	if v.Encoding != "" {
		if d, err := httpmsg.DecodeBody(body, v.Encoding, 64<<20); err == nil {
			decoded = d
		}
	}
	v.DecodedSize = len(decoded)
	if looksBinary(decoded, httpmsg.MediaType(v.ContentType)) {
		v.IsBinary = true
		v.Raw = v.Head
		return v
	}
	if len(decoded) > maxDisplayBody {
		decoded = decoded[:maxDisplayBody]
		v.Truncated = true
	}
	v.Body = string(decoded)
	v.Raw = v.Head + v.Body
	if strings.Contains(httpmsg.MediaType(v.ContentType), "html") {
		v.HTML = v.Body
	}
	return v
}

func looksBinary(b []byte, mt string) bool {
	if len(b) == 0 {
		return false
	}
	sample := b
	if len(sample) > 8192 {
		sample = sample[:8192]
	}
	if bytes.IndexByte(sample, 0) >= 0 {
		return true
	}
	if httpmsg.IsTextual(mt) {
		return false
	}
	// Allow a split multi-byte rune at the end of the sample.
	for i := 0; i < 4 && len(sample) > 0; i++ {
		if utf8.Valid(sample) {
			return false
		}
		sample = sample[:len(sample)-1]
	}
	return true
}

func detailOf(f *store.Flow) FlowDetail {
	d := FlowDetail{FlowSummary: summary(f), Params: []httpmsg.Param{}}
	d.Request = requestView(f.Request)
	if req, err := httpmsg.ParseStoredRequest(f.Request); err == nil {
		if p := req.Params(); p != nil {
			d.Params = p
		}
	}
	if len(f.Response) > 0 {
		d.Response = responseView(f.Response)
	}
	if len(f.OrigRequest) > 0 {
		v := requestView(f.OrigRequest)
		d.OriginalRequest = &v
	}
	if len(f.OrigResponse) > 0 {
		d.OriginalResponse = responseView(f.OrigResponse)
	}
	return d
}

func requestView(raw []byte) MessageView {
	req, err := httpmsg.ParseStoredRequest(raw)
	if err != nil {
		return MessageView{Raw: string(raw), Headers: []httpmsg.Header{}}
	}
	head, _ := httpmsg.SplitRaw(raw)
	v := viewOf(head, req.Headers, req.Body)
	// The request is shown verbatim (never decoded) so it can be edited.
	if !v.IsBinary {
		v.Raw = string(raw)
	}
	return v
}

func responseView(raw []byte) *MessageView {
	resp, err := httpmsg.ParseStoredResponse(raw)
	if err != nil {
		return &MessageView{Raw: string(raw), Headers: []httpmsg.Header{}}
	}
	head, _ := httpmsg.SplitRaw(raw)
	v := viewOf(head, resp.Headers, resp.Body)
	return &v
}

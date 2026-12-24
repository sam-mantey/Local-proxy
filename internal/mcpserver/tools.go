// Package mcpserver exposes LightProxy to AI agents via the Model Context Protocol.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lightproxy/internal/core"
	"lightproxy/internal/store"
)

const instructions = `LightProxy is an intercepting HTTP/HTTPS proxy used for AUTHORISED security testing.
Typical workflow: list_history / find_in_flows to locate interesting requests -> get_flow to read them ->
analyze_flow for passive findings -> replay_flow or send_request to test variations -> compare_flows to diff responses.
Live traffic paused by the user appears in list_intercepted and can be forwarded (optionally edited) or dropped.
Only test targets you are authorised to test.`

// NewServer builds an MCP server bound to the engine.
func NewServer(e *core.Engine) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "lightproxy", Title: "LightProxy", Version: core.Version},
		&mcp.ServerOptions{Instructions: instructions})
	t := &tools{e: e}
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	f := false
	open := &mcp.ToolAnnotations{OpenWorldHint: nil, DestructiveHint: &f}

	mcp.AddTool(s, &mcp.Tool{Name: "proxy_status", Description: "Get proxy status: listening address, interception state, number of paused messages, CA fingerprint.", Annotations: ro}, t.status)
	mcp.AddTool(s, &mcp.Tool{Name: "list_history", Description: "List captured HTTP flows (newest first) with optional filters. Returns summaries; use get_flow for full content.", Annotations: ro}, t.listHistory)
	mcp.AddTool(s, &mcp.Tool{Name: "list_hosts", Description: "List hosts seen in history with flow counts.", Annotations: ro}, t.listHosts)
	mcp.AddTool(s, &mcp.Tool{Name: "get_site_map", Description: "List the Site Map: unique endpoints (method + URL without query) discovered through the proxy, with hit counts, latest status, scope status and the id of the latest flow (use get_flow for details).", Annotations: ro}, t.siteMap)
	mcp.AddTool(s, &mcp.Tool{Name: "get_flow", Description: "Get the full raw request and response of a flow. Response bodies are decoded (gzip/br/...) and truncated to max_body_bytes.", Annotations: ro}, t.getFlow)
	mcp.AddTool(s, &mcp.Tool{Name: "find_in_flows", Description: "Search recent flows with a regular expression and return matching snippets (e.g. find tokens, IDs, error messages).", Annotations: ro}, t.findInFlows)
	mcp.AddTool(s, &mcp.Tool{Name: "analyze_flow", Description: "Run passive security checks on a flow: security headers, cookie flags, CORS, reflected parameters, error/stack-trace leakage, secrets, technologies.", Annotations: ro}, t.analyzeFlow)
	mcp.AddTool(s, &mcp.Tool{Name: "compare_flows", Description: "Compare the responses of two flows: status, length, header differences and a line diff of the bodies.", Annotations: ro}, t.compareFlows)
	mcp.AddTool(s, &mcp.Tool{Name: "send_request", Description: "Send a raw request (Repeater). Line endings may be \\n. HTTP/1.x requests are sent as written; an HTTP/2 request (start line ending in HTTP/2, pseudo-headers such as :authority as header lines) is translated to HTTP/1.1 for the server, and the result says so. The result is recorded in history.", Annotations: open}, t.sendRequest)
	mcp.AddTool(s, &mcp.Tool{Name: "replay_flow", Description: "Resend a captured flow, optionally changing method, path, headers, body or target. The result is recorded in history.", Annotations: open}, t.replayFlow)
	mcp.AddTool(s, &mcp.Tool{Name: "open_in_repeater", Description: "Open a request in a new Repeater tab in the LightProxy UI, from a flow id or raw request.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &f}}, t.openInRepeater)
	mcp.AddTool(s, &mcp.Tool{Name: "annotate_flow", Description: "Set a highlight colour (red, orange, yellow, green, blue, purple or empty) and notes on a flow.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true}}, t.annotate)
	mcp.AddTool(s, &mcp.Tool{Name: "list_intercepted", Description: "List requests/responses currently paused by interception, including their raw content.", Annotations: ro}, t.listIntercepted)
	mcp.AddTool(s, &mcp.Tool{Name: "forward_intercepted", Description: "Forward a paused request/response, optionally replacing it with an edited raw message (Content-Length is fixed automatically)."}, t.forwardIntercepted)
	mcp.AddTool(s, &mcp.Tool{Name: "drop_intercepted", Description: "Drop a paused request/response."}, t.dropIntercepted)
	mcp.AddTool(s, &mcp.Tool{Name: "set_intercept", Description: "Enable or disable interception of requests and/or responses. Disabling releases paused messages.", Annotations: &mcp.ToolAnnotations{DestructiveHint: &f, IdempotentHint: true}}, t.setIntercept)
	return s
}

type tools struct{ e *core.Engine }

func jsonResult(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil, nil
}

func textResult(s string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}, nil, nil
}

func truncate(s string, n int) (string, bool) {
	if n <= 0 || len(s) <= n {
		return s, false
	}
	return s[:n] + fmt.Sprintf("\n…[truncated, %d more bytes]", len(s)-n), true
}

type empty struct{}

func (t *tools) status(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
	st := t.e.Status()
	s := t.e.Settings()
	return jsonResult(map[string]any{
		"proxyRunning": st.ProxyRunning, "proxyAddr": st.ProxyAddr, "proxyError": st.ProxyError,
		"interceptRequests": st.InterceptRequests, "interceptResponses": st.InterceptResponses,
		"pausedMessages": st.QueueLen, "caFingerprint": st.CAFingerprint, "scopeRules": t.e.ScopeRules(),
		"scopeNote":             "A URL is in scope when an enabled include rule matches and no enabled exclude rule does. Scope filters views; it never blocks traffic.",
		"agentInterceptControl": s.MCPAllowIntercept, "version": st.Version,
	})
}

type listHistoryIn struct {
	Query   string `json:"query,omitempty" jsonschema:"substring searched in raw requests and responses (including decoded bodies)"`
	Host    string `json:"host,omitempty" jsonschema:"substring of the host"`
	Method  string `json:"method,omitempty" jsonschema:"HTTP method, e.g. POST"`
	Status  string `json:"status,omitempty" jsonschema:"status code (200) or class (4xx)"`
	Source  string `json:"source,omitempty" jsonschema:"proxy, repeater or mcp"`
	MIME    string `json:"mime,omitempty" jsonschema:"substring of the response media type, e.g. json"`
	AfterID int64  `json:"after_id,omitempty" jsonschema:"only flows with id greater than this (to poll for new traffic)"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max rows (default 50, max 500)"`
	Offset  int    `json:"offset,omitempty"`
	InScope bool   `json:"in_scope_only,omitempty" jsonschema:"only flows inside the user's target scope"`
}

type flowRow struct {
	ID         int64  `json:"id"`
	Method     string `json:"method"`
	URL        string `json:"url"`
	Status     int    `json:"status"`
	MIME       string `json:"mime,omitempty"`
	RespLen    int    `json:"respLen"`
	DurationMs int64  `json:"ms"`
	Source     string `json:"source"`
	Time       string `json:"time"`
	Error      string `json:"error,omitempty"`
	Notes      string `json:"notes,omitempty"`
	Highlight  string `json:"highlight,omitempty"`
	Edited     bool   `json:"edited,omitempty"`
	// HTTP versions: client ↔ LightProxy, and LightProxy ↔ server.
	ClientProto   string `json:"clientProto,omitempty"`
	UpstreamProto string `json:"upstreamProto,omitempty"`
}

func rowOf(f core.FlowSummary) flowRow {
	return flowRow{ID: f.ID, Method: f.Method, URL: f.URL, Status: f.Status, MIME: f.MIME, RespLen: f.RespLen,
		DurationMs: f.DurationMs, Source: f.Source, Time: f.Time.Format("2006-01-02 15:04:05"), Error: f.Error,
		Notes: f.Notes, Highlight: f.Highlight, Edited: f.Edited, ClientProto: f.ClientProto, UpstreamProto: f.UpstreamProto}
}

func (t *tools) listHistory(ctx context.Context, _ *mcp.CallToolRequest, in listHistoryIn) (*mcp.CallToolResult, any, error) {
	if in.Limit <= 0 {
		in.Limit = 50
	}
	if in.Limit > 500 {
		in.Limit = 500
	}
	flows, total, err := t.e.History(ctx, store.Filter{Query: in.Query, Host: in.Host, Method: in.Method, Status: in.Status,
		Source: in.Source, MIME: in.MIME, AfterID: in.AfterID, Limit: in.Limit, Offset: in.Offset, ScopeOnly: in.InScope})
	if err != nil {
		return nil, nil, err
	}
	rows := make([]flowRow, len(flows))
	for i, f := range flows {
		rows[i] = rowOf(f)
	}
	return jsonResult(map[string]any{"total": total, "returned": len(rows), "flows": rows})
}

func (t *tools) listHosts(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
	h, err := t.e.Store.Hosts(ctx)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(h)
}

type getFlowIn struct {
	ID           int64  `json:"id" jsonschema:"flow id"`
	Part         string `json:"part,omitempty" jsonschema:"request, response or both (default both)"`
	MaxBodyBytes int    `json:"max_body_bytes,omitempty" jsonschema:"truncate each message to this many bytes (default 20000)"`
}

func (t *tools) getFlow(ctx context.Context, _ *mcp.CallToolRequest, in getFlowIn) (*mcp.CallToolResult, any, error) {
	d, err := t.e.Flow(ctx, in.ID)
	if err != nil {
		return nil, nil, err
	}
	if in.MaxBodyBytes <= 0 {
		in.MaxBodyBytes = 20000
	}
	part := strings.ToLower(in.Part)
	out := map[string]any{"flow": rowOf(d.FlowSummary), "target": map[string]any{"host": d.Host, "port": d.Port, "tls": d.Scheme == "https"}}
	if part == "" || part == "both" || part == "request" {
		r, tr := truncate(d.Request.Raw, in.MaxBodyBytes)
		out["request"] = r
		out["requestTruncated"] = tr
		if len(d.Params) > 0 {
			out["params"] = d.Params
		}
	}
	if (part == "" || part == "both" || part == "response") && d.Response != nil {
		raw := d.Response.Raw
		if d.Response.IsBinary {
			raw += fmt.Sprintf("[binary body, %d bytes, %s]", d.Response.DecodedSize, d.Response.ContentType)
		}
		r, tr := truncate(raw, in.MaxBodyBytes)
		out["response"] = r
		out["responseTruncated"] = tr
		if d.Response.Encoding != "" {
			out["responseNote"] = "body decoded from Content-Encoding: " + d.Response.Encoding
		}
	}
	// Traffic edited while intercepted: the request/response above is what was
	// sent; these are the messages as originally captured.
	if d.OriginalRequest != nil && (part == "" || part == "both" || part == "request") {
		out["originalRequest"], _ = truncate(d.OriginalRequest.Raw, in.MaxBodyBytes)
	}
	if d.OriginalResponse != nil && (part == "" || part == "both" || part == "response") {
		out["originalResponse"], _ = truncate(d.OriginalResponse.Raw, in.MaxBodyBytes)
	}
	return jsonResult(out)
}

type findIn struct {
	Pattern string `json:"pattern" jsonschema:"Go regular expression, e.g. (?i)api[_-]?key"`
	Where   string `json:"where,omitempty" jsonschema:"request, response or both (default both)"`
	Host    string `json:"host,omitempty" jsonschema:"restrict to hosts containing this substring"`
	Scan    int    `json:"scan,omitempty" jsonschema:"number of most recent flows to scan (default 500, max 5000)"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max matches to return (default 50)"`
}

func (t *tools) findInFlows(ctx context.Context, _ *mcp.CallToolRequest, in findIn) (*mcp.CallToolResult, any, error) {
	re, err := regexp.Compile(in.Pattern)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid pattern: %w", err)
	}
	if in.Scan <= 0 {
		in.Scan = 500
	}
	if in.Scan > 5000 {
		in.Scan = 5000
	}
	if in.Limit <= 0 {
		in.Limit = 50
	}
	flows, err := t.e.Store.List(ctx, store.Filter{Host: in.Host, Limit: in.Scan})
	if err != nil {
		return nil, nil, err
	}
	type match struct {
		ID      int64  `json:"id"`
		URL     string `json:"url"`
		In      string `json:"in"`
		Match   string `json:"match"`
		Context string `json:"context"`
	}
	var out []match
	where := strings.ToLower(in.Where)
	for _, fs := range flows {
		if len(out) >= in.Limit || ctx.Err() != nil {
			break
		}
		d, err := t.e.Flow(ctx, fs.ID)
		if err != nil {
			continue
		}
		check := func(name, text string) {
			for _, loc := range re.FindAllStringIndex(text, 3) {
				if len(out) >= in.Limit {
					return
				}
				a, b := max(0, loc[0]-80), min(len(text), loc[1]+80)
				m := text[loc[0]:loc[1]]
				if len(m) > 200 {
					m = m[:200] + "…"
				}
				out = append(out, match{ID: d.ID, URL: d.URL, In: name, Match: m, Context: strings.ReplaceAll(text[a:b], "\r\n", "\n")})
			}
		}
		if where == "" || where == "both" || where == "request" {
			check("request", d.Request.Raw)
		}
		if (where == "" || where == "both" || where == "response") && d.Response != nil {
			check("response", d.Response.Raw)
		}
	}
	return jsonResult(map[string]any{"scanned": len(flows), "matches": out})
}

type idIn struct {
	ID int64 `json:"id" jsonschema:"flow id"`
}

func (t *tools) analyzeFlow(ctx context.Context, _ *mcp.CallToolRequest, in idIn) (*mcp.CallToolResult, any, error) {
	r, err := t.e.Analyze(ctx, in.ID)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(r)
}

type compareIn struct {
	A int64 `json:"a" jsonschema:"first flow id"`
	B int64 `json:"b" jsonschema:"second flow id"`
}

func (t *tools) compareFlows(ctx context.Context, _ *mcp.CallToolRequest, in compareIn) (*mcp.CallToolResult, any, error) {
	a, err := t.e.Flow(ctx, in.A)
	if err != nil {
		return nil, nil, err
	}
	b, err := t.e.Flow(ctx, in.B)
	if err != nil {
		return nil, nil, err
	}
	if a.Response == nil || b.Response == nil {
		return nil, nil, errors.New("both flows need a response")
	}
	hdr := map[string][2]string{}
	for _, h := range a.Response.Headers {
		v := hdr[strings.ToLower(h.Name)]
		v[0] = h.Value
		hdr[strings.ToLower(h.Name)] = v
	}
	for _, h := range b.Response.Headers {
		v := hdr[strings.ToLower(h.Name)]
		v[1] = h.Value
		hdr[strings.ToLower(h.Name)] = v
	}
	var hdiff []string
	for k, v := range hdr {
		if v[0] != v[1] && k != "date" {
			hdiff = append(hdiff, fmt.Sprintf("%s: %q -> %q", k, v[0], v[1]))
		}
	}
	diff := LineDiff(a.Response.Body, b.Response.Body, 400)
	return jsonResult(map[string]any{
		"status":        [2]int{a.Status, b.Status},
		"length":        [2]int{a.Response.DecodedSize, b.Response.DecodedSize},
		"timeMs":        [2]int64{a.DurationMs, b.DurationMs},
		"headerChanges": hdiff,
		"bodyIdentical": a.Response.Body == b.Response.Body,
		"bodyDiff":      diff,
	})
}

type sendIn struct {
	Raw      string `json:"raw" jsonschema:"full raw HTTP request including request line, headers, blank line and body"`
	Host     string `json:"host" jsonschema:"target host (connect address)"`
	Port     int    `json:"port,omitempty" jsonschema:"target port (default 443 if tls else 80)"`
	TLS      bool   `json:"tls,omitempty" jsonschema:"use HTTPS"`
	NoFixLen bool   `json:"no_fix_content_length,omitempty" jsonschema:"keep Content-Length exactly as written (default: fix it)"`
	MaxBody  int    `json:"max_body_bytes,omitempty" jsonschema:"truncate the returned response (default 20000)"`
}

func (t *tools) sendResult(r core.SendResult, maxBody int) (*mcp.CallToolResult, any, error) {
	if maxBody <= 0 {
		maxBody = 20000
	}
	out := map[string]any{"flowId": r.FlowID, "status": r.Status, "durationMs": r.DurationMs,
		"requestProto": r.RequestProto, "sentProto": r.SentProto}
	if r.ResponseProto != "" {
		out["responseProto"] = r.ResponseProto
	}
	if r.RequestProto != r.SentProto {
		// Say so explicitly: the request as written is not what went out.
		out["sent"], _ = truncate(r.Sent, maxBody)
		out["note"] = "LightProxy's upstream connections are HTTP/1.1, so the " + r.RequestProto + " request was translated (see sent)"
	}
	if r.Error != "" {
		out["error"] = r.Error
	}
	if r.Response != nil {
		raw := r.Response.Raw
		if r.Response.IsBinary {
			raw += fmt.Sprintf("[binary body, %d bytes]", r.Response.DecodedSize)
		}
		s, tr := truncate(raw, maxBody)
		out["response"] = s
		out["truncated"] = tr
	}
	return jsonResult(out)
}

func (t *tools) sendRequest(ctx context.Context, _ *mcp.CallToolRequest, in sendIn) (*mcp.CallToolResult, any, error) {
	r, err := t.e.Send(ctx, core.SendRequest{Host: in.Host, Port: in.Port, TLS: in.TLS, Raw: in.Raw, FixLength: !in.NoFixLen, Source: "mcp"})
	if err != nil {
		return nil, nil, err
	}
	return t.sendResult(r, in.MaxBody)
}

type replayIn struct {
	ID            int64             `json:"id" jsonschema:"flow id to resend"`
	Method        string            `json:"method,omitempty"`
	Path          string            `json:"path,omitempty" jsonschema:"new request target, e.g. /api/users/2?x=1"`
	SetHeaders    map[string]string `json:"set_headers,omitempty" jsonschema:"headers to add or replace"`
	RemoveHeaders []string          `json:"remove_headers,omitempty"`
	Body          *string           `json:"body,omitempty" jsonschema:"replacement body (Content-Length is updated)"`
	Host          string            `json:"host,omitempty" jsonschema:"send to a different host (also sets the Host header)"`
	Port          int               `json:"port,omitempty"`
	TLS           *bool             `json:"tls,omitempty"`
	MaxBody       int               `json:"max_body_bytes,omitempty"`
}

func (t *tools) replayFlow(ctx context.Context, _ *mcp.CallToolRequest, in replayIn) (*mcp.CallToolResult, any, error) {
	r, err := t.e.Replay(ctx, in.ID, core.Modification{Method: in.Method, Path: in.Path, SetHeaders: in.SetHeaders,
		RemoveHeaders: in.RemoveHeaders, Body: in.Body, Host: in.Host, Port: in.Port, TLS: in.TLS}, "mcp")
	if err != nil {
		return nil, nil, err
	}
	return t.sendResult(r, in.MaxBody)
}

type openIn struct {
	FlowID int64  `json:"flow_id,omitempty" jsonschema:"open this flow's request"`
	Raw    string `json:"raw,omitempty" jsonschema:"or a raw request (requires host)"`
	Host   string `json:"host,omitempty"`
	Port   int    `json:"port,omitempty"`
	TLS    bool   `json:"tls,omitempty"`
	Name   string `json:"name,omitempty" jsonschema:"tab title"`
}

func (t *tools) openInRepeater(ctx context.Context, _ *mcp.CallToolRequest, in openIn) (*mcp.CallToolResult, any, error) {
	var tab core.RepeaterTab
	if in.FlowID > 0 {
		var err error
		if tab, err = t.e.TabFromFlow(ctx, in.FlowID); err != nil {
			return nil, nil, err
		}
	} else {
		if in.Raw == "" || in.Host == "" {
			return nil, nil, errors.New("provide flow_id, or raw and host")
		}
		port := in.Port
		if port == 0 {
			port = map[bool]int{true: 443, false: 80}[in.TLS]
		}
		tab = core.RepeaterTab{Name: "AI: " + in.Host, Host: in.Host, Port: port, TLS: in.TLS, Raw: in.Raw}
	}
	if in.Name != "" {
		tab.Name = in.Name
	}
	t.e.OpenInRepeater(tab)
	return textResult("Opened Repeater tab \"" + tab.Name + "\" in the LightProxy UI.")
}

type annotateIn struct {
	ID        int64  `json:"id"`
	Highlight string `json:"highlight,omitempty" jsonschema:"red, orange, yellow, green, blue, purple or empty"`
	Notes     string `json:"notes,omitempty"`
}

var validHighlight = map[string]bool{"": true, "red": true, "orange": true, "yellow": true, "green": true, "blue": true, "purple": true}

func (t *tools) annotate(ctx context.Context, _ *mcp.CallToolRequest, in annotateIn) (*mcp.CallToolResult, any, error) {
	if !validHighlight[in.Highlight] {
		return nil, nil, fmt.Errorf("invalid highlight %q", in.Highlight)
	}
	if err := t.e.Annotate(ctx, in.ID, in.Highlight, in.Notes); err != nil {
		return nil, nil, err
	}
	return textResult("ok")
}

func (t *tools) checkIntercept() error {
	if !t.e.Settings().MCPAllowIntercept {
		return errors.New("agent control of live interception is disabled in LightProxy settings")
	}
	return nil
}

func (t *tools) listIntercepted(ctx context.Context, _ *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
	items := t.e.Queue.List()
	for i := range items {
		items[i].Raw, _ = truncate(items[i].Raw, 50000)
	}
	return jsonResult(map[string]any{"interceptRequests": t.e.Status().InterceptRequests, "items": items})
}

type forwardIn struct {
	ID                int64  `json:"id" jsonschema:"intercepted item id (from list_intercepted)"`
	Raw               string `json:"raw,omitempty" jsonschema:"edited raw message; omit to forward unchanged"`
	InterceptResponse bool   `json:"intercept_response,omitempty" jsonschema:"for requests: also pause the response"`
}

func (t *tools) forwardIntercepted(ctx context.Context, _ *mcp.CallToolRequest, in forwardIn) (*mcp.CallToolResult, any, error) {
	if err := t.checkIntercept(); err != nil {
		return nil, nil, err
	}
	if err := t.e.ForwardIntercepted(in.ID, in.Raw, in.InterceptResponse); err != nil {
		return nil, nil, err
	}
	return textResult("forwarded")
}

type dropIn struct {
	ID int64 `json:"id" jsonschema:"intercepted item id"`
}

func (t *tools) dropIntercepted(ctx context.Context, _ *mcp.CallToolRequest, in dropIn) (*mcp.CallToolResult, any, error) {
	if err := t.checkIntercept(); err != nil {
		return nil, nil, err
	}
	if err := t.e.DropIntercepted(in.ID); err != nil {
		return nil, nil, err
	}
	return textResult("dropped")
}

type setInterceptIn struct {
	Requests  bool `json:"requests" jsonschema:"intercept requests"`
	Responses bool `json:"responses,omitempty" jsonschema:"intercept responses"`
}

func (t *tools) setIntercept(ctx context.Context, _ *mcp.CallToolRequest, in setInterceptIn) (*mcp.CallToolResult, any, error) {
	if err := t.checkIntercept(); err != nil {
		return nil, nil, err
	}
	if err := t.e.SetIntercept(in.Requests, in.Responses); err != nil {
		return nil, nil, err
	}
	return textResult(fmt.Sprintf("intercept requests=%v responses=%v", in.Requests, in.Responses))
}

type siteMapIn struct {
	Host    string `json:"host,omitempty" jsonschema:"only hosts containing this substring"`
	Path    string `json:"path,omitempty" jsonschema:"only paths containing this substring"`
	InScope bool   `json:"in_scope_only,omitempty" jsonschema:"only endpoints inside the user's target scope"`
	Limit   int    `json:"limit,omitempty" jsonschema:"max endpoints (default 200, max 2000)"`
}

type endpointRow struct {
	Method     string `json:"method"`
	URL        string `json:"url"`
	Status     int    `json:"status"`
	Hits       int    `json:"hits"`
	MIME       string `json:"mime,omitempty"`
	Title      string `json:"title,omitempty"`
	Params     bool   `json:"params,omitempty"`
	InScope    bool   `json:"inScope"`
	Excluded   bool   `json:"excluded,omitempty"`
	LastFlowID int64  `json:"lastFlowId"`
}

func (t *tools) siteMap(ctx context.Context, _ *mcp.CallToolRequest, in siteMapIn) (*mcp.CallToolResult, any, error) {
	if in.Limit <= 0 {
		in.Limit = 200
	}
	in.Limit = min(in.Limit, 2000)
	sm, err := t.e.SiteMap(ctx, 0, 0)
	if err != nil {
		return nil, nil, err
	}
	eps := sm.Endpoints
	sort.Slice(eps, func(i, j int) bool {
		a, b := eps[i], eps[j]
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.Scheme != b.Scheme || a.Port != b.Port {
			return a.Scheme+strconv.Itoa(a.Port) < b.Scheme+strconv.Itoa(b.Port)
		}
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		return a.Method < b.Method
	})
	rows := []endpointRow{}
	matched := 0
	hosts := map[string]bool{}
	for _, e := range eps {
		if (in.Host != "" && !strings.Contains(e.Host, strings.ToLower(in.Host))) || (in.Path != "" && !strings.Contains(e.Path, in.Path)) || (in.InScope && !e.InScope) {
			continue
		}
		matched++
		hosts[e.Host] = true
		if len(rows) < in.Limit {
			rows = append(rows, endpointRow{Method: e.Method, URL: e.Target().URL(), Status: e.Status, Hits: e.Hits, MIME: e.MIME,
				Title: e.Title, Params: e.Params, InScope: e.InScope, Excluded: e.Excluded, LastFlowID: e.LastFlowID})
		}
	}
	return jsonResult(map[string]any{"endpoints": matched, "hosts": len(hosts), "returned": len(rows), "scopeDefined": sm.Defined, "items": rows})
}

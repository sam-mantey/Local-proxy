// Package core wires the proxy, intercept queue, sender and store together
// and exposes a single API used by the desktop UI, MCP server and CLI.
package core

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"lightproxy/internal/analyze"
	"lightproxy/internal/ca"
	"lightproxy/internal/httpmsg"
	"lightproxy/internal/intercept"
	"lightproxy/internal/proxy"
	"lightproxy/internal/scope"
	"lightproxy/internal/sender"
	"lightproxy/internal/store"
)

// Version of LightProxy.
var Version = "0.5.0"

// Options for creating an Engine.
type Options struct {
	ConfigDir string // default ~/.config/lightproxy
	DataDir   string // default ~/.local/share/lightproxy
	Logger    *slog.Logger
}

// Engine is the application core.
type Engine struct {
	log       *slog.Logger
	configDir string
	dataDir   string

	CA     *ca.Authority
	Store  *store.Store
	Sender *sender.Sender
	Queue  *intercept.Queue
	Bus    *Bus

	mu         sync.RWMutex
	settings   Settings
	proxy      *proxy.Proxy
	proxyErr   string
	mcpRunning bool
	mcpURL     string
	mcpErr     string
	scopeRules []scope.Rule
	// configReports are the configuration files loaded since startup.
	configReports []ConfigReport

	scopeM atomic.Pointer[scope.Matcher]

	ctx    context.Context
	cancel context.CancelFunc
}

// Status is a snapshot of the engine state.
type Status struct {
	Version            string `json:"version"`
	ProxyRunning       bool   `json:"proxyRunning"`
	ProxyAddr          string `json:"proxyAddr"`
	ProxyError         string `json:"proxyError"`
	InterceptRequests  bool   `json:"interceptRequests"`
	InterceptResponses bool   `json:"interceptResponses"`
	QueueLen           int    `json:"queueLen"`
	MCPRunning         bool   `json:"mcpRunning"`
	MCPURL             string `json:"mcpUrl"`
	MCPError           string `json:"mcpError"`
	CAFingerprint      string `json:"caFingerprint"`
	CAPath             string `json:"caPath"`
	ConfigDir          string `json:"configDir"`
	DataDir            string `json:"dataDir"`
}

// DefaultDirs returns the XDG config and data directories for LightProxy.
func DefaultDirs() (configDir, dataDir string) {
	home, _ := os.UserHomeDir()
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	data := os.Getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(cfg, "lightproxy"), filepath.Join(data, "lightproxy")
}

// New creates an engine, loading settings, the CA and the history database.
// The proxy is not started; call StartProxy.
func New(opts Options) (*Engine, error) {
	dc, dd := DefaultDirs()
	if opts.ConfigDir == "" {
		opts.ConfigDir = dc
	}
	if opts.DataDir == "" {
		opts.DataDir = dd
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	e := &Engine{log: opts.Logger, configDir: opts.ConfigDir, dataDir: opts.DataDir, Bus: newBus()}
	e.ctx, e.cancel = context.WithCancel(context.Background())

	s, err := loadSettings(e.settingsPath())
	if err != nil {
		e.log.Warn("settings", "err", err)
	}
	e.settings = s

	if e.CA, err = ca.LoadOrCreate(opts.ConfigDir); err != nil {
		return nil, fmt.Errorf("loading CA: %w", err)
	}
	if e.Store, err = store.Open(filepath.Join(opts.DataDir, "history.db")); err != nil {
		return nil, fmt.Errorf("opening history: %w", err)
	}
	if err := e.loadScope(); err != nil {
		e.Store.Close()
		return nil, fmt.Errorf("loading scope: %w", err)
	}
	if e.Store.NeedsBackfill() {
		go e.backfill()
	}
	e.Sender = sender.New(e.senderOptions(s))
	e.Queue = intercept.New(func() {
		e.Bus.Emit(EventQueue, e.Queue.List())
		e.Bus.Emit(EventStatus, e.Status())
	})
	return e, nil
}

func (e *Engine) settingsPath() string { return filepath.Join(e.configDir, "settings.json") }

func (e *Engine) senderOptions(s Settings) sender.Options {
	return sender.Options{Timeout: time.Duration(s.TimeoutSec) * time.Second, UpstreamProxy: s.UpstreamProxy}
}

// Close stops everything and closes the database.
func (e *Engine) Close() {
	e.cancel()
	e.Queue.ForwardAll()
	_ = e.StopProxy()
	e.Sender.CloseIdle()
	_ = e.Store.Close()
}

// Settings returns a copy of the current settings.
func (e *Engine) Settings() Settings {
	e.mu.RLock()
	defer e.mu.RUnlock()
	s := e.settings
	// Copy slices and never return nil: the UI expects JSON arrays, not null.
	clone := func(in []string) []string { return append(make([]string, 0, len(in)), in...) }
	s.InterceptSkipExt = clone(s.InterceptSkipExt)
	s.Scope = clone(s.Scope)
	s.Passthrough = clone(s.Passthrough)
	s.StartupConfigFiles = clone(s.StartupConfigFiles)
	return s
}

// UpdateSettings validates, persists and applies new settings.
func (e *Engine) UpdateSettings(s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	e.mu.Lock()
	old := e.settings
	e.settings = s
	running := e.proxy != nil && e.proxy.Running()
	e.mu.Unlock()
	if err := saveSettings(e.settingsPath(), s); err != nil {
		e.log.Warn("saving settings", "err", err)
	}
	if old.UpstreamProxy != s.UpstreamProxy || old.TimeoutSec != s.TimeoutSec {
		e.Sender.SetOptions(e.senderOptions(s))
	}
	if !s.InterceptRequests && old.InterceptRequests {
		e.forwardPending(intercept.KindRequest)
	}
	if !s.InterceptResponses && old.InterceptResponses {
		e.forwardPending(intercept.KindResponse)
	}
	var err error
	if running && (old.ProxyAddr != s.ProxyAddr || old.MaxBodyMB != s.MaxBodyMB || old.HTTP2 != s.HTTP2) {
		_ = e.StopProxy()
		err = e.StartProxy()
	}
	e.Bus.Emit(EventSettings, e.Settings())
	e.Bus.Emit(EventStatus, e.Status())
	return err
}

func (e *Engine) forwardPending(kind intercept.Kind) {
	for _, it := range e.Queue.List() {
		if it.Kind == kind {
			_ = e.Queue.Resolve(it.ID, intercept.Decision{Action: intercept.Forward})
		}
	}
}

// SetIntercept toggles request/response interception.
func (e *Engine) SetIntercept(requests, responses bool) error {
	s := e.Settings()
	s.InterceptRequests, s.InterceptResponses = requests, responses
	return e.UpdateSettings(s)
}

// StartProxy starts the proxy listener using current settings.
func (e *Engine) StartProxy() error {
	s := e.Settings()
	p := proxy.New(proxy.Config{
		CA:      e.CA,
		Sender:  e.Sender,
		MaxBody: int64(s.MaxBodyMB) << 20,
		Logger:  e.log,
		HTTP2:   s.HTTP2,
		Hooks: proxy.Hooks{
			OnRequest:    e.onRequest,
			WantResponse: e.wantResponse,
			OnResponse:   e.onResponse,
			OnComplete:   e.onComplete,
			Passthrough: func(host string) bool {
				return MatchHost(e.Settings().Passthrough, host)
			},
		},
	})
	err := p.Start(s.ProxyAddr)
	e.mu.Lock()
	if err != nil {
		e.proxyErr = err.Error()
	} else {
		e.proxy, e.proxyErr = p, ""
	}
	e.mu.Unlock()
	e.Bus.Emit(EventStatus, e.Status())
	return err
}

// StopProxy stops the proxy listener.
func (e *Engine) StopProxy() error {
	e.mu.Lock()
	p := e.proxy
	e.proxy = nil
	e.mu.Unlock()
	if p == nil {
		return nil
	}
	e.Queue.ForwardAll()
	err := p.Stop()
	e.Bus.Emit(EventStatus, e.Status())
	return err
}

// SetMCPStatus is called by the MCP server manager.
func (e *Engine) SetMCPStatus(running bool, url, errMsg string) {
	e.mu.Lock()
	e.mcpRunning, e.mcpURL, e.mcpErr = running, url, errMsg
	e.mu.Unlock()
	e.Bus.Emit(EventStatus, e.Status())
}

// Status returns the current status.
func (e *Engine) Status() Status {
	e.mu.RLock()
	defer e.mu.RUnlock()
	st := Status{
		Version:            Version,
		ProxyAddr:          e.settings.ProxyAddr,
		ProxyError:         e.proxyErr,
		InterceptRequests:  e.settings.InterceptRequests,
		InterceptResponses: e.settings.InterceptResponses,
		QueueLen:           e.Queue.Len(),
		MCPRunning:         e.mcpRunning,
		MCPURL:             e.mcpURL,
		MCPError:           e.mcpErr,
		CAFingerprint:      e.CA.Fingerprint(),
		CAPath:             filepath.Join(e.configDir, "ca.crt"),
		ConfigDir:          e.configDir,
		DataDir:            e.dataDir,
	}
	if e.proxy != nil && e.proxy.Running() {
		st.ProxyRunning = true
		st.ProxyAddr = e.proxy.Addr()
	}
	return st
}

// ---- proxy hooks ----

func (e *Engine) inInterceptRules(t sender.Target, req *httpmsg.Request) bool {
	s := e.Settings()
	if s.InterceptScopeOnly && !e.Scope().Match(scope.Target{Scheme: t.Scheme(), Host: t.Host, Port: t.Port, Path: req.Path()}) {
		return false
	}
	p := req.Path()
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	ext := strings.TrimPrefix(strings.ToLower(path.Ext(p)), ".")
	if ext != "" {
		for _, x := range s.InterceptSkipExt {
			if x == ext {
				return false
			}
		}
	}
	return true
}

func targetURL(t sender.Target, p string) string {
	f := store.Flow{Scheme: t.Scheme(), Host: t.Host, Port: t.Port, Path: p}
	return f.URL()
}

func (e *Engine) onRequest(ctx context.Context, ex *proxy.Exchange) bool {
	s := e.Settings()
	if !s.InterceptRequests || !e.inInterceptRules(ex.Target, ex.Request) {
		return true
	}
	d := e.Queue.Wait(ctx, &intercept.Item{
		Kind:   intercept.KindRequest,
		Method: ex.Request.Method,
		URL:    targetURL(ex.Target, ex.Request.Path()),
		Host:   ex.Target.Host, Port: ex.Target.Port, TLS: ex.Target.TLS,
		Raw:         string(ex.Request.Bytes()),
		ClientProto: ex.ClientProto,
		// What the request will go out as: HTTP/2 is translated for the
		// HTTP/1.1 upstream connection.
		UpstreamProto: httpmsg.NormalizeProto(ex.Request.ToHTTP1().Proto),
	})
	if d.Action == intercept.Drop {
		return false
	}
	ex.InterceptResponse = d.InterceptResponse
	if len(d.Raw) > 0 && string(d.Raw) != string(ex.Request.Bytes()) {
		r, err := httpmsg.ParseEditedRequest(d.Raw, true)
		if err != nil {
			e.log.Warn("edited request is invalid; forwarding original", "err", err)
			return true
		}
		ex.OrigRequest = ex.Request.Bytes()
		ex.Request, ex.ReqEdited = r, true
	}
	return true
}

func (e *Engine) wantResponse(ex *proxy.Exchange) bool {
	if ex.InterceptResponse {
		return true
	}
	s := e.Settings()
	return s.InterceptResponses && e.inInterceptRules(ex.Target, ex.Request)
}

func (e *Engine) onResponse(ctx context.Context, ex *proxy.Exchange) bool {
	resp := ex.Response
	// Decode compressed bodies so the user can read and edit them.
	if enc := resp.Headers.Get("Content-Encoding"); enc != "" && len(resp.Body) > 0 {
		if dec, err := httpmsg.DecodeBody(resp.Body, enc, int64(e.Settings().MaxBodyMB)<<20); err == nil {
			r := *resp
			r.Body = dec
			r.Headers = resp.Headers.Del("Content-Encoding").Set("Content-Length", strconv.Itoa(len(dec)))
			resp = &r
			ex.Response = resp
		}
	}
	original := string(resp.Bytes())
	d := e.Queue.Wait(ctx, &intercept.Item{
		Kind:   intercept.KindResponse,
		Method: ex.Request.Method,
		URL:    targetURL(ex.Target, ex.Request.Path()),
		Host:   ex.Target.Host, Port: ex.Target.Port, TLS: ex.Target.TLS,
		Status:        resp.StatusCode,
		Raw:           original,
		Request:       string(ex.Request.Head()),
		ClientProto:   ex.ClientProto,
		UpstreamProto: ex.UpstreamProto,
	})
	if d.Action == intercept.Drop {
		return false
	}
	if len(d.Raw) > 0 && string(d.Raw) != original {
		r, err := httpmsg.ParseEditedResponse(d.Raw, true)
		if err != nil {
			e.log.Warn("edited response is invalid; forwarding original", "err", err)
			return true
		}
		ex.OrigResponse = []byte(original)
		ex.Response, ex.RespEdited = r, true
	}
	return true
}

func (e *Engine) onComplete(ex *proxy.Exchange) {
	f := &store.Flow{
		Time:          ex.Start,
		Source:        "proxy",
		Scheme:        ex.Target.Scheme(),
		Host:          ex.Target.Host,
		Port:          ex.Target.Port,
		Method:        ex.Request.Method,
		Path:          ex.Request.Path(),
		Request:       ex.Request.Bytes(),
		ReqLen:        len(ex.Request.Body),
		DurationMs:    ex.Duration.Milliseconds(),
		Edited:        ex.ReqEdited || ex.RespEdited,
		OrigRequest:   ex.OrigRequest,
		OrigResponse:  ex.OrigResponse,
		IP:            ex.RemoteIP,
		ListenerPort:  ex.ListenerPort,
		ClientProto:   ex.ClientProto,
		UpstreamProto: ex.UpstreamProto,
	}
	if ex.Err != nil {
		f.Error = ex.Err.Error()
		if proxy.IsDropped(ex.Err) {
			f.Error = "dropped"
		}
	}
	if ex.Response != nil {
		fillResponse(f, ex.Response)
		if ex.Truncated {
			f.Notes = "response body truncated (streamed)"
		}
	}
	e.record(f)
}

func fillResponse(f *store.Flow, resp *httpmsg.Response) {
	f.Status = resp.StatusCode
	f.Response = resp.Bytes()
	f.RespLen = len(resp.Body)
	f.MIME = httpmsg.MediaType(resp.Headers.Get("Content-Type"))
	body := resp.Body
	if enc := resp.Headers.Get("Content-Encoding"); enc != "" && len(resp.Body) > 0 && httpmsg.IsTextual(f.MIME) {
		if dec, err := httpmsg.DecodeBody(resp.Body, enc, 4<<20); err == nil {
			f.Search = string(dec)
			body = dec
		}
	}
	if strings.Contains(f.MIME, "html") {
		f.Title = htmlTitle(body)
	}
}

var titleRe = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// htmlTitle extracts the <title> of an HTML document (searching the first
// 128 KiB), unescaped and whitespace-collapsed.
func htmlTitle(body []byte) string {
	if len(body) > 128<<10 {
		body = body[:128<<10]
	}
	m := titleRe.FindSubmatch(body)
	if m == nil {
		return ""
	}
	t := strings.Join(strings.Fields(html.UnescapeString(string(m[1]))), " ")
	if r := []rune(t); len(r) > 200 {
		t = string(r[:200]) + "…"
	}
	return t
}

// backfill fills derived columns for flows recorded by an older version.
func (e *Engine) backfill() {
	start := time.Now()
	err := e.Store.Backfill(e.ctx, func(mime string, raw []byte) string {
		resp, err := httpmsg.ParseStoredResponse(raw)
		if err != nil {
			return ""
		}
		body := resp.Body
		if enc := resp.Headers.Get("Content-Encoding"); enc != "" {
			if dec, err := httpmsg.DecodeBody(body, enc, 4<<20); err == nil {
				body = dec
			}
		}
		return htmlTitle(body)
	})
	if err != nil {
		e.log.Warn("upgrading history", "err", err)
		return
	}
	e.log.Info("history upgraded", "took", time.Since(start).Round(time.Millisecond))
	e.Bus.Emit(EventHistoryRefresh, nil)
}

func (e *Engine) record(f *store.Flow) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.Store.Insert(ctx, f); err != nil {
		e.log.Error("recording flow", "err", err)
		return
	}
	e.Bus.Emit(EventFlow, summary(f))
}

// ---- history ----

// History returns flow summaries matching the filter, plus the number of
// matching flows (ignoring paging).
func (e *Engine) History(ctx context.Context, fl store.Filter) ([]FlowSummary, int, error) {
	flows, total, err := e.Store.ListWithCount(ctx, fl)
	if err != nil {
		return nil, 0, err
	}
	out := make([]FlowSummary, len(flows))
	for i := range flows {
		out[i] = summary(&flows[i])
	}
	return out, total, nil
}

// CountAll returns the number of flows in history, regardless of filters.
func (e *Engine) CountAll(ctx context.Context) (int, error) {
	return e.Store.Count(ctx, store.Filter{})
}

// Flow returns a single flow with parsed messages.
func (e *Engine) Flow(ctx context.Context, id int64) (FlowDetail, error) {
	f, err := e.Store.Get(ctx, id)
	if err != nil {
		return FlowDetail{}, err
	}
	return detailOf(f), nil
}

// RawFlow returns the stored flow including raw bytes.
func (e *Engine) RawFlow(ctx context.Context, id int64) (*store.Flow, error) {
	return e.Store.Get(ctx, id)
}

// Analyze runs passive checks on a stored flow.
func (e *Engine) Analyze(ctx context.Context, id int64) (analyze.Report, error) {
	f, err := e.Store.Get(ctx, id)
	if err != nil {
		return analyze.Report{}, err
	}
	req, _ := httpmsg.ParseStoredRequest(f.Request)
	var resp *httpmsg.Response
	var body []byte
	if len(f.Response) > 0 {
		if resp, err = httpmsg.ParseStoredResponse(f.Response); err == nil {
			body = resp.Body
			if enc := resp.Headers.Get("Content-Encoding"); enc != "" {
				if d, err := httpmsg.DecodeBody(body, enc, 16<<20); err == nil {
					body = d
				}
			}
		} else {
			resp = nil
		}
	}
	return analyze.Analyze(f.Scheme, req, resp, body), nil
}

// Annotate sets highlight and notes on a flow.
func (e *Engine) Annotate(ctx context.Context, id int64, highlight, notes string) error {
	return e.Store.Annotate(ctx, id, highlight, notes)
}

// DeleteFlows removes flows.
func (e *Engine) DeleteFlows(ctx context.Context, ids []int64) error {
	return e.Store.Delete(ctx, ids)
}

// ClearHistory deletes all flows.
func (e *Engine) ClearHistory(ctx context.Context) error {
	if err := e.Store.Clear(ctx); err != nil {
		return err
	}
	e.Bus.Emit(EventHistoryClear, nil)
	return nil
}

// ---- intercept ----

// ForwardIntercepted forwards a pending item, optionally with edited raw text.
func (e *Engine) ForwardIntercepted(id int64, raw string, interceptResponse bool) error {
	d := intercept.Decision{Action: intercept.Forward, InterceptResponse: interceptResponse}
	if raw != "" {
		d.Raw = []byte(raw)
	}
	return e.Queue.Resolve(id, d)
}

// DropIntercepted drops a pending item.
func (e *Engine) DropIntercepted(id int64) error {
	return e.Queue.Resolve(id, intercept.Decision{Action: intercept.Drop})
}

// ---- repeater ----

// SendRequest describes a raw request to send.
type SendRequest struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	TLS       bool   `json:"tls"`
	Raw       string `json:"raw"`
	FixLength bool   `json:"fixLength"`
	Source    string `json:"source"` // repeater | mcp
}

// SendResult is the outcome of sending a request.
type SendResult struct {
	FlowID     int64 `json:"flowId"`
	Status     int   `json:"status"`
	DurationMs int64 `json:"durationMs"`
	TTFBMs     int64 `json:"ttfbMs"`
	// Sent is the request exactly as transmitted. It differs from the
	// request as written when an HTTP/2 request was translated for the
	// HTTP/1.1 connection to the server.
	Sent     string       `json:"sent"`
	Response *MessageView `json:"response"`
	Error    string       `json:"error"`
	// RequestProto is the version the request was written in; SentProto
	// the version it was sent upstream with; ResponseProto the version
	// in the server's status line.
	RequestProto  string `json:"requestProto"`
	SentProto     string `json:"sentProto"`
	ResponseProto string `json:"responseProto"`
}

// Send transmits a raw request and records it.
func (e *Engine) Send(ctx context.Context, sr SendRequest) (SendResult, error) {
	if sr.Host == "" {
		return SendResult{}, errors.New("target host is required")
	}
	if sr.Port <= 0 {
		sr.Port = 80
		if sr.TLS {
			sr.Port = 443
		}
	}
	if sr.Source == "" {
		sr.Source = "repeater"
	}
	req, err := httpmsg.ParseEditedRequest([]byte(sr.Raw), sr.FixLength)
	if err != nil {
		return SendResult{}, err
	}
	return e.sendParsed(ctx, sender.Target{Host: sr.Host, Port: sr.Port, TLS: sr.TLS}, req, sr.Source), nil
}

func (e *Engine) sendParsed(ctx context.Context, t sender.Target, req *httpmsg.Request, source string) SendResult {
	s := e.Settings()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.TimeoutSec)*time.Second)
	defer cancel()
	start := time.Now()
	// LightProxy's upstream connections are HTTP/1.1: an HTTP/2 request is
	// translated for sending, and both versions are reported and recorded.
	up := req.ToHTTP1()
	res, err := e.Sender.Do(ctx, t, up, int64(s.MaxBodyMB)<<20)
	out := SendResult{
		Sent:         string(up.Bytes()),
		RequestProto: httpmsg.NormalizeProto(req.Proto),
		SentProto:    httpmsg.NormalizeProto(up.Proto),
	}
	f := &store.Flow{
		Time: start, Source: source, Scheme: t.Scheme(), Host: t.Host, Port: t.Port,
		Method: req.Method, Path: req.Path(), Request: req.Bytes(), ReqLen: len(req.Body),
		ClientProto: out.RequestProto, UpstreamProto: out.SentProto,
	}
	if err != nil {
		out.Error = err.Error()
		out.DurationMs = time.Since(start).Milliseconds()
		f.Error = err.Error()
	} else {
		out.Status = res.Response.StatusCode
		out.ResponseProto = httpmsg.NormalizeProto(res.Response.Proto)
		out.DurationMs = res.Duration.Milliseconds()
		out.TTFBMs = res.TTFB.Milliseconds()
		head := res.Response.Head()
		v := viewOf(head, res.Response.Headers, res.Response.Body)
		out.Response = &v
		f.IP = res.RemoteIP
		fillResponse(f, res.Response)
	}
	f.DurationMs = out.DurationMs
	if s.RecordRepeater {
		e.record(f)
		out.FlowID = f.ID
	}
	return out
}

// Modification describes structured edits to a stored request (used by MCP).
type Modification struct {
	Method        string            `json:"method,omitempty"`
	Path          string            `json:"path,omitempty"`
	SetHeaders    map[string]string `json:"setHeaders,omitempty"`
	RemoveHeaders []string          `json:"removeHeaders,omitempty"`
	Body          *string           `json:"body,omitempty"`
	Host          string            `json:"host,omitempty"`
	Port          int               `json:"port,omitempty"`
	TLS           *bool             `json:"tls,omitempty"`
}

// Apply returns a modified copy of req and the (possibly changed) target.
func (m Modification) Apply(req *httpmsg.Request, t sender.Target) (*httpmsg.Request, sender.Target) {
	r := *req
	r.Headers = append(httpmsg.Headers(nil), req.Headers...)
	r.Body = append([]byte(nil), req.Body...)
	if m.Method != "" {
		r.Method = strings.ToUpper(m.Method)
	}
	if m.Path != "" {
		r.Target = m.Path
	}
	for _, h := range m.RemoveHeaders {
		r.Headers = r.Headers.Del(h)
	}
	for k, v := range m.SetHeaders {
		r.Headers = r.Headers.Set(k, v)
	}
	if m.Body != nil {
		r.Body = []byte(*m.Body)
		if !r.Headers.HasToken("Transfer-Encoding", "chunked") {
			r.Headers = r.Headers.Set("Content-Length", strconv.Itoa(len(r.Body)))
		}
	}
	if m.Host != "" {
		t.Host = m.Host
		if httpmsg.IsHTTP2(r.Proto) && r.Headers.Has(":authority") {
			r.Headers = r.Headers.Set(":authority", m.Host)
		} else {
			r.Headers = r.Headers.Set("Host", m.Host)
		}
	}
	if m.TLS != nil {
		t.TLS = *m.TLS
	}
	if m.Port > 0 {
		t.Port = m.Port
	}
	return &r, t
}

// Replay resends a stored flow with optional modifications.
func (e *Engine) Replay(ctx context.Context, id int64, m Modification, source string) (SendResult, error) {
	f, err := e.Store.Get(ctx, id)
	if err != nil {
		return SendResult{}, err
	}
	req, err := httpmsg.ParseStoredRequest(f.Request)
	if err != nil {
		return SendResult{}, fmt.Errorf("stored request is unparsable: %w", err)
	}
	r, t := m.Apply(req, sender.Target{Host: f.Host, Port: f.Port, TLS: f.Scheme == "https"})
	if source == "" {
		source = "repeater"
	}
	return e.sendParsed(ctx, t, r, source), nil
}

// RepeaterTab is a request to open in the UI's Repeater.
type RepeaterTab struct {
	Name string `json:"name"`
	Host string `json:"host"`
	Port int    `json:"port"`
	TLS  bool   `json:"tls"`
	Raw  string `json:"raw"`
}

// OpenInRepeater asks UIs to open a Repeater tab.
func (e *Engine) OpenInRepeater(tab RepeaterTab) { e.Bus.Emit(EventRepeaterOpen, tab) }

// TabFromFlow builds a RepeaterTab from a stored flow.
func (e *Engine) TabFromFlow(ctx context.Context, id int64) (RepeaterTab, error) {
	f, err := e.Store.Get(ctx, id)
	if err != nil {
		return RepeaterTab{}, err
	}
	return RepeaterTab{
		Name: fmt.Sprintf("#%d %s", f.ID, f.Host),
		Host: f.Host, Port: f.Port, TLS: f.Scheme == "https", Raw: string(f.Request),
	}, nil
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"lightproxy/internal/analyze"
	"lightproxy/internal/core"
	"lightproxy/internal/intercept"
	"lightproxy/internal/mcpserver"
	"lightproxy/internal/scope"
	"lightproxy/internal/store"
	"lightproxy/internal/uiprefs"
)

// App is the Wails-bound adapter between the React UI and core.Engine.
// Every exported method is callable from the frontend.
type App struct {
	ctx     context.Context
	log     *slog.Logger
	engine  *core.Engine
	mcp     *mcpserver.Manager
	prefs   *uiprefs.Store
	initErr string

	flowMu      sync.Mutex
	pendingFlow []core.FlowSummary
	unsub       func()
	stop        chan struct{}
}

// NewApp creates the application.
func NewApp(log *slog.Logger, prefs *uiprefs.Store) *App {
	return &App{log: log, prefs: prefs, stop: make(chan struct{})}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	e, err := core.New(core.Options{Logger: a.log})
	if err != nil {
		a.initErr = err.Error()
		a.log.Error("engine init", "err", err)
		return
	}
	a.engine = e
	// Never come up with interception on: it would stall the browser before
	// the user has looked at the UI.
	if s := e.Settings(); s.InterceptRequests || s.InterceptResponses {
		s.InterceptRequests, s.InterceptResponses = false, false
		_ = e.UpdateSettings(s)
	}
	a.unsub = e.Bus.Subscribe(a.onEvent)
	go a.flushLoop()
	if err := e.StartProxy(); err != nil {
		a.log.Error("proxy start", "err", err)
	}
	a.mcp = mcpserver.NewManager(e, a.log)
	a.mcp.Start()
}

func (a *App) shutdown(ctx context.Context) {
	close(a.stop)
	if a.unsub != nil {
		a.unsub()
	}
	if a.mcp != nil {
		a.mcp.Stop()
	}
	if a.engine != nil {
		a.engine.Close()
	}
}

// onEvent forwards engine events to the UI. Flow events are batched because
// a busy browser can produce hundreds per second.
func (a *App) onEvent(ev core.Event) {
	if ev.Type == core.EventFlow {
		if f, ok := ev.Data.(core.FlowSummary); ok {
			a.flowMu.Lock()
			a.pendingFlow = append(a.pendingFlow, f)
			a.flowMu.Unlock()
		}
		return
	}
	runtime.EventsEmit(a.ctx, "lp:"+ev.Type, ev.Data)
}

func (a *App) flushLoop() {
	t := time.NewTicker(150 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-a.stop:
			return
		case <-t.C:
			a.flowMu.Lock()
			batch := a.pendingFlow
			a.pendingFlow = nil
			a.flowMu.Unlock()
			if len(batch) > 0 {
				runtime.EventsEmit(a.ctx, "lp:flows", batch)
			}
		}
	}
}

func (a *App) eng() (*core.Engine, error) {
	if a.engine == nil {
		return nil, fmt.Errorf("LightProxy failed to start: %s", a.initErr)
	}
	return a.engine, nil
}

// InitError returns a startup error message, if any.
func (a *App) InitError() string { return a.initErr }

// GetStatus returns the engine status.
func (a *App) GetStatus() (core.Status, error) {
	e, err := a.eng()
	if err != nil {
		return core.Status{}, err
	}
	return e.Status(), nil
}

// GetSettings returns current settings.
func (a *App) GetSettings() (core.Settings, error) {
	e, err := a.eng()
	if err != nil {
		return core.Settings{}, err
	}
	return e.Settings(), nil
}

// SaveSettings validates and applies settings.
func (a *App) SaveSettings(s core.Settings) error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.UpdateSettings(s)
}

// GenerateToken returns a fresh random token for MCP auth.
func (a *App) GenerateToken() string { return core.NewToken() }

// StartProxy starts the proxy listener.
func (a *App) StartProxy() error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	if e.Status().ProxyRunning {
		return nil
	}
	return e.StartProxy()
}

// StopProxy stops the proxy listener.
func (a *App) StopProxy() error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.StopProxy()
}

// SetIntercept toggles interception.
func (a *App) SetIntercept(requests, responses bool) error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.SetIntercept(requests, responses)
}

// GetQueue returns paused messages.
func (a *App) GetQueue() []intercept.Item {
	if a.engine == nil {
		return []intercept.Item{}
	}
	return a.engine.Queue.List()
}

// ForwardIntercepted forwards a paused message (raw may be edited, "" = unchanged).
func (a *App) ForwardIntercepted(id int64, raw string, interceptResponse bool) error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.ForwardIntercepted(id, raw, interceptResponse)
}

// DropIntercepted drops a paused message.
func (a *App) DropIntercepted(id int64) error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.DropIntercepted(id)
}

// ForwardAll releases every paused message unchanged.
func (a *App) ForwardAll() int {
	if a.engine == nil {
		return 0
	}
	return a.engine.Queue.ForwardAll()
}

// HistoryPage is a page of history rows.
type HistoryPage struct {
	Flows []core.FlowSummary `json:"flows"`
	Total int                `json:"total"` // flows matching the filter
	All   int                `json:"all"`   // flows in history
}

// GetHistory returns history rows matching the filter.
func (a *App) GetHistory(f store.Filter) (HistoryPage, error) {
	e, err := a.eng()
	if err != nil {
		return HistoryPage{}, err
	}
	flows, total, err := e.History(a.ctx, f)
	if err != nil {
		return HistoryPage{}, err
	}
	all := total
	if !reflect.DeepEqual(countOnly(f), store.Filter{}) {
		if all, err = e.CountAll(a.ctx); err != nil {
			return HistoryPage{}, err
		}
	}
	return HistoryPage{Flows: flows, Total: total, All: all}, nil
}

// countOnly strips the fields of f that do not restrict which flows match.
func countOnly(f store.Filter) store.Filter {
	f.AfterID, f.BeforeID, f.Limit, f.Offset = 0, 0, 0, 0
	f.Ascending, f.SortBy, f.SortDesc = false, "", false
	return f
}

// GetUIState returns all saved UI preferences (key -> JSON text).
func (a *App) GetUIState() map[string]string { return a.prefs.All() }

// SetUIState saves one UI preference.
func (a *App) SetUIState(key, value string) error { return a.prefs.Set(key, value) }

// GetFlow returns a flow with parsed request/response.
func (a *App) GetFlow(id int64) (core.FlowDetail, error) {
	e, err := a.eng()
	if err != nil {
		return core.FlowDetail{}, err
	}
	return e.Flow(a.ctx, id)
}

// AnalyzeFlow runs passive checks on a flow.
func (a *App) AnalyzeFlow(id int64) (analyze.Report, error) {
	e, err := a.eng()
	if err != nil {
		return analyze.Report{}, err
	}
	return e.Analyze(a.ctx, id)
}

// AnnotateFlow sets highlight and notes.
func (a *App) AnnotateFlow(id int64, highlight, notes string) error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.Annotate(a.ctx, id, highlight, notes)
}

// DeleteFlows deletes flows.
func (a *App) DeleteFlows(ids []int64) error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.DeleteFlows(a.ctx, ids)
}

// ClearHistory deletes all flows after confirmation.
func (a *App) ClearHistory() (bool, error) {
	e, err := a.eng()
	if err != nil {
		return false, err
	}
	res, err := runtime.MessageDialog(a.ctx, runtime.MessageDialogOptions{
		Type: runtime.QuestionDialog, Title: "Clear history",
		Message: "Delete all captured traffic? This cannot be undone.",
		Buttons: []string{"Delete", "Cancel"}, DefaultButton: "Cancel", CancelButton: "Cancel",
	})
	if err != nil || (res != "Delete" && res != "Yes") {
		return false, nil
	}
	return true, e.ClearHistory(a.ctx)
}

// SendRequest sends a raw request from the Repeater.
func (a *App) SendRequest(r core.SendRequest) (core.SendResult, error) {
	e, err := a.eng()
	if err != nil {
		return core.SendResult{}, err
	}
	r.Source = "repeater"
	return e.Send(a.ctx, r)
}

// TabFromFlow converts a flow into a Repeater tab.
func (a *App) TabFromFlow(id int64) (core.RepeaterTab, error) {
	e, err := a.eng()
	if err != nil {
		return core.RepeaterTab{}, err
	}
	return e.TabFromFlow(a.ctx, id)
}

// ExportCA saves the CA certificate via a file dialog. Returns the path.
func (a *App) ExportCA() (string, error) {
	e, err := a.eng()
	if err != nil {
		return "", err
	}
	path, err := runtime.SaveFileDialog(a.ctx, runtime.SaveDialogOptions{
		Title: "Export LightProxy CA certificate", DefaultFilename: "lightproxy-ca.crt",
		Filters: []runtime.FileFilter{{DisplayName: "Certificate (*.crt, *.pem)", Pattern: "*.crt;*.pem"}},
	})
	if err != nil || path == "" {
		return "", err
	}
	return path, os.WriteFile(path, e.CA.CertPEM, 0o644)
}

// LaunchBrowser opens a pre-configured Chromium.
func (a *App) LaunchBrowser() error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.LaunchBrowser()
}

// MCPConfig returns ready-to-paste client configuration snippets.
func (a *App) MCPConfig() map[string]string {
	if a.engine == nil {
		return map[string]string{}
	}
	s := a.engine.Settings()
	url := "http://" + s.MCPAddr + "/mcp"
	exe, _ := os.Executable()
	if exe == "" {
		exe = "lightproxy"
	}
	header := ""
	authArgs := []string{}
	headers := map[string]string{}
	if s.MCPToken != "" {
		header = fmt.Sprintf(` --header "Authorization: Bearer %s"`, s.MCPToken)
		authArgs = []string{"--token", s.MCPToken}
		headers["Authorization"] = "Bearer " + s.MCPToken
	}
	cursor := map[string]any{"mcpServers": map[string]any{"lightproxy": map[string]any{"url": url}}}
	if len(headers) > 0 {
		cursor["mcpServers"].(map[string]any)["lightproxy"].(map[string]any)["headers"] = headers
	}
	desktop := map[string]any{"mcpServers": map[string]any{"lightproxy": map[string]any{
		"command": exe, "args": append([]string{"mcp-stdio", "--url", url}, authArgs...)}}}
	cj, _ := json.MarshalIndent(cursor, "", "  ")
	dj, _ := json.MarshalIndent(desktop, "", "  ")
	return map[string]string{
		"url":           url,
		"claudeCode":    "claude mcp add --transport http lightproxy " + url + header,
		"cursor":        string(cj),
		"claudeDesktop": string(dj),
		"stdio":         strings.TrimSpace(exe + " mcp-stdio --url " + url + " " + strings.Join(authArgs, " ")),
	}
}

// ClipboardSet copies text to the system clipboard.
func (a *App) ClipboardSet(text string) error {
	return runtime.ClipboardSetText(a.ctx, text)
}

func (a *App) focus() {
	if a.ctx == nil {
		return
	}
	runtime.WindowUnminimise(a.ctx)
	runtime.WindowShow(a.ctx)
}

// ---- Target: scope ----

// GetScopeRules returns the scope rules.
func (a *App) GetScopeRules() ([]scope.Rule, error) {
	e, err := a.eng()
	if err != nil {
		return nil, err
	}
	return e.ScopeRules(), nil
}

// SaveScopeRules replaces the scope rules; they apply immediately.
func (a *App) SaveScopeRules(rules []scope.Rule) ([]scope.Rule, error) {
	e, err := a.eng()
	if err != nil {
		return nil, err
	}
	return e.SetScopeRules(a.ctx, rules)
}

// CheckScopeURL explains whether a URL is in scope.
func (a *App) CheckScopeURL(url string) (core.ScopeCheck, error) {
	e, err := a.eng()
	if err != nil {
		return core.ScopeCheck{}, err
	}
	return e.CheckURL(url), nil
}

// PreviewScopeRule shows what a rule would match in the Site Map.
func (a *App) PreviewScopeRule(r scope.Rule) (core.RulePreview, error) {
	e, err := a.eng()
	if err != nil {
		return core.RulePreview{}, err
	}
	return e.PreviewRule(a.ctx, r)
}

// IncludeInScope adds a rule to scope (Site Map / History "Add to scope").
func (a *App) IncludeInScope(r scope.Rule) (core.ScopeChange, error) {
	e, err := a.eng()
	if err != nil {
		return core.ScopeChange{}, err
	}
	return e.IncludeInScope(a.ctx, r)
}

// ExcludeFromScope takes a host, folder or URL out of scope.
func (a *App) ExcludeFromScope(r scope.Rule, url string) (core.ScopeChange, error) {
	e, err := a.eng()
	if err != nil {
		return core.ScopeChange{}, err
	}
	return e.ExcludeFromScope(a.ctx, r, url)
}

// ---- Target: site map ----

// GetSiteMap returns one compact page of Site Map entries changed after the
// cursor (0: from the start). Call again with the returned cursor while More.
func (a *App) GetSiteMap(after int64) (core.SiteMapWire, error) {
	e, err := a.eng()
	if err != nil {
		return core.SiteMapWire{}, err
	}
	return e.SiteMapWirePage(a.ctx, after)
}

// GetEndpointFlows returns the captured requests of a Site Map entry.
func (a *App) GetEndpointFlows(id int64) ([]core.FlowSummary, error) {
	e, err := a.eng()
	if err != nil {
		return nil, err
	}
	return e.EndpointFlows(a.ctx, id, 500)
}

// DeleteEndpoints removes entries from the Site Map (HTTP History is kept).
func (a *App) DeleteEndpoints(ids []int64) error {
	e, err := a.eng()
	if err != nil {
		return err
	}
	return e.DeleteEndpoints(a.ctx, ids)
}

// ClearSiteMap removes every Site Map entry after confirmation.
func (a *App) ClearSiteMap() (bool, error) {
	e, err := a.eng()
	if err != nil {
		return false, err
	}
	res, err := runtime.MessageDialog(a.ctx, runtime.MessageDialogOptions{
		Type: runtime.QuestionDialog, Title: "Clear site map",
		Message: "Remove every entry from the Site Map? HTTP History is kept, and entries come back when their URLs are visited again.",
		Buttons: []string{"Clear", "Cancel"}, DefaultButton: "Cancel", CancelButton: "Cancel",
	})
	if err != nil || (res != "Clear" && res != "Yes") {
		return false, nil
	}
	return true, e.ClearSiteMap(a.ctx)
}

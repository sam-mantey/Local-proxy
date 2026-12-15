package core

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"lightproxy/internal/scope"
	"lightproxy/internal/store"
)

func TestScopeImportedFromSettings(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "cfg")
	os.MkdirAll(cfg, 0o700)
	os.WriteFile(filepath.Join(cfg, "settings.json"), []byte(`{"proxyAddr":"127.0.0.1:0","mcpAddr":"127.0.0.1:0","scope":["Example.com","*.api.test","bad host!"]}`), 0o600)
	open := func() *Engine {
		e, err := New(Options{ConfigDir: cfg, DataDir: filepath.Join(dir, "data"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	e := open()
	rules := e.ScopeRules()
	if len(rules) != 2 || rules[0].Pattern != "example.com" || rules[1].Pattern != "*.api.test" || rules[0].Mode != scope.Include {
		t.Fatalf("imported rules: %+v", rules)
	}
	if len(e.Settings().Scope) != 0 {
		t.Fatal("old scope list left in settings")
	}
	b, _ := os.ReadFile(filepath.Join(cfg, "settings.json"))
	if strings.Contains(string(b), `"scope"`) {
		t.Fatalf("settings.json still has scope: %s", b)
	}
	// Removing every rule must not bring the old list back on restart.
	if _, err := e.SetScopeRules(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	e.Close()
	e = open()
	defer e.Close()
	if n := len(e.ScopeRules()); n != 0 {
		t.Fatalf("scope re-imported: %d rules", n)
	}
}

func originTarget(t *testing.T, raw string) (host string, port int) {
	u, _ := url.Parse(raw)
	h, p, _ := net.SplitHostPort(u.Host)
	port, _ = strconv.Atoi(p)
	return h, port
}

func TestSiteMapFromProxyTraffic(t *testing.T) {
	e := newTestEngine(t)
	c := clientFor(t, e)
	srv := origin(t, true)
	for _, p := range []string{"/echo?a=1", "/echo?a=2", "/chunked", "/missing"} {
		resp, err := c.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	resp, _ := c.Post(srv.URL+"/echo", "text/plain", strings.NewReader("x"))
	resp.Body.Close()
	waitFlows(t, e, 5)
	// Repeater traffic does not go into the Site Map.
	host, port := originTarget(t, srv.URL)
	if _, err := e.Send(context.Background(), SendRequest{Host: host, Port: port, TLS: true, Raw: "GET /repeater HTTP/1.1\nHost: x\n\n"}); err != nil {
		t.Fatal(err)
	}
	sm, err := e.SiteMap(context.Background(), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]store.Endpoint{}
	for _, ep := range sm.Endpoints {
		got[ep.Method+" "+ep.Path] = ep
	}
	if len(got) != 4 || got["GET /echo"].Hits != 2 || got["GET /missing"].Status != 404 || got["POST /echo"].Hits != 1 {
		t.Fatalf("site map: %+v", got)
	}
	if got["GET /echo"].Scheme != "https" || got["GET /echo"].Port != port || !got["GET /echo"].Params {
		t.Fatalf("endpoint fields: %+v", got["GET /echo"])
	}
	flows, err := e.EndpointFlows(context.Background(), got["GET /echo"].ID, 0)
	if err != nil || len(flows) != 2 || !strings.HasPrefix(flows[0].Path, "/echo?a=") {
		t.Fatalf("endpoint flows: %v %+v", err, flows)
	}
	// Incremental fetch from the cursor sees only new traffic.
	resp, _ = c.Get(srv.URL + "/echo?a=3")
	resp.Body.Close()
	waitFlows(t, e, 7)
	inc, _ := e.SiteMap(context.Background(), sm.Cursor, 0)
	if len(inc.Endpoints) != 1 || inc.Endpoints[0].Hits != 3 || inc.More {
		t.Fatalf("incremental: %+v", inc)
	}
}

func TestScopeIntegration(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	c := clientFor(t, e)
	srv := origin(t, false)
	host, port := originTarget(t, srv.URL)
	base := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	for _, p := range []string{"/echo?x=1", "/chunked", "/missing"} {
		resp, err := c.Get(srv.URL + p)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	waitFlows(t, e, 3)

	// Include the host, exclude one URL below it.
	if _, err := e.IncludeInScope(ctx, scope.Rule{Type: scope.TypeHost, Pattern: host}); err != nil {
		t.Fatal(err)
	}
	ch, err := e.ExcludeFromScope(ctx, scope.Rule{Type: scope.TypeExact, Pattern: base + "/missing"}, base+"/missing")
	if err != nil || !strings.Contains(ch.Message, "Excluded") || len(ch.Rules) != 2 || ch.Rules[1].Mode != scope.Exclude {
		t.Fatalf("exclude: %v %+v", err, ch)
	}
	flows, total, err := e.History(ctx, store.Filter{ScopeOnly: true, Ascending: true})
	if err != nil || total != 2 || flows[0].Path != "/echo?x=1" || flows[1].Path != "/chunked" {
		t.Fatalf("in-scope history: %v %d %+v", err, total, flows)
	}
	sm, _ := e.SiteMap(ctx, 0, 0)
	for _, ep := range sm.Endpoints {
		wantIn := ep.Path != "/missing"
		if ep.InScope != wantIn || ep.Excluded == wantIn {
			t.Fatalf("site map scope for %s: in=%v excluded=%v", ep.Path, ep.InScope, ep.Excluded)
		}
	}
	chk := e.CheckURL(base + "/missing?q=1")
	if chk.InScope || chk.Exclude == nil || !strings.Contains(chk.Explains, "Excluded") {
		t.Fatalf("check: %+v", chk)
	}
	// Adding the exact URL back removes the exclude rule.
	if ch, err = e.IncludeInScope(ctx, scope.Rule{Type: scope.TypeExact, Pattern: base + "/missing"}); err != nil || len(ch.Rules) != 2 {
		t.Fatalf("re-include: %v %+v", err, ch.Rules)
	}
	if !e.CheckURL(base + "/missing").InScope {
		t.Fatal("re-included URL not in scope")
	}
	// Removing a host that is only included by its own rule just drops the rule.
	if ch, err = e.ExcludeFromScope(ctx, scope.Rule{Type: scope.TypeHost, Pattern: host}, base+"/"); err != nil || len(ch.Rules) != 1 || ch.Rules[0].Type != scope.TypeExact {
		t.Fatalf("remove host: %v %+v", err, ch.Rules)
	}
	// Invalid rules are rejected with their position.
	if _, err := e.SetScopeRules(ctx, []scope.Rule{{Mode: scope.Include, Type: scope.TypeHost, Pattern: "ok.test", Enabled: true}, {Mode: scope.Include, Type: scope.TypeRegex, Pattern: "(", Enabled: true}}); err == nil || !strings.Contains(err.Error(), "rule 2") {
		t.Fatalf("invalid rule accepted: %v", err)
	}
	if p, _ := e.PreviewRule(ctx, scope.Rule{Mode: scope.Include, Type: scope.TypePrefix, Pattern: base + "/echo"}); p.Endpoints != 1 || p.Total != 3 || p.Hosts != 1 {
		t.Fatalf("preview: %+v", p)
	}
}

// Scope changes the in-scope-only interception option immediately, and
// interception still works when scope says nothing.
func TestInterceptScopeOnly(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	srv := origin(t, false)
	host, port := originTarget(t, srv.URL)
	s := e.Settings()
	s.InterceptRequests, s.InterceptScopeOnly = true, true
	if err := e.UpdateSettings(s); err != nil {
		t.Fatal(err)
	}
	c := clientFor(t, e)
	get := func(p string) chan error {
		done := make(chan error, 1)
		go func() {
			resp, err := c.Get(srv.URL + p)
			if err == nil {
				resp.Body.Close()
			}
			done <- err
		}()
		return done
	}
	// No scope: nothing is in scope, so nothing is paused.
	if err := <-get("/echo"); err != nil {
		t.Fatal(err)
	}
	base := "http://" + net.JoinHostPort(host, strconv.Itoa(port))
	if _, err := e.IncludeInScope(ctx, scope.Rule{Type: scope.TypePrefix, Pattern: base + "/echo"}); err != nil {
		t.Fatal(err)
	}
	if err := <-get("/chunked"); err != nil { // out of scope: passes straight through
		t.Fatal(err)
	}
	done := get("/echo?in=1")
	it := waitQueue(t, e)
	if !strings.Contains(it.Raw, "/echo?in=1") {
		t.Fatalf("paused %q", it.Raw)
	}
	e.ForwardIntercepted(it.ID, "", false)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("request not released")
	}
}

func TestSiteMapPaging(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		f := &store.Flow{Time: time.Now(), Source: "proxy", Scheme: "https", Host: "page.test", Port: 443, Method: "GET", Path: "/p" + strconv.Itoa(i), Status: 200}
		if err := e.Store.Insert(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	var got []store.Endpoint
	var cursor int64
	pages := 0
	for {
		sm, err := e.SiteMap(ctx, cursor, 2)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		got = append(got, sm.Endpoints...)
		cursor = sm.Cursor
		if !sm.More {
			break
		}
	}
	if pages != 3 || len(got) != 5 || got[4].Path != "/p4" {
		t.Fatalf("paging: %d pages, %d endpoints", pages, len(got))
	}
	w, err := e.SiteMapWirePage(ctx, 0)
	if err != nil || len(w.Rows) != 5 || len(w.Origins) != 1 || w.Rows[0][3] != "/p0" || w.More {
		t.Fatalf("wire page: %v %+v", err, w)
	}
}

package core

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"lightproxy/internal/scope"
)

func writeConfig(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func patterns(rules []scope.Rule) []string {
	out := []string{}
	for _, r := range rules {
		out = append(out, r.Mode+" "+r.Type+" "+r.Pattern)
	}
	return out
}

func inScope(e *Engine, u string) bool { return e.CheckURL(u).InScope }

func TestNativeConfigIsPartialAndApplied(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	before := e.Settings()
	f := writeConfig(t, "c.json", "\xef\xbb\xbf"+`{
	  "lightproxy_config": 1,
	  "settings": {"timeoutSec": 7, "http2": false, "passthrough": ["*.Mozilla.org"], "interceptRequests": true, "nonsense": 1, "mcpToken": "secret-token"},
	  "scope": {"rules": [{"mode": "include", "type": "host", "pattern": "*.example.com"}, {"mode": "exclude", "type": "prefix", "pattern": "https://example.com/logout", "enabled": false}]},
	  "extra": {}
	}`)

	prev, err := e.PreviewConfigFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if e.Settings().TimeoutSec != before.TimeoutSec || len(e.ScopeRules()) != 0 {
		t.Fatal("preview must not change anything")
	}
	rep, err := e.LoadConfigFile(ctx, f, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(prev.Changes, rep.Changes) {
		t.Fatalf("preview and result differ:\n%v\n%v", prev.Changes, rep.Changes)
	}
	s := e.Settings()
	if s.TimeoutSec != 7 || s.HTTP2 || !reflect.DeepEqual(s.Passthrough, []string{"*.mozilla.org"}) || s.MCPToken != "secret-token" {
		t.Fatalf("settings: %+v", s)
	}
	if s.InterceptRequests || s.ProxyAddr != before.ProxyAddr || s.MaxBodyMB != before.MaxBodyMB {
		t.Fatalf("settings not named in the file must be untouched: %+v", s)
	}
	if got := patterns(e.ScopeRules()); !reflect.DeepEqual(got, []string{"include host *.example.com", "exclude prefix https://example.com/logout"}) {
		t.Fatalf("scope: %v", got)
	}
	if e.ScopeRules()[1].Enabled || !inScope(e, "https://a.example.com/x") {
		t.Fatal("scope not applied as written")
	}
	all := strings.Join(rep.Changes, "\n")
	for _, want := range []string{"timeoutSec: 60 → 7", "http2: true → false", "scope: add include host *.example.com", "mcpToken: changed (value not shown)"} {
		if !strings.Contains(all, want) {
			t.Errorf("changes lack %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "secret-token") {
		t.Error("the token must not appear in the report")
	}
	warn := strings.Join(rep.Warnings, "\n")
	for _, want := range []string{`"interceptRequests" ignored`, `unknown setting "nonsense"`, `unknown section "extra"`} {
		if !strings.Contains(warn, want) {
			t.Errorf("warnings lack %q:\n%s", want, warn)
		}
	}
	// It survives a restart (settings.json), and the report is kept.
	if got, _ := loadSettings(e.settingsPath()); got.TimeoutSec != 7 {
		t.Fatal("not persisted")
	}
	if r := e.ConfigReports(); len(r) != 1 || r[0].File != f {
		t.Fatalf("reports: %+v", r)
	}

	// merge adds only what is missing.
	m := writeConfig(t, "m.json", `{"lightproxy_config":1,"scope":{"mode":"merge","rules":[{"mode":"include","type":"host","pattern":"*.example.com"},{"mode":"include","type":"host","pattern":"other.test"}]}}`)
	if _, err := e.LoadConfigFile(ctx, m, false); err != nil {
		t.Fatal(err)
	}
	if got := patterns(e.ScopeRules()); len(got) != 3 || got[2] != "include host other.test" {
		t.Fatalf("merged scope: %v", got)
	}
}

func TestInvalidConfigChangesNothing(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	before := e.Settings()
	for name, c := range map[string]string{
		"not json":      `{"lightproxy_config": 1,`,
		"unknown file":  `{"hello": 1}`,
		"newer format":  `{"lightproxy_config": 99}`,
		"wrong type":    `{"lightproxy_config": 1, "settings": {"timeoutSec": 9, "http2": "yes"}}`,
		"bad value":     `{"lightproxy_config": 1, "settings": {"timeoutSec": 9, "upstreamProxy": "ftp://x"}}`,
		"bad rule":      `{"lightproxy_config": 1, "settings": {"timeoutSec": 9}, "scope": {"rules": [{"mode": "include", "type": "regex", "pattern": "("}]}}`,
		"bad scope mod": `{"lightproxy_config": 1, "settings": {"timeoutSec": 9}, "scope": {"mode": "x", "rules": []}}`,
	} {
		rep, err := e.LoadConfigFile(ctx, writeConfig(t, "bad.json", c), false)
		if err == nil || rep.Error == "" {
			t.Errorf("%s: expected an error", name)
		}
		if !reflect.DeepEqual(e.Settings(), before) || len(e.ScopeRules()) != 0 {
			t.Fatalf("%s: a rejected file changed something", name)
		}
	}
	if _, err := e.LoadConfigFile(ctx, filepath.Join(t.TempDir(), "missing.json"), false); err == nil {
		t.Error("missing file must fail")
	}
}

func TestExportRoundTrip(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	s := e.Settings()
	s.MCPToken, s.TimeoutSec, s.StartupConfigFiles = "tok", 12, []string{"/x/y.json"}
	if err := e.UpdateSettings(s); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SetScopeRules(ctx, []scope.Rule{{Mode: scope.Include, Type: scope.TypeHost, Pattern: "a.test", Enabled: true}, {Mode: scope.Exclude, Type: scope.TypeRegex, Pattern: `^https://a\.test/x`, Enabled: false}}); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "out.json")
	if err := e.SaveConfigFile(f); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f)
	for _, no := range []string{"tok", "mcpToken", "interceptRequests", "startupConfigFiles", "/x/y.json"} {
		if strings.Contains(string(b), no) {
			t.Errorf("export must not contain %q:\n%s", no, b)
		}
	}
	// Loading it into a fresh engine reproduces settings and scope.
	e2 := newTestEngine(t)
	want := e.Settings()
	want.ProxyAddr = "127.0.0.1:0" // the test engines pick their own port
	rep, err := e2.LoadConfigFile(ctx, f, false)
	if err != nil || len(rep.Warnings) != 0 {
		t.Fatal(err, rep.Warnings)
	}
	got := e2.Settings()
	want.MCPToken, want.StartupConfigFiles = got.MCPToken, got.StartupConfigFiles
	want.ProxyAddr, got.ProxyAddr = "", ""
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("settings differ:\n%+v\n%+v", got, want)
	}
	r := e2.ScopeRules()
	if len(r) != 2 || r[0].Pattern != "a.test" || !r[0].Enabled || r[1].Enabled || r[1].Type != scope.TypeRegex {
		t.Fatalf("scope: %+v", r)
	}
	// Loading it again is a no-op.
	if rep, _ := e2.LoadConfigFile(ctx, f, false); len(rep.Changes) != 0 {
		t.Fatalf("second load should change nothing: %v", rep.Changes)
	}
}

func TestBurpSimpleScopeAndConnections(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	addr := e.Settings().ProxyAddr
	f := writeConfig(t, "burp.json", `{
	 "target": {"scope": {"advanced_mode": false,
	   "include": [
	     {"enabled": true, "prefix": "https://shop.test/"},
	     {"enabled": true, "include_subdomains": true, "prefix": "https://corp.test/app"},
	     {"enabled": true, "prefix": "plain.test"},
	     {"enabled": false, "prefix": "http://off.test:8080/"}],
	   "exclude": [{"enabled": true, "prefix": "https://shop.test/logout"}]}},
	 "proxy": {
	   "request_listeners": [{"certificate_mode": "per_host", "listen_mode": "all_interfaces", "listener_port": 9999, "running": true}],
	   "ssl_pass_through": {"automatically_add_entries_on_client_ssl_negotiation_failure": false,
	     "rules": [{"enabled": true, "host": "^pinned\\.test$", "port": "^443$", "protocol": "any"}, {"enabled": true, "host": ".*\\.cdn\\.test"}, {"enabled": true, "host": "(a|b)\\.test"}]},
	   "match_replace_rules": []},
	 "project_options": {"connections": {
	   "upstream_proxy": {"servers": [{"destination_host": "*", "enabled": true, "proxy_host": "10.0.0.5", "proxy_port": 3128, "authentication_type": "basic", "username": "u", "password": "p w"}], "use_user_options": false},
	   "socks_proxy": {"use_proxy": false, "host": "", "port": 1080}},
	  "http": {"redirections": {}}},
	 "user_options": {"connections": {"upstream_proxy": {"servers": []}}, "display": {}}
	}`)
	rep, err := e.LoadConfigFile(ctx, f, false)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Format != "burp" {
		t.Fatal(rep.Format)
	}
	s := e.Settings()
	if s.ProxyAddr != addr {
		t.Fatalf("Burp listeners must not move LightProxy's listener: %s", s.ProxyAddr)
	}
	if s.UpstreamProxy != "http://u:p%20w@10.0.0.5:3128" {
		t.Fatalf("upstream: %q", s.UpstreamProxy)
	}
	if !reflect.DeepEqual(s.Passthrough, []string{"pinned.test", "*.cdn.test"}) {
		t.Fatalf("passthrough: %v", s.Passthrough)
	}
	for u, want := range map[string]bool{
		"https://shop.test/cart":       true,
		"http://shop.test/cart":        false, // https only
		"https://shop.test/logout":     false, // excluded
		"https://shop.test/logout-all": false, // Burp prefixes are plain text: still excluded
		"https://shop.test/log":        true,
		"https://corp.test/app/x":      true,
		"https://vpn.corp.test/app":    true, // include_subdomains
		"https://vpn.corp.test/other":  false,
		"https://evilcorp.test/app":    false,
		"http://plain.test/a":          true, // no scheme in Burp: both
		"https://plain.test:8443/a":    true,
		"https://sub.plain.test/a":     false,
		"http://off.test:8080/":        false, // disabled rule
		"https://shop.test.evil.com/x": false,
	} {
		if got := inScope(e, u); got != want {
			t.Errorf("%s: in scope = %v, want %v", u, got, want)
		}
	}
	if len(e.ScopeRules()) != 5 || e.ScopeRules()[3].Enabled {
		t.Fatalf("rules: %+v", e.ScopeRules())
	}
	warn := strings.Join(rep.Warnings, "\n")
	for _, want := range []string{"listeners are not imported", `"(a|b)\\.test"`, "proxy.match_replace_rules", "project_options.http", "user_options.display"} {
		if !strings.Contains(warn, want) {
			t.Errorf("warnings lack %q:\n%s", want, warn)
		}
	}

	// A Burp file with empty sections leaves everything as it is.
	empty := writeConfig(t, "empty.json", `{"target":{"scope":{"advanced_mode":false,"exclude":[],"include":[]}},"proxy":{"ssl_pass_through":{"rules":[]}},"user_options":{"connections":{"upstream_proxy":{"servers":[]},"socks_proxy":{"use_proxy":false,"host":"","port":0}}}}`)
	rep, err = e.LoadConfigFile(ctx, empty, false)
	if err != nil || len(rep.Changes) != 0 || len(e.ScopeRules()) != 5 || e.Settings().UpstreamProxy == "" {
		t.Fatalf("empty Burp file changed something: %v %v", err, rep.Changes)
	}
	// SOCKS proxy from user options.
	socks := writeConfig(t, "socks.json", `{"user_options":{"connections":{"socks_proxy":{"dns_over_socks":true,"host":"127.0.0.1","port":9050,"use_proxy":true,"username":"","password":""}}}}`)
	if _, err = e.LoadConfigFile(ctx, socks, false); err != nil || e.Settings().UpstreamProxy != "socks5h://127.0.0.1:9050" {
		t.Fatalf("socks: %v %q", err, e.Settings().UpstreamProxy)
	}
}

func TestBurpAdvancedScope(t *testing.T) {
	e := newTestEngine(t)
	f := writeConfig(t, "adv.json", `{"target":{"scope":{"advanced_mode":true,
	  "include":[
	    {"enabled":true,"file":"^/api/.*","host":"^api\\.example\\.com$","port":"^443$","protocol":"https"},
	    {"enabled":true,"host":"internal","protocol":"any"},
	    {"enabled":true,"host":"^alt\\.test$","port":"^8443$","protocol":"https"},
	    {"enabled":true,"host":"^look(?=ahead)$","protocol":"any"}],
	  "exclude":[{"enabled":true,"file":"logout","host":"","protocol":"any"}]}}}`)
	rep, err := e.LoadConfigFile(context.Background(), f, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(e.ScopeRules()) != 4 || !strings.Contains(strings.Join(rep.Warnings, "\n"), "include rule 4 not imported") {
		t.Fatalf("rules %v\nwarnings %v", patterns(e.ScopeRules()), rep.Warnings)
	}
	for u, want := range map[string]bool{
		"https://api.example.com/api/users":     true,
		"https://api.example.com/other":         false,
		"http://api.example.com/api/users":      false,
		"https://api.example.com:444/api/users": false,
		"https://xapi.example.com/api/users":    false,
		"http://my-internal-host/":              true, // unanchored host: matches anywhere in the host
		"https://x.test/internal":               false,
		"https://alt.test:8443/x":               true,
		"https://alt.test/x":                    false, // 443 does not match ^8443$
		"http://my-internal-host/a/logout?x=1":  false, // excluded by file
		"http://my-internal-host/logout":        false,
	} {
		if got := inScope(e, u); got != want {
			t.Errorf("%s: in scope = %v, want %v (rules %v)", u, got, want, patterns(e.ScopeRules()))
		}
	}
}

func TestStartupConfigsAndArgs(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	a := writeConfig(t, "a.json", `{"lightproxy_config":1,"settings":{"timeoutSec":11,"maxBodyMB":5,"startupConfigFiles":["/evil.json"]}}`)
	b := writeConfig(t, "b.json", `{"lightproxy_config":1,"settings":{"timeoutSec":22}}`)
	if err := e.SetStartupConfigFiles([]string{a, " ", a}); err != nil {
		t.Fatal(err)
	}
	if got := e.Settings().StartupConfigFiles; !reflect.DeepEqual(got, []string{a}) {
		t.Fatalf("startup list: %v", got)
	}
	err := e.LoadStartupConfigs(ctx, []string{b, "/does/not/exist.json"})
	if err == nil || !strings.Contains(err.Error(), "exist.json") {
		t.Fatalf("want the missing file reported, got %v", err)
	}
	s := e.Settings()
	if s.TimeoutSec != 22 || s.MaxBodyMB != 5 || !reflect.DeepEqual(s.StartupConfigFiles, []string{a}) {
		t.Fatalf("later files win, list not settable from a file: %+v", s)
	}
	reps := e.ConfigReports()
	if len(reps) != 3 || !reps[0].Startup || reps[2].Error == "" {
		t.Fatalf("reports: %+v", reps)
	}

	files, rest, err := ConfigFileArgs([]string{"--config-file=a.json", "-v", "-config-file", "/abs/b.json", "x"}, "/work")
	if err != nil || !reflect.DeepEqual(files, []string{"/work/a.json", "/abs/b.json"}) || !reflect.DeepEqual(rest, []string{"-v", "x"}) {
		t.Fatalf("%v %v %v", files, rest, err)
	}
	if _, _, err := ConfigFileArgs([]string{"--config-file"}, ""); err == nil {
		t.Fatal("missing value must fail")
	}
}

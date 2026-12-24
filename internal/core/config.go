package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"lightproxy/internal/scope"
)

// Configuration files.
//
// A configuration file changes settings and/or the scope. It can be loaded
// at startup (--config-file, or the "load at startup" list in Settings) and
// at any time while LightProxy runs. Two formats are understood:
//
// LightProxy's own (what "Save configuration" writes):
//
//	{
//	  "lightproxy_config": 1,
//	  "settings": { "proxyAddr": "127.0.0.1:8081", "http2": false },
//	  "scope":    { "mode": "replace", "rules": [
//	      { "mode": "include", "type": "host", "pattern": "*.example.com" } ] }
//	}
//
// Files may be partial: only the settings named in the file change, and the
// scope is only touched when the file has a "scope" section. Scope "mode" is
// "replace" (default) or "merge" (add the rules that are not there yet).
//
// Burp Suite project/user options (JSON saved from Burp). The parts that
// have an equivalent are imported: target scope, TLS pass-through hosts and
// the upstream (HTTP or SOCKS) proxy. See planBurp for the details; anything
// else is reported as not imported.
//
// A file is applied as a whole or not at all: it is fully validated first.

// ConfigVersion is the current "lightproxy_config" format version.
const ConfigVersion = 1

// MaxConfigFileBytes bounds the size of a configuration file.
const MaxConfigFileBytes = 8 << 20

// ConfigReport describes what a configuration file changes (preview) or
// changed (after applying).
type ConfigReport struct {
	File     string    `json:"file"`
	Format   string    `json:"format"` // "lightproxy" | "burp"
	Time     time.Time `json:"time"`
	Startup  bool      `json:"startup"`  // loaded while starting up
	Changes  []string  `json:"changes"`  // one line per setting or scope change
	Warnings []string  `json:"warnings"` // parts of the file that were not used
	Error    string    `json:"error"`    // set when the file could not be applied
}

// settingsNotInFiles are Settings keys a configuration file cannot set.
var settingsNotInFiles = map[string]string{
	"interceptRequests":  "interception is switched on and off in the Proxy tab",
	"interceptResponses": "interception is switched on and off in the Proxy tab",
	"scope":              "use the \"scope\" section of the file",
	"startupConfigFiles": "the startup list is managed in Settings",
}

// settingsNotExported are left out of saved files (but accepted when loading).
var settingsNotExported = map[string]bool{"mcpToken": true}

type configScopeRule struct {
	Mode    string `json:"mode"`
	Type    string `json:"type"`
	Pattern string `json:"pattern"`
	Enabled *bool  `json:"enabled,omitempty"` // default true
}

type configScope struct {
	Mode  string            `json:"mode,omitempty"`
	Rules []configScopeRule `json:"rules"`
}

type configDoc struct {
	Version  int                        `json:"lightproxy_config"`
	Settings map[string]json.RawMessage `json:"settings,omitempty"`
	Scope    *configScope               `json:"scope,omitempty"`
}

// configPlan is a validated configuration file, ready to apply.
type configPlan struct {
	settings    Settings
	setSettings bool
	rules       []scope.Rule
	setScope    bool
	report      ConfigReport
}

var burpTopKeys = []string{"target", "proxy", "project_options", "user_options"}

// planConfig validates data against the current state and works out what
// applying it would change. It does not change anything.
func planConfig(data []byte, cur Settings, curRules []scope.Rule) (*configPlan, error) {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("not a JSON configuration file: %w", err)
	}
	p := &configPlan{settings: cur, rules: curRules}
	p.report.Changes, p.report.Warnings = []string{}, []string{}
	_, native := top["lightproxy_config"]
	burp := false
	for _, k := range burpTopKeys {
		if _, ok := top[k]; ok {
			burp = true
		}
	}
	switch {
	case native:
		p.report.Format = "lightproxy"
		if err := p.planNative(data, top, cur, curRules); err != nil {
			return nil, err
		}
	case burp:
		p.report.Format = "burp"
		if err := p.planBurp(data, cur, curRules); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New(`not a LightProxy configuration file (no "lightproxy_config" key) or a Burp Suite options file`)
	}
	if p.setSettings {
		if err := p.settings.Validate(); err != nil {
			return nil, err
		}
		p.report.Changes = append(p.report.Changes, settingsDiff(cur, p.settings)...)
	}
	if p.setScope {
		p.report.Changes = append(p.report.Changes, scopeDiff(curRules, p.rules)...)
	}
	return p, nil
}

func (p *configPlan) warn(format string, a ...any) {
	p.report.Warnings = append(p.report.Warnings, fmt.Sprintf(format, a...))
}

func (p *configPlan) planNative(data []byte, top map[string]json.RawMessage, cur Settings, curRules []scope.Rule) error {
	var doc configDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return fmt.Errorf("invalid configuration file: %w", err)
	}
	if doc.Version < 1 {
		return errors.New(`"lightproxy_config" must be the format version (1)`)
	}
	if doc.Version > ConfigVersion {
		return fmt.Errorf("this file is configuration format %d; this LightProxy understands up to %d", doc.Version, ConfigVersion)
	}
	for k := range top {
		if k != "lightproxy_config" && k != "settings" && k != "scope" {
			p.warn("unknown section %q ignored", k)
		}
	}
	known := settingsKeys()
	keys := make([]string, 0, len(doc.Settings))
	for k := range doc.Settings {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if why, no := settingsNotInFiles[k]; no {
			p.warn("setting %q ignored: %s", k, why)
			continue
		}
		if !known[k] {
			p.warn("unknown setting %q ignored", k)
			continue
		}
		// One key at a time, so an error names the setting at fault.
		one, _ := json.Marshal(map[string]json.RawMessage{k: doc.Settings[k]})
		if err := json.Unmarshal(one, &p.settings); err != nil {
			return fmt.Errorf("setting %q has the wrong type: %w", k, err)
		}
		p.setSettings = true
	}
	if doc.Scope != nil {
		var rules []scope.Rule
		for i, r := range doc.Scope.Rules {
			n, err := scope.Normalize(scope.Rule{Mode: r.Mode, Type: r.Type, Pattern: r.Pattern, Enabled: r.Enabled == nil || *r.Enabled})
			if err != nil {
				return fmt.Errorf("scope rule %d (%q): %w", i+1, r.Pattern, err)
			}
			rules = append(rules, n)
		}
		switch doc.Scope.Mode {
		case "", "replace":
			p.rules = rules
		case "merge":
			p.rules = mergeRules(curRules, rules)
		default:
			return fmt.Errorf(`scope mode must be "replace" or "merge", not %q`, doc.Scope.Mode)
		}
		p.setScope = true
	}
	return nil
}

// settingsKeys returns the JSON names of all settings.
func settingsKeys() map[string]bool {
	b, _ := json.Marshal(allFieldsSettings())
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

// allFieldsSettings is a Settings value in which no omitempty field is empty.
func allFieldsSettings() Settings {
	s := DefaultSettings()
	s.Scope = []string{"x"}
	s.StartupConfigFiles = []string{"x"}
	return s
}

// mergeRules appends the rules of add that cur does not have yet.
func mergeRules(cur, add []scope.Rule) []scope.Rule {
	out := append([]scope.Rule{}, cur...)
next:
	for _, r := range add {
		for _, c := range out {
			if sameRule(c, r) {
				continue next
			}
		}
		r.ID = 0
		out = append(out, r)
	}
	return out
}

func settingsMap(s Settings) map[string]json.RawMessage {
	b, _ := json.Marshal(s)
	var m map[string]json.RawMessage
	_ = json.Unmarshal(b, &m)
	return m
}

// settingsDiff lists the settings that differ, one "key: old → new" line each.
func settingsDiff(old, new Settings) []string {
	a, b := settingsMap(old), settingsMap(new)
	keys := make([]string, 0, len(b))
	for k := range b {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		if bytes.Equal(a[k], b[k]) {
			continue
		}
		if k == "mcpToken" {
			out = append(out, "mcpToken: changed (value not shown)")
			continue
		}
		out = append(out, fmt.Sprintf("%s: %s → %s", k, showJSON(a[k]), showJSON(b[k])))
	}
	return out
}

func showJSON(v json.RawMessage) string {
	s := string(v)
	switch s {
	case "", "null", `""`, "[]":
		return "(none)"
	}
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}

func ruleText(r scope.Rule) string {
	s := fmt.Sprintf("%s %s %s", r.Mode, r.Type, r.Pattern)
	if !r.Enabled {
		s += " (disabled)"
	}
	return s
}

// scopeDiff describes how the scope changes.
func scopeDiff(old, new []scope.Rule) []string {
	has := func(l []scope.Rule, r scope.Rule) bool {
		for _, x := range l {
			if sameRule(x, r) && x.Enabled == r.Enabled {
				return true
			}
		}
		return false
	}
	var out []string
	for _, r := range new {
		if !has(old, r) {
			out = append(out, "scope: add "+ruleText(r))
		}
	}
	for _, r := range old {
		if !has(new, r) {
			out = append(out, "scope: remove "+ruleText(r))
		}
	}
	return out
}

// ---- Burp Suite options files ----

// planBurp imports the parts of a Burp Suite options file that LightProxy
// has an equivalent for:
//
//   - target.scope → scope rules, replacing the current scope (simple mode:
//     URL prefixes; advanced mode: protocol/host/port/file regular expressions,
//     combined into one URL regex per rule).
//   - proxy.ssl_pass_through.rules → added to the TLS pass-through hosts.
//   - {project,user}_options.connections.upstream_proxy / socks_proxy → the
//     upstream proxy (LightProxy has one, for all destinations).
//
// Sections that are present but empty are left alone, so a full Burp export
// with default values does not wipe existing LightProxy settings. Burp's
// proxy listeners are not imported: LightProxy keeps its own listen address
// (Burp is often running on the same port).
func (p *configPlan) planBurp(data []byte, cur Settings, curRules []scope.Rule) error {
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return fmt.Errorf("invalid Burp options file: %w", err)
	}
	used := map[string]bool{}

	// Scope.
	if sc, ok := dig(doc, "target", "scope").(map[string]any); ok {
		used["target.scope"] = true
		advanced, _ := sc["advanced_mode"].(bool)
		var rules []scope.Rule
		for _, side := range []struct{ key, mode string }{{"include", scope.Include}, {"exclude", scope.Exclude}} {
			items, _ := sc[side.key].([]any)
			for i, it := range items {
				m, _ := it.(map[string]any)
				if m == nil {
					continue
				}
				r, note, err := burpScopeRule(m, advanced)
				if err == nil {
					r.Mode = side.mode
					r, err = scope.Normalize(r)
				}
				if err != nil {
					p.warn("Burp scope %s rule %d not imported: %v", side.key, i+1, err)
					continue
				}
				if note != "" {
					p.warn("Burp scope %s rule %d (%s): %s", side.key, i+1, r.Pattern, note)
				}
				rules = mergeRules(rules, []scope.Rule{r})
			}
		}
		if len(rules) > 0 {
			p.rules, p.setScope = rules, true
		} else {
			p.warn("the Burp target scope is empty; the current scope is kept")
		}
	}

	// TLS pass-through.
	if rules, ok := dig(doc, "proxy", "ssl_pass_through", "rules").([]any); ok {
		used["proxy.ssl_pass_through"] = true
		hosts := append([]string{}, cur.Passthrough...)
		for i, it := range rules {
			m, _ := it.(map[string]any)
			if m == nil {
				continue
			}
			if en, ok := m["enabled"].(bool); ok && !en {
				p.warn("Burp TLS pass-through rule %d is disabled; not imported", i+1)
				continue
			}
			h, ok := plainHostPattern(str(m["host"]))
			if !ok {
				p.warn("Burp TLS pass-through rule %d (%q) not imported: LightProxy takes host names or *.domain, not regular expressions", i+1, str(m["host"]))
				continue
			}
			if port := str(m["port"]); port != "" && port != "443" && port != "^443$" {
				p.warn("Burp TLS pass-through rule %d: port %q dropped; %s is passed through on every port", i+1, port, h)
			}
			if !MatchHost(hosts, h) || strings.HasPrefix(h, "*.") && !contains(hosts, h) {
				hosts = append(hosts, h)
			}
		}
		if len(hosts) != len(cur.Passthrough) {
			p.settings.Passthrough, p.setSettings = hosts, true
		}
	}

	// Upstream proxy: project options win over user options, as in Burp.
	var upstream string
	for _, lvl := range []string{"user_options", "project_options"} {
		if servers, ok := dig(doc, lvl, "connections", "upstream_proxy", "servers").([]any); ok {
			used[lvl+".connections.upstream_proxy"] = true
			n := 0
			for _, it := range servers {
				m, _ := it.(map[string]any)
				if en, _ := m["enabled"].(bool); m == nil || !en || str(m["proxy_host"]) == "" {
					continue
				}
				n++
				if n > 1 {
					p.warn("%s: LightProxy has one upstream proxy for all destinations; only the first enabled Burp upstream proxy was imported", lvl)
					break
				}
				u := url.URL{Scheme: "http", Host: joinHostPort(str(m["proxy_host"]), str(m["proxy_port"]))}
				if user := str(m["username"]); user != "" {
					u.User = url.UserPassword(user, str(m["password"]))
				}
				if t := strings.ToLower(str(m["authentication_type"])); t != "" && t != "none" && t != "basic" {
					p.warn("%s: upstream proxy authentication %q is not supported (LightProxy sends Basic credentials)", lvl, t)
				}
				if d := str(m["destination_host"]); d != "" && d != "*" {
					p.warn("%s: the Burp upstream proxy applied to destination %q only; LightProxy will use it for every destination", lvl, d)
				}
				upstream = u.String()
			}
		}
		if sp, ok := dig(doc, lvl, "connections", "socks_proxy").(map[string]any); ok {
			used[lvl+".connections.socks_proxy"] = true
			if on, _ := sp["use_proxy"].(bool); on && str(sp["host"]) != "" {
				scheme := "socks5"
				if dns, _ := sp["dns_over_socks"].(bool); dns {
					scheme = "socks5h"
				}
				u := url.URL{Scheme: scheme, Host: joinHostPort(str(sp["host"]), str(sp["port"]))}
				if user := str(sp["username"]); user != "" {
					u.User = url.UserPassword(user, str(sp["password"]))
				}
				if upstream != "" {
					p.warn("%s: Burp chains its upstream proxy through the SOCKS proxy; LightProxy has a single upstream proxy and uses the SOCKS proxy", lvl)
				}
				upstream = u.String()
			}
		}
	}
	if upstream != "" && upstream != cur.UpstreamProxy {
		p.settings.UpstreamProxy, p.setSettings = upstream, true
	}

	if _, ok := dig(doc, "proxy", "request_listeners").([]any); ok {
		used["proxy.request_listeners"] = true
		p.warn("Burp proxy listeners are not imported; LightProxy keeps listening on %s", cur.ProxyAddr)
	}

	// Name what was not looked at, one line, so nothing is silently dropped.
	var ignored []string
	for _, top := range burpTopKeys {
		sec, _ := doc[top].(map[string]any)
		for k, v := range sec {
			name := top + "." + k
			if used[name] {
				continue
			}
			partly := false
			if sub, ok := v.(map[string]any); ok {
				for k2 := range sub {
					if used[name+"."+k2] {
						partly = true
					}
				}
			}
			if !partly {
				ignored = append(ignored, name)
			}
		}
	}
	if len(ignored) > 0 {
		sort.Strings(ignored)
		if len(ignored) > 12 {
			ignored = append(ignored[:12], fmt.Sprintf("… and %d more", len(ignored)-12))
		}
		p.warn("Burp sections with no LightProxy equivalent were not imported: %s", strings.Join(ignored, ", "))
	}
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func dig(v any, path ...string) any {
	for _, k := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// str renders a JSON scalar as text (Burp writes ports as numbers or strings).
func str(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case json.Number:
		return x.String()
	}
	return ""
}

func joinHostPort(host, port string) string {
	if port == "" || port == "0" {
		return host
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]"
	}
	return host + ":" + port
}

var plainHostRe = regexp.MustCompile(`^(\*\.)?[a-z0-9_-]+(\.[a-z0-9_-]+)*$`)

// plainHostPattern accepts a host name or *.domain, also when written as
// the simple regular expression Burp shows for it (^example\.com$,
// .*\.example\.com).
func plainHostPattern(h string) (string, bool) {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimSuffix(strings.TrimPrefix(h, "^"), "$")
	if strings.HasPrefix(h, `.*\.`) {
		h = "*." + h[len(`.*\.`):]
	}
	h = strings.ReplaceAll(h, `\.`, ".")
	h = strings.ReplaceAll(h, `\-`, "-")
	return h, plainHostRe.MatchString(h)
}

// burpScopeRule converts one Burp scope entry. note is set when the
// LightProxy rule is not exactly equivalent.
func burpScopeRule(m map[string]any, advanced bool) (r scope.Rule, note string, err error) {
	r.Enabled = true
	if en, ok := m["enabled"].(bool); ok {
		r.Enabled = en
	}
	if advanced {
		r.Type = scope.TypeRegex
		r.Pattern, err = burpAdvancedRegex(str(m["protocol"]), str(m["host"]), str(m["port"]), str(m["file"]))
		return r, "", err
	}
	prefix := str(m["prefix"])
	if prefix == "" {
		return r, "", errors.New("it has no prefix")
	}
	subdomains, _ := m["include_subdomains"].(bool)
	schemeRe, rest := "https?", prefix
	if i := strings.Index(prefix, "://"); i >= 0 {
		schemeRe, rest = regexp.QuoteMeta(strings.ToLower(prefix[:i])), prefix[i+3:]
	}
	hostPort, path := rest, ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		hostPort, path = rest[:i], rest[i:]
	}
	if hostPort == "" {
		return r, "", fmt.Errorf("prefix %q has no host", prefix)
	}
	plainPath := !strings.ContainsAny(path, "?#")
	switch {
	case !subdomains && plainPath && strings.Contains(prefix, "://") && (path == "" || strings.HasSuffix(path, "/")):
		// "https://host/dir/": exactly a LightProxy URL-prefix rule. A path
		// not ending in "/" is not: Burp compares plain text ("/adm" also
		// covers "/admin"), LightProxy whole path segments, and importing
		// an exclude rule as something narrower would put URLs in scope
		// that Burp kept out. Those become a regular expression (below).
		r.Type, r.Pattern = scope.TypePrefix, prefix
	case path == "" || path == "/":
		if !strings.Contains(prefix, "://") {
			// "host": any scheme, like Burp.
			r.Type, r.Pattern = scope.TypeHost, hostPort
			if subdomains {
				r.Pattern = "*." + hostPort
			}
			return r, "", nil
		}
		fallthrough
	default:
		// Subdomains, a query string or no scheme: an exact regular expression.
		host, port := hostPort, ""
		if i := strings.LastIndexByte(hostPort, ':'); i >= 0 && !strings.HasSuffix(hostPort, "]") {
			host, port = hostPort[:i], hostPort[i+1:]
		}
		re := "^" + schemeRe + "://"
		if subdomains {
			re += `(?:[^/:]+\.)?`
		}
		re += regexp.QuoteMeta(strings.ToLower(host))
		switch {
		case port == "" && schemeRe == "https?":
			re += `(?::\d+)?`
		case port != "" && !(port == "443" && schemeRe == "https") && !(port == "80" && schemeRe == "http"):
			re += ":" + regexp.QuoteMeta(port)
		}
		if path == "" {
			path = "/"
		}
		r.Type, r.Pattern = scope.TypeRegex, re+regexp.QuoteMeta(path)
	}
	return r, note, nil
}

// unanchor removes ^ and $ from a Burp field regex and reports whether they
// were there. Burp matches unanchored expressions anywhere in the field.
func unanchor(re string) (core string, start, end bool) {
	if strings.HasPrefix(re, "^") {
		re, start = re[1:], true
	}
	if strings.HasSuffix(re, "$") && !strings.HasSuffix(re, `\$`) {
		re, end = re[:len(re)-1], true
	}
	return re, start, end
}

// burpAdvancedRegex builds one URL regex from the four fields of a Burp
// advanced-mode scope rule. LightProxy matches it against the URL with
// default ports left out (https://host/path, http://host:8080/path).
func burpAdvancedRegex(protocol, host, port, file string) (string, error) {
	for name, re := range map[string]string{"host": host, "port": port, "file": file} {
		if _, err := regexp.Compile(re); err != nil {
			return "", fmt.Errorf("its %s expression %q is not supported by LightProxy's regex engine (RE2): %v", name, re, err)
		}
	}
	var schemes []string
	switch strings.ToLower(protocol) {
	case "http", "https":
		schemes = []string{strings.ToLower(protocol)}
	case "", "any":
		schemes = []string{"http", "https"}
	default:
		return "", fmt.Errorf("unknown protocol %q", protocol)
	}
	hostRe := `[^/:]+`
	if host != "" {
		c, s, e := unanchor(host)
		hostRe = "(?:" + c + ")"
		if !s {
			hostRe = `[^/:]*` + hostRe
		}
		if !e {
			hostRe += `[^/:]*`
		}
	}
	fileRe := ""
	if file != "" {
		c, s, e := unanchor(file)
		fileRe = "(?:" + c + ")"
		if !s {
			fileRe = `(?:/.*)?` + fileRe
		}
		if e {
			fileRe += "$"
		}
	}
	var alts []string
	for _, sch := range schemes {
		portRe := `(?::\d+)?`
		if port != "" {
			c, _, _ := unanchor(port)
			full := regexp.MustCompile("^(?:" + c + ")$")
			def := "80"
			if sch == "https" {
				def = "443"
			}
			if full.MatchString(def) {
				portRe = "(?::(?:" + c + "))?" // the default port is not written in the URL
			} else {
				portRe = ":(?:" + c + ")"
			}
		}
		alts = append(alts, sch+"://"+hostRe+portRe)
	}
	out := "^(?:" + strings.Join(alts, "|") + ")" + fileRe
	if fileRe == "" {
		out += `(?:[/?#]|$)`
	}
	if _, err := regexp.Compile(out); err != nil {
		return "", err
	}
	return out, nil
}

// ---- engine API ----

func readConfigFile(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", path)
	}
	if st.Size() > MaxConfigFileBytes {
		return nil, fmt.Errorf("%s is too large to be a configuration file (%d MB)", path, st.Size()>>20)
	}
	return os.ReadFile(path)
}

// PreviewConfigFile reports what loading the file would change, without
// changing anything.
func (e *Engine) PreviewConfigFile(path string) (ConfigReport, error) {
	data, err := readConfigFile(path)
	if err != nil {
		return ConfigReport{}, err
	}
	p, err := planConfig(data, e.Settings(), e.ScopeRules())
	if err != nil {
		return ConfigReport{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	p.report.File, p.report.Time = path, time.Now()
	return p.report, nil
}

// LoadConfigFile applies a configuration file. Settings changes are saved to
// settings.json and take effect immediately, like changes made in Settings.
// The outcome (also a failure) is added to ConfigReports.
func (e *Engine) LoadConfigFile(ctx context.Context, path string, startup bool) (ConfigReport, error) {
	rep, err := e.loadConfigFile(ctx, path)
	rep.File, rep.Time, rep.Startup = path, time.Now(), startup
	if rep.Changes == nil {
		rep.Changes = []string{}
	}
	if rep.Warnings == nil {
		rep.Warnings = []string{}
	}
	if err != nil {
		rep.Error = err.Error()
		e.log.Error("configuration file not loaded", "file", path, "err", err)
	} else {
		e.log.Info("configuration file loaded", "file", path, "format", rep.Format, "changes", len(rep.Changes), "warnings", len(rep.Warnings))
		for _, c := range rep.Changes {
			e.log.Info("config: "+c, "file", filepath.Base(path))
		}
		for _, w := range rep.Warnings {
			e.log.Warn("config: "+w, "file", filepath.Base(path))
		}
	}
	e.mu.Lock()
	e.configReports = append(e.configReports, rep)
	if n := len(e.configReports); n > 20 {
		e.configReports = e.configReports[n-20:]
	}
	e.mu.Unlock()
	e.Bus.Emit(EventConfig, rep)
	return rep, err
}

func (e *Engine) loadConfigFile(ctx context.Context, path string) (ConfigReport, error) {
	data, err := readConfigFile(path)
	if err != nil {
		return ConfigReport{}, err
	}
	p, err := planConfig(data, e.Settings(), e.ScopeRules())
	if err != nil {
		return ConfigReport{}, err
	}
	if p.setScope && len(scopeDiff(e.ScopeRules(), p.rules)) > 0 {
		if _, err := e.SetScopeRules(ctx, p.rules); err != nil {
			return p.report, fmt.Errorf("applying scope: %w", err)
		}
	}
	if p.setSettings && len(settingsDiff(e.Settings(), p.settings)) > 0 {
		// The settings are saved even if this fails (e.g. the new listen
		// address is in use), exactly as when saving them in Settings.
		if err := e.UpdateSettings(p.settings); err != nil {
			return p.report, fmt.Errorf("settings applied, but: %w", err)
		}
	}
	return p.report, nil
}

// ConfigReports returns the configuration files loaded since startup,
// oldest first.
func (e *Engine) ConfigReports() []ConfigReport {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return append([]ConfigReport{}, e.configReports...)
}

// LoadStartupConfigs loads the files of the startup list (Settings) and then
// extra (the --config-file arguments), in order, so later files win. Files
// that fail are reported and skipped. It returns the first error.
func (e *Engine) LoadStartupConfigs(ctx context.Context, extra []string) error {
	var first error
	for _, f := range append(e.Settings().StartupConfigFiles, extra...) {
		if _, err := e.LoadConfigFile(ctx, f, true); err != nil && first == nil {
			first = fmt.Errorf("%s: %w", f, err)
		}
	}
	return first
}

// ExportConfig returns the current settings and scope as a configuration
// file. The MCP token is left out, so the file can be shared.
func (e *Engine) ExportConfig() ([]byte, error) {
	doc := configDoc{Version: ConfigVersion, Settings: settingsMap(e.Settings()), Scope: &configScope{Mode: "replace", Rules: []configScopeRule{}}}
	for k := range doc.Settings {
		if _, no := settingsNotInFiles[k]; no || settingsNotExported[k] {
			delete(doc.Settings, k)
		}
	}
	for _, r := range e.ScopeRules() {
		cr := configScopeRule{Mode: r.Mode, Type: r.Type, Pattern: r.Pattern}
		if !r.Enabled {
			off := false
			cr.Enabled = &off
		}
		doc.Scope.Rules = append(doc.Scope.Rules, cr)
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// SaveConfigFile writes ExportConfig to path.
func (e *Engine) SaveConfigFile(path string) error {
	b, err := e.ExportConfig()
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o600)
}

// SetStartupConfigFiles replaces the list of files loaded at every startup.
func (e *Engine) SetStartupConfigFiles(files []string) error {
	s := e.Settings()
	s.StartupConfigFiles = files
	return e.UpdateSettings(s)
}

// ConfigFileArgs extracts --config-file arguments (also -config-file, with
// "=value" or the value as the next argument) from args, resolving relative
// paths against dir. It returns the files and the remaining arguments.
func ConfigFileArgs(args []string, dir string) (files, rest []string, err error) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, val, hasVal := strings.Cut(strings.TrimLeft(a, "-"), "=")
		if !strings.HasPrefix(a, "-") || name != "config-file" {
			rest = append(rest, a)
			continue
		}
		if !hasVal {
			if i+1 >= len(args) {
				return nil, nil, errors.New("--config-file needs a file name")
			}
			i++
			val = args[i]
		}
		if val == "" {
			return nil, nil, errors.New("--config-file needs a file name")
		}
		if !filepath.IsAbs(val) && dir != "" {
			val = filepath.Join(dir, val)
		}
		files = append(files, val)
	}
	return files, rest, nil
}

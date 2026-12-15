package core

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"lightproxy/internal/scope"
	"lightproxy/internal/store"
)

const metaScopeImported = "scope_imported_v02"

// loadScope reads the scope rules, importing the v0.2 host list from
// settings.json the first time this version runs.
func (e *Engine) loadScope() error {
	ctx := context.Background()
	rules, err := e.Store.ScopeRules(ctx)
	if err != nil {
		return err
	}
	if _, done := e.Store.Meta(ctx, metaScopeImported); !done {
		s := e.Settings()
		if len(rules) == 0 && len(s.Scope) > 0 {
			for _, h := range s.Scope {
				r, err := scope.Normalize(scope.Rule{Mode: scope.Include, Type: scope.TypeHost, Pattern: h, Enabled: true})
				if err != nil {
					e.log.Warn("skipping old scope entry", "entry", h, "err", err)
					continue
				}
				rules = append(rules, r)
			}
			if rules, err = e.Store.SaveScopeRules(ctx, rules); err != nil {
				return err
			}
			e.log.Info("imported scope from settings", "rules", len(rules))
		}
		if err := e.Store.SetMeta(ctx, metaScopeImported, "1"); err != nil {
			return err
		}
		if len(s.Scope) > 0 {
			s.Scope = nil
			e.mu.Lock()
			e.settings.Scope = nil
			e.mu.Unlock()
			if err := saveSettings(e.settingsPath(), s); err != nil {
				e.log.Warn("saving settings", "err", err)
			}
		}
	}
	e.applyScope(rules)
	return nil
}

func (e *Engine) applyScope(rules []scope.Rule) {
	m, errs := scope.Compile(rules)
	for i, err := range errs {
		e.log.Warn("ignoring invalid scope rule", "pattern", rules[i].Pattern, "err", err)
	}
	e.mu.Lock()
	e.scopeRules = rules
	e.mu.Unlock()
	e.scopeM.Store(m)
	e.Store.SetScope(m)
}

// Scope returns the current scope matcher (never nil).
func (e *Engine) Scope() *scope.Matcher {
	if m := e.scopeM.Load(); m != nil {
		return m
	}
	return &scope.Matcher{}
}

// ScopeRules returns a copy of the scope rules.
func (e *Engine) ScopeRules() []scope.Rule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return append([]scope.Rule{}, e.scopeRules...)
}

// RuleError is a validation error for one rule in a list.
type RuleError struct {
	Index int
	Err   error
}

func (r *RuleError) Error() string { return fmt.Sprintf("rule %d: %v", r.Index+1, r.Err) }
func (r *RuleError) Unwrap() error { return r.Err }

// SetScopeRules validates, saves and applies the scope. It takes effect
// immediately everywhere scope is used.
func (e *Engine) SetScopeRules(ctx context.Context, rules []scope.Rule) ([]scope.Rule, error) {
	norm := make([]scope.Rule, 0, len(rules))
	for i, r := range rules {
		n, err := scope.Normalize(r)
		if err != nil {
			return nil, &RuleError{Index: i, Err: err}
		}
		norm = append(norm, n)
	}
	saved, err := e.Store.SaveScopeRules(ctx, norm)
	if err != nil {
		return nil, err
	}
	e.applyScope(saved)
	e.Bus.Emit(EventScope, saved)
	return saved, nil
}

// ScopeCheck explains whether a URL is in scope.
type ScopeCheck struct {
	URL      string      `json:"url"`
	InScope  bool        `json:"inScope"`
	Include  *scope.Rule `json:"include"` // first include rule that matched
	Exclude  *scope.Rule `json:"exclude"` // first exclude rule that matched
	Error    string      `json:"error"`
	Defined  bool        `json:"defined"` // at least one include rule is enabled
	Explains string      `json:"explains"`
}

// CheckURL explains the scope decision for an absolute URL.
func (e *Engine) CheckURL(raw string) ScopeCheck {
	m := e.Scope()
	out := ScopeCheck{Defined: m.Defined()}
	t, err := scope.ParseURL(raw)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.URL = t.URL()
	out.InScope, out.Include, out.Exclude = m.Explain(t)
	switch {
	case !out.Defined:
		out.Explains = "No include rules are enabled, so nothing is in scope."
	case out.Exclude != nil:
		out.Explains = "Excluded by " + describeRule(*out.Exclude) + "."
	case out.Include != nil:
		out.Explains = "Included by " + describeRule(*out.Include) + "."
	default:
		out.Explains = "No include rule matches."
	}
	return out
}

func describeRule(r scope.Rule) string {
	names := map[string]string{scope.TypeHost: "host", scope.TypePrefix: "URL prefix", scope.TypeExact: "exact URL", scope.TypeRegex: "regex"}
	return names[r.Type] + " rule " + r.Pattern
}

// RulePreview tells the user what a rule would match before it is saved.
type RulePreview struct {
	Pattern   string   `json:"pattern"` // normalised pattern
	Error     string   `json:"error"`
	Endpoints int      `json:"endpoints"` // site map entries the rule matches
	Hosts     int      `json:"hosts"`     // distinct hosts among them
	Total     int      `json:"total"`     // site map entries in total
	Sample    []string `json:"sample"`    // a few matching URLs
}

// PreviewRule evaluates one rule against the Site Map.
func (e *Engine) PreviewRule(ctx context.Context, r scope.Rule) (RulePreview, error) {
	n, err := scope.Normalize(r)
	if err != nil {
		return RulePreview{Error: err.Error()}, nil
	}
	eps, err := e.Store.Endpoints(ctx, 0, 0)
	if err != nil {
		return RulePreview{}, err
	}
	out := RulePreview{Pattern: n.Pattern, Total: len(eps), Sample: []string{}}
	hosts := map[string]bool{}
	for i := range eps {
		if ok, _ := scope.RuleMatches(n, eps[i].Target()); ok {
			out.Endpoints++
			hosts[eps[i].Host] = true
			if len(out.Sample) < 5 {
				out.Sample = append(out.Sample, eps[i].Method+" "+eps[i].Target().URL())
			}
		}
	}
	out.Hosts = len(hosts)
	return out, nil
}

// ScopeChange describes what a quick scope action did.
type ScopeChange struct {
	Message string       `json:"message"`
	Rules   []scope.Rule `json:"rules"`
}

func sameRule(a, b scope.Rule) bool {
	return a.Mode == b.Mode && a.Type == b.Type && strings.EqualFold(a.Pattern, b.Pattern)
}

// IncludeInScope adds an include rule (or re-enables an identical one) and
// removes any identical exclude rule.
func (e *Engine) IncludeInScope(ctx context.Context, r scope.Rule) (ScopeChange, error) {
	r.Mode, r.Enabled = scope.Include, true
	n, err := scope.Normalize(r)
	if err != nil {
		return ScopeChange{}, err
	}
	rules := e.ScopeRules()
	out := rules[:0:0]
	found := false
	for _, x := range rules {
		ex := n
		ex.Mode = scope.Exclude
		if sameRule(x, ex) {
			continue
		}
		if sameRule(x, n) {
			if found {
				continue
			}
			found = true
			x.Enabled = true
		}
		out = append(out, x)
	}
	if !found {
		out = append(out, n)
	}
	saved, err := e.SetScopeRules(ctx, out)
	if err != nil {
		return ScopeChange{}, err
	}
	return ScopeChange{Message: "Added " + describeRule(n) + " to scope", Rules: saved}, nil
}

// ExcludeFromScope takes a host, folder or endpoint out of scope: identical
// include rules are removed, and if the target is still in scope because a
// broader rule covers it, an exclude rule is added.
func (e *Engine) ExcludeFromScope(ctx context.Context, r scope.Rule, target string) (ScopeChange, error) {
	t, err := scope.ParseURL(target)
	if err != nil {
		return ScopeChange{}, err
	}
	r.Mode, r.Enabled = scope.Include, true
	n, err := scope.Normalize(r)
	if err != nil {
		return ScopeChange{}, err
	}
	rules := e.ScopeRules()
	kept := rules[:0:0]
	removed := 0
	for _, x := range rules {
		if sameRule(x, n) {
			removed++
			continue
		}
		kept = append(kept, x)
	}
	m, _ := scope.Compile(kept)
	added := false
	if m.Match(t) {
		ex := n
		ex.Mode = scope.Exclude
		kept = append(kept, ex)
		added = true
	}
	if removed == 0 && !added {
		return ScopeChange{Message: "Already out of scope", Rules: rules}, nil
	}
	saved, err := e.SetScopeRules(ctx, kept)
	if err != nil {
		return ScopeChange{}, err
	}
	var msg string
	switch {
	case removed > 0 && added:
		msg = "Removed the include " + describeRule(n) + "; " + n.Pattern + " is still covered by a broader rule, so an exclude rule was added"
	case added:
		msg = "Excluded " + n.Pattern + " from scope"
	default:
		msg = "Removed " + describeRule(n) + " from scope"
	}
	return ScopeChange{Message: msg, Rules: saved}, nil
}

// SiteMapPageSize bounds one Site Map reply. The desktop bridge hands every
// reply to WebKit as a single script, and multi-megabyte replies jam it.
const SiteMapPageSize = 2000

// SiteMap is a set of Site Map entries plus a cursor for incremental updates.
type SiteMap struct {
	Endpoints []store.Endpoint `json:"endpoints"`
	Cursor    int64            `json:"cursor"` // pass back as after to continue
	More      bool             `json:"more"`   // another page is waiting
	Defined   bool             `json:"defined"`
}

// SiteMap returns up to limit entries changed after the cursor (0: from the
// start; limit 0: all), with their scope status.
func (e *Engine) SiteMap(ctx context.Context, after int64, limit int) (SiteMap, error) {
	q := limit
	if q > 0 {
		q++ // one extra row tells us whether there is another page
	}
	eps, err := e.Store.Endpoints(ctx, after, q)
	if err != nil {
		return SiteMap{}, err
	}
	out := SiteMap{Cursor: after, Defined: e.Scope().Defined()}
	if limit > 0 && len(eps) > limit {
		eps, out.More = eps[:limit], true
	}
	e.markScope(eps)
	out.Endpoints = eps
	if n := len(eps); n > 0 {
		out.Cursor = eps[n-1].LastFlowID
	}
	return out, nil
}

func (e *Engine) markScope(eps []store.Endpoint) {
	m := e.Scope()
	for i := range eps {
		in, _, ex := m.Explain(eps[i].Target())
		eps[i].InScope, eps[i].Excluded = in, ex != nil
	}
}

// SiteMapWire is a compact Site Map page for the desktop UI: origins are sent
// once and each entry is a short array (see the frontend's decoder).
type SiteMapWire struct {
	Origins [][3]any `json:"origins"` // [scheme, host, port]
	Rows    [][]any  `json:"rows"`    // [id, origin, method, path, hits, firstSeen, lastSeen, lastFlowId, status, mime, title, respLen, flags]
	Cursor  int64    `json:"cursor"`
	More    bool     `json:"more"`
	Defined bool     `json:"defined"`
}

// Flags in SiteMapWire rows.
const (
	wireParams   = 1
	wireInScope  = 2
	wireExcluded = 4
)

// SiteMapWirePage returns one compact page of the Site Map.
func (e *Engine) SiteMapWirePage(ctx context.Context, after int64) (SiteMapWire, error) {
	sm, err := e.SiteMap(ctx, after, SiteMapPageSize)
	if err != nil {
		return SiteMapWire{}, err
	}
	out := SiteMapWire{Origins: [][3]any{}, Rows: make([][]any, 0, len(sm.Endpoints)), Cursor: sm.Cursor, More: sm.More, Defined: sm.Defined}
	idx := map[[3]any]int{}
	for _, ep := range sm.Endpoints {
		key := [3]any{ep.Scheme, ep.Host, ep.Port}
		o, ok := idx[key]
		if !ok {
			o = len(out.Origins)
			idx[key] = o
			out.Origins = append(out.Origins, key)
		}
		flags := 0
		if ep.Params {
			flags |= wireParams
		}
		if ep.InScope {
			flags |= wireInScope
		}
		if ep.Excluded {
			flags |= wireExcluded
		}
		out.Rows = append(out.Rows, []any{ep.ID, o, ep.Method, ep.Path, ep.Hits, ep.FirstSeen, ep.LastSeen, ep.LastFlowID,
			ep.Status, ep.MIME, ep.Title, ep.RespLen, flags})
	}
	return out, nil
}

// EndpointFlows returns the captured requests of a Site Map entry.
func (e *Engine) EndpointFlows(ctx context.Context, id int64, limit int) ([]FlowSummary, error) {
	flows, err := e.Store.EndpointFlows(ctx, id, limit)
	if err != nil {
		return nil, err
	}
	out := make([]FlowSummary, len(flows))
	for i := range flows {
		out[i] = summary(&flows[i])
	}
	return out, nil
}

// DeleteEndpoints removes entries from the Site Map (not from HTTP History).
func (e *Engine) DeleteEndpoints(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return errors.New("nothing selected")
	}
	return e.Store.DeleteEndpoints(ctx, ids)
}

// ClearSiteMap removes every Site Map entry (not HTTP History).
func (e *Engine) ClearSiteMap(ctx context.Context) error {
	if err := e.Store.ClearSiteMap(ctx); err != nil {
		return err
	}
	e.Bus.Emit(EventSiteMapReload, nil)
	return nil
}

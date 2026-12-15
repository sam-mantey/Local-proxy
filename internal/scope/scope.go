// Package scope decides which URLs are in the user's testing scope.
//
// A URL is in scope when it matches at least one enabled include rule and no
// enabled exclude rule. Scope is a filter for the UI, interception options and
// AI agents; it never blocks traffic.
package scope

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Rule types.
const (
	TypeHost   = "host"   // host name, IP, *.domain or CIDR, optional :port
	TypePrefix = "prefix" // URL and everything below it
	TypeExact  = "exact"  // exactly this URL (query string ignored)
	TypeRegex  = "regex"  // RE2 regular expression against the full URL
)

// Rule modes.
const (
	Include = "include"
	Exclude = "exclude"
)

// Rule is one scope rule as stored and edited.
type Rule struct {
	ID      int64  `json:"id"`
	Mode    string `json:"mode"` // include | exclude
	Type    string `json:"type"` // host | prefix | exact | regex
	Pattern string `json:"pattern"`
	Enabled bool   `json:"enabled"`
}

// Target is the URL being tested, split into the parts rules look at.
type Target struct {
	Scheme string // "http" or "https"
	Host   string // lower-case, no brackets
	Port   int
	Path   string // origin-form request target; may include a query string
}

// URL returns the target as displayed elsewhere in LightProxy (default ports omitted).
func (t Target) URL() string {
	host := t.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if t.Port != defaultPort(t.Scheme) {
		host += ":" + strconv.Itoa(t.Port)
	}
	p := t.Path
	if p == "" {
		p = "/"
	}
	return t.Scheme + "://" + host + p
}

func defaultPort(scheme string) int {
	if scheme == "https" {
		return 443
	}
	return 80
}

// ParseURL turns an absolute http(s) URL into a Target.
func ParseURL(raw string) (Target, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return Target{}, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return Target{}, errors.New("URL must start with http:// or https://")
	}
	if u.Hostname() == "" {
		return Target{}, errors.New("URL has no host")
	}
	t := Target{Scheme: u.Scheme, Host: strings.ToLower(u.Hostname()), Port: defaultPort(u.Scheme), Path: u.EscapedPath()}
	if p := u.Port(); p != "" {
		if t.Port, err = strconv.Atoi(p); err != nil || t.Port <= 0 || t.Port > 65535 {
			return Target{}, fmt.Errorf("invalid port %q", p)
		}
	}
	if t.Path == "" {
		t.Path = "/"
	}
	if u.RawQuery != "" {
		t.Path += "?" + u.RawQuery
	}
	return t, nil
}

// ---- compiled rules ----

type hostPat struct {
	name     string     // exact host, or the base domain when wildcard
	wildcard bool       // *.name: name itself and all subdomains
	cidr     *net.IPNet // set for CIDR patterns
}

func (h hostPat) match(host string) bool {
	switch {
	case h.cidr != nil:
		ip := net.ParseIP(host)
		return ip != nil && h.cidr.Contains(ip)
	case h.wildcard:
		return host == h.name || strings.HasSuffix(host, "."+h.name)
	}
	return host == h.name
}

type compiled struct {
	rule   Rule
	scheme string // "" = any
	host   hostPat
	port   int // 0 = any
	path   string
	re     *regexp.Regexp
}

func (c *compiled) match(t Target) bool {
	if c.re != nil {
		return c.re.MatchString(t.URL())
	}
	if c.scheme != "" && c.scheme != t.Scheme {
		return false
	}
	if c.port != 0 && c.port != t.Port {
		return false
	}
	if !c.host.match(t.Host) {
		return false
	}
	switch c.rule.Type {
	case TypeHost:
		return true
	case TypeExact:
		return stripQuery(t.Path) == c.path
	default: // prefix: segment-aware, so /api matches /api, /api/ and /api/x but not /apiv2
		p := stripQuery(t.Path)
		if c.path == "/" || p == c.path {
			return true
		}
		if !strings.HasPrefix(p, c.path) {
			return false
		}
		return strings.HasSuffix(c.path, "/") || p[len(c.path)] == '/'
	}
}

func stripQuery(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		return "/"
	}
	return p
}

// Matcher evaluates a set of rules. The zero value matches nothing.
type Matcher struct {
	include []*compiled
	exclude []*compiled
}

// Normalize validates a rule and returns it with its pattern in canonical form.
func Normalize(r Rule) (Rule, error) {
	c, err := compile(r)
	if err != nil {
		return r, err
	}
	return c.rule, nil
}

func compile(r Rule) (*compiled, error) {
	r.Pattern = strings.TrimSpace(r.Pattern)
	if r.Mode != Include && r.Mode != Exclude {
		return nil, fmt.Errorf("mode must be %q or %q", Include, Exclude)
	}
	if r.Pattern == "" {
		return nil, errors.New("pattern is empty")
	}
	c := &compiled{}
	switch r.Type {
	case TypeHost:
		if strings.Contains(r.Pattern, "://") {
			return nil, errors.New("enter a host name without http:// (use a URL rule to match a scheme or path)")
		}
		host, port, err := parseHostPort(r.Pattern)
		if err != nil {
			return nil, err
		}
		c.host, c.port = host, port
		r.Pattern = formatHostPort(host, port)
	case TypePrefix, TypeExact:
		if err := c.parseURLPattern(r.Pattern); err != nil {
			return nil, err
		}
		r.Pattern = c.formatURLPattern()
	case TypeRegex:
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			return nil, fmt.Errorf("invalid regular expression: %w", err)
		}
		c.re = re
	default:
		return nil, fmt.Errorf("unknown rule type %q", r.Type)
	}
	c.rule = r
	return c, nil
}

func parseHostPort(s string) (hostPat, int, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.Contains(s, "/") {
		if _, n, err := net.ParseCIDR(s); err == nil {
			return hostPat{name: n.String(), cidr: n}, 0, nil
		}
		return hostPat{}, 0, errors.New("a host rule cannot contain a path (use a URL rule)")
	}
	host, port := s, 0
	if h, p, err := net.SplitHostPort(s); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return hostPat{}, 0, fmt.Errorf("invalid port %q", p)
		}
		host, port = h, n
	} else if strings.Count(s, ":") == 1 {
		return hostPat{}, 0, fmt.Errorf("invalid host or port in %q", s)
	}
	host = strings.TrimSuffix(strings.Trim(host, "[]"), ".")
	hp := hostPat{name: host}
	if strings.HasPrefix(host, "*.") {
		hp.name, hp.wildcard = host[2:], true
	}
	if hp.name == "" || strings.ContainsAny(hp.name, " *?#@\\") {
		return hostPat{}, 0, fmt.Errorf("invalid host %q (use *.example.com for subdomains)", s)
	}
	return hp, port, nil
}

func formatHostPort(h hostPat, port int) string {
	name := h.name
	if h.wildcard {
		name = "*." + name
	}
	if port == 0 || h.cidr != nil {
		return name
	}
	if strings.Contains(name, ":") {
		name = "[" + name + "]"
	}
	return name + ":" + strconv.Itoa(port)
}

func (c *compiled) parseURLPattern(s string) error {
	if i := strings.Index(s, "://"); i >= 0 {
		c.scheme = strings.ToLower(s[:i])
		if c.scheme != "http" && c.scheme != "https" {
			return errors.New("URL must start with http://, https:// or the host name")
		}
		s = s[i+3:]
	}
	if strings.ContainsAny(s, "?#") {
		return errors.New("query strings are ignored by URL rules; use a regex rule to match them")
	}
	hostPart, path := s, "/"
	if i := strings.IndexByte(s, '/'); i >= 0 {
		hostPart, path = s[:i], s[i:]
	}
	if hostPart == "" {
		return errors.New("URL has no host")
	}
	h, port, err := parseHostPort(hostPart)
	if err != nil {
		return err
	}
	if h.cidr != nil {
		return errors.New("CIDR ranges are only supported in host rules")
	}
	if port == 0 && c.scheme != "" {
		port = defaultPort(c.scheme)
	}
	c.host, c.port, c.path = h, port, path
	return nil
}

func (c *compiled) formatURLPattern() string {
	hp := formatHostPort(c.host, c.port)
	if c.scheme == "" {
		return hp + c.path
	}
	if c.port == defaultPort(c.scheme) {
		hp = formatHostPort(c.host, 0)
	}
	return c.scheme + "://" + hp + c.path
}

// Compile builds a Matcher from rules. Disabled rules are skipped; invalid
// rules are skipped and reported in errs (keyed by index).
func Compile(rules []Rule) (*Matcher, map[int]error) {
	m := &Matcher{}
	errs := map[int]error{}
	for i, r := range rules {
		c, err := compile(r)
		if err != nil {
			errs[i] = err
			continue
		}
		if !r.Enabled {
			continue
		}
		if r.Mode == Include {
			m.include = append(m.include, c)
		} else {
			m.exclude = append(m.exclude, c)
		}
	}
	return m, errs
}

// Defined reports whether any include rule is active.
func (m *Matcher) Defined() bool { return m != nil && len(m.include) > 0 }

// Match reports whether t is in scope.
func (m *Matcher) Match(t Target) bool {
	in, _, _ := m.Explain(t)
	return in
}

// Explain reports whether t is in scope, the first include rule that matched
// and the first exclude rule that matched (nil if none).
func (m *Matcher) Explain(t Target) (in bool, include, exclude *Rule) {
	if m == nil {
		return false, nil, nil
	}
	t.Host = strings.ToLower(t.Host)
	for _, c := range m.include {
		if c.match(t) {
			r := c.rule
			include = &r
			break
		}
	}
	for _, c := range m.exclude {
		if c.match(t) {
			r := c.rule
			exclude = &r
			break
		}
	}
	return include != nil && exclude == nil, include, exclude
}

// Excluded reports whether an enabled exclude rule matches t.
func (m *Matcher) Excluded(t Target) bool {
	_, _, ex := m.Explain(t)
	return ex != nil
}

// RuleMatches reports whether a single (valid) rule matches t, ignoring its mode.
func RuleMatches(r Rule, t Target) (bool, error) {
	c, err := compile(r)
	if err != nil {
		return false, err
	}
	t.Host = strings.ToLower(t.Host)
	return c.match(t), nil
}

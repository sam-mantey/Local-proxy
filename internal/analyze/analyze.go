// Package analyze performs lightweight passive checks on an HTTP exchange.
// It is intentionally heuristic: findings are leads for a tester to verify.
package analyze

import (
	"regexp"
	"sort"
	"strings"

	"lightproxy/internal/httpmsg"
)

// Finding is a single observation.
type Finding struct {
	Severity string `json:"severity"` // info | low | medium | high
	Title    string `json:"title"`
	Detail   string `json:"detail"`
}

// Report is the result of analysing an exchange.
type Report struct {
	Findings     []Finding `json:"findings"`
	Technologies []string  `json:"technologies"`
	Reflected    []string  `json:"reflectedParams"`
}

var errorPatterns = []struct {
	re   *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`(?i)you have an error in your sql syntax|warning: mysqli?_|unclosed quotation mark|quoted string not properly terminated|ORA-\d{5}|PG::SyntaxError|SQLSTATE\[|sqlite3?\.OperationalError|syntax error at or near`), "SQL error message"},
	{regexp.MustCompile(`Traceback \(most recent call last\)`), "Python traceback"},
	{regexp.MustCompile(`(?m)^\s+at [\w$.]+\([\w]+\.java:\d+\)`), "Java stack trace"},
	{regexp.MustCompile(`(?i)PHP (Fatal error|Warning|Notice|Parse error):`), "PHP error"},
	{regexp.MustCompile(`(?i)System\.[A-Za-z.]+Exception|Server Error in '/' Application`), ".NET exception"},
	{regexp.MustCompile(`(?m)^\s+at .+ \(.+\.js:\d+:\d+\)`), "Node.js stack trace"},
	{regexp.MustCompile(`<title>Index of /`), "Directory listing"},
}

var secretPatterns = []struct {
	re   *regexp.Regexp
	what string
}{
	{regexp.MustCompile(`AKIA[0-9A-Z]{16}`), "AWS access key ID"},
	{regexp.MustCompile(`-----BEGIN (RSA |EC |OPENSSH |DSA )?PRIVATE KEY-----`), "Private key"},
	{regexp.MustCompile(`AIza[0-9A-Za-z_\-]{35}`), "Google API key"},
	{regexp.MustCompile(`gh[pousr]_[0-9A-Za-z]{36}`), "GitHub token"},
	{regexp.MustCompile(`xox[baprs]-[0-9A-Za-z-]{10,}`), "Slack token"},
	{regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`), "JSON Web Token"},
}

var versionRe = regexp.MustCompile(`\d+\.\d+`)

// Analyze inspects req/resp. scheme is "http" or "https". body must be the
// decoded (Content-Encoding removed) response body.
func Analyze(scheme string, req *httpmsg.Request, resp *httpmsg.Response, body []byte) Report {
	r := Report{Findings: []Finding{}, Technologies: []string{}, Reflected: []string{}}
	if resp == nil {
		return r
	}
	add := func(sev, title, detail string) {
		r.Findings = append(r.Findings, Finding{Severity: sev, Title: title, Detail: detail})
	}
	h := resp.Headers
	mt := httpmsg.MediaType(h.Get("Content-Type"))
	isHTML := mt == "text/html"
	text := string(body)

	// Security headers (only meaningful on HTML documents).
	if isHTML && resp.StatusCode < 400 {
		if !h.Has("Content-Security-Policy") {
			add("low", "Missing Content-Security-Policy", "No CSP header on an HTML response.")
		}
		csp := strings.ToLower(h.Get("Content-Security-Policy"))
		if !h.Has("X-Frame-Options") && !strings.Contains(csp, "frame-ancestors") {
			add("low", "Clickjacking protection missing", "Neither X-Frame-Options nor CSP frame-ancestors is set.")
		}
		if !strings.EqualFold(h.Get("X-Content-Type-Options"), "nosniff") {
			add("info", "Missing X-Content-Type-Options: nosniff", "")
		}
		if scheme == "https" && !h.Has("Strict-Transport-Security") {
			add("low", "Missing Strict-Transport-Security", "HTTPS response without HSTS.")
		}
	}
	if h.Get("Content-Type") == "" && len(body) > 0 {
		add("info", "Missing Content-Type", "Response body without a Content-Type header.")
	}

	// Cookies.
	for _, sc := range h.Values("Set-Cookie") {
		name, _, _ := strings.Cut(sc, "=")
		low := strings.ToLower(sc)
		var missing []string
		if scheme == "https" && !strings.Contains(low, "; secure") && !strings.HasSuffix(low, ";secure") && !strings.Contains(low, ";secure;") {
			missing = append(missing, "Secure")
		}
		if !strings.Contains(low, "httponly") {
			missing = append(missing, "HttpOnly")
		}
		if !strings.Contains(low, "samesite") {
			missing = append(missing, "SameSite")
		}
		if len(missing) > 0 {
			add("low", "Cookie flags missing: "+strings.TrimSpace(name), "Cookie set without "+strings.Join(missing, ", ")+".")
		}
	}

	// CORS.
	acao := h.Get("Access-Control-Allow-Origin")
	acac := strings.EqualFold(h.Get("Access-Control-Allow-Credentials"), "true")
	if acao != "" {
		origin := ""
		if req != nil {
			origin = req.Headers.Get("Origin")
		}
		switch {
		case acao == "*" && acac:
			add("medium", "CORS: wildcard origin with credentials", "Browsers reject this, but it indicates a permissive policy.")
		case origin != "" && acao == origin && acac:
			add("medium", "CORS: origin reflected with credentials", "Access-Control-Allow-Origin echoes the request Origin ("+origin+") and allows credentials. Verify with an attacker-controlled origin.")
		case acao == "null" && acac:
			add("medium", "CORS: 'null' origin trusted with credentials", "")
		case acao == "*":
			add("info", "CORS: wildcard origin", "")
		}
	}

	// Version disclosure / technologies.
	techs := map[string]bool{}
	for _, name := range []string{"Server", "X-Powered-By", "X-AspNet-Version", "X-AspNetMvc-Version", "X-Generator", "X-Drupal-Cache", "X-Runtime"} {
		if v := h.Get(name); v != "" {
			techs[name+": "+v] = true
			if versionRe.MatchString(v) && name != "X-Runtime" {
				add("info", "Version disclosure in "+name, v)
			}
		}
	}
	cookieTech := map[string]string{"PHPSESSID": "PHP", "JSESSIONID": "Java", "ASP.NET_SessionId": "ASP.NET", "laravel_session": "Laravel", "csrftoken": "Django", "connect.sid": "Express", "_rails": "Ruby on Rails", "wordpress_": "WordPress", "ci_session": "CodeIgniter"}
	for _, sc := range h.Values("Set-Cookie") {
		for k, v := range cookieTech {
			if strings.HasPrefix(sc, k) {
				techs[v] = true
			}
		}
	}
	if m := regexp.MustCompile(`(?i)<meta[^>]+name=["']generator["'][^>]+content=["']([^"']+)`).FindStringSubmatch(text); m != nil {
		techs["Generator: "+m[1]] = true
	}
	if strings.Contains(text, "/wp-content/") {
		techs["WordPress"] = true
	}
	for t := range techs {
		r.Technologies = append(r.Technologies, t)
	}
	sort.Strings(r.Technologies)

	// Error messages and secrets.
	if httpmsg.IsTextual(mt) || mt == "" {
		for _, p := range errorPatterns {
			if loc := p.re.FindStringIndex(text); loc != nil {
				add("medium", p.what+" in response", snippet(text, loc[0], loc[1]))
			}
		}
		for _, p := range secretPatterns {
			if loc := p.re.FindStringIndex(text); loc != nil {
				sev := "high"
				if p.what == "JSON Web Token" {
					sev = "info"
				}
				add(sev, p.what+" in response", snippet(text, loc[0], loc[1]))
			}
		}
	}

	// Reflected parameters.
	if req != nil && len(body) > 0 {
		seen := map[string]bool{}
		for _, p := range req.Params() {
			if p.Source == "cookie" || len(p.Value) < 4 || seen[p.Name] {
				continue
			}
			if idx := strings.Index(text, p.Value); idx >= 0 {
				seen[p.Name] = true
				r.Reflected = append(r.Reflected, p.Name)
				sev := "info"
				detail := "Value of " + p.Source + " parameter '" + p.Name + "' appears in the response."
				if strings.ContainsAny(p.Value, `<>"'`) {
					sev = "medium"
					detail += " The value contains HTML metacharacters that are reflected unencoded — test for XSS."
				}
				add(sev, "Reflected parameter: "+p.Name, detail+" Context: "+snippet(text, idx, idx+len(p.Value)))
			}
		}
	}
	return r
}

func snippet(s string, start, end int) string {
	a := start - 60
	if a < 0 {
		a = 0
	}
	b := end + 60
	if b > len(s) {
		b = len(s)
	}
	out := strings.Join(strings.Fields(s[a:b]), " ")
	if len(out) > 240 {
		out = out[:240] + "…"
	}
	return out
}

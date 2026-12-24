package store

import (
	"database/sql/driver"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"modernc.org/sqlite"
)

// Filter selects and orders flows. All conditions are combined with AND.
type Filter struct {
	Query     string   `json:"query"`     // search term: request, response, decoded bodies, host, title, notes
	Host      string   `json:"host"`      // substring of host
	Method    string   `json:"method"`    // exact (case-insensitive)
	Status    string   `json:"status"`    // "200", "4xx", "" ...
	Source    string   `json:"source"`    // proxy | repeater | mcp
	MIME      string   `json:"mime"`      // substring
	Highlight string   `json:"highlight"` // exact colour
	AfterID   int64    `json:"afterId"`   // id > AfterID
	BeforeID  int64    `json:"beforeId"`  // id < BeforeID (0 = no bound)
	Limit     int      `json:"limit"`
	Offset    int      `json:"offset"`
	Ascending bool     `json:"ascending"` // capture order when SortBy is empty
	Hosts     []string `json:"hosts"`     // host must match one ("example.com", "*.example.com"); independent of scope

	// Search term modifiers.
	Regex         bool `json:"regex"`
	CaseSensitive bool `json:"caseSensitive"`
	Negative      bool `json:"negative"` // exclude flows matching Query

	ScopeOnly       bool     `json:"scopeOnly"`      // only flows the store's scope matcher accepts (see Store.SetScope)
	HideNoResponse  bool     `json:"hideNoResponse"` // only flows that got a response
	ParamsOnly      bool     `json:"paramsOnly"`     // only requests with a query string or body
	HideMIME        []string `json:"hideMime"`       // MIME categories to hide (see MIMECategories)
	HideStatus      []int    `json:"hideStatus"`     // status classes to hide: 2, 3, 4, 5
	ShowExt         []string `json:"showExt"`        // only these file extensions
	HideExt         []string `json:"hideExt"`        // never these file extensions
	NotesOnly       bool     `json:"notesOnly"`
	HighlightedOnly bool     `json:"highlightedOnly"`
	ListenerPort    int      `json:"listenerPort"`

	// SortBy is one of SortKeys; empty means capture order.
	SortBy   string `json:"sortBy"`
	SortDesc bool   `json:"sortDesc"`
}

func (fl Filter) limit() int {
	switch {
	case fl.Limit <= 0:
		return 500
	case fl.Limit > 20000:
		return 20000
	}
	return fl.Limit
}

// MIMECategories are the buckets every response falls into, in the order
// they are tested.
var MIMECategories = []string{"html", "image", "script", "css", "xml", "flash", "text", "binary"}

// mimeCatExpr classifies a flow. Flows without a response, and responses with
// neither a Content-Type nor a body (redirects, 204/304), have no category and
// are never hidden by the MIME filter.
const mimeCatExpr = `CASE
 WHEN status = 0 OR (mime = '' AND resp_len = 0) THEN ''
 WHEN mime LIKE '%html%' THEN 'html'
 WHEN mime LIKE 'image/%' THEN 'image'
 WHEN mime LIKE '%javascript%' OR mime LIKE '%ecmascript%' OR mime LIKE '%json%' THEN 'script'
 WHEN mime LIKE '%css%' THEN 'css'
 WHEN mime LIKE '%xml%' THEN 'xml'
 WHEN mime LIKE '%flash%' OR mime = 'video/x-flv' THEN 'flash'
 WHEN mime LIKE 'text/%' OR mime LIKE '%urlencoded%' OR mime LIKE '%yaml%' OR mime LIKE '%csv%' OR mime LIKE '%graphql%' THEN 'text'
 ELSE 'binary' END`

type sortCol struct {
	expr string
	kind int // 0 plain number, 1 text (''=missing), 2 number (0=missing)
}

// SortKeys maps sortable column names to SQL.
var SortKeys = map[string]sortCol{
	"id":       {"flows.id", 0},
	"host":     {"host", 1},
	"method":   {"method", 1},
	"url":      {"(scheme || '://' || host || path)", 1},
	"path":     {"path", 1},
	"status":   {"status", 2},
	"length":   {"resp_len", 0},
	"mime":     {"mime", 1},
	"ext":      {"ext", 1},
	"title":    {"title", 1},
	"ip":       {"ip", 1},
	"port":     {"port", 0},
	"time":     {"ts", 0},
	"notes":    {"notes", 1},
	"duration": {"duration_ms", 0},
	"source":   {"source", 1},
	"listener": {"listener_port", 2},
	"proto":    {"client_proto", 1},
	"upstream": {"upstream_proto", 1},
}

// orderBy builds the ORDER BY clause. Missing values always sort last,
// whichever the direction, and ties fall back to capture order.
func (fl Filter) orderBy() string {
	c, ok := SortKeys[fl.SortBy]
	if !ok {
		if fl.Ascending {
			return " ORDER BY flows.id ASC"
		}
		return " ORDER BY flows.id DESC"
	}
	dir := " ASC"
	if fl.SortDesc {
		dir = " DESC"
	}
	switch {
	case fl.SortBy == "id":
		return " ORDER BY flows.id" + dir
	case c.kind == 1:
		return " ORDER BY (" + c.expr + " = '') ASC, " + c.expr + " COLLATE NOCASE" + dir + ", flows.id DESC"
	case c.kind == 2:
		return " ORDER BY (" + c.expr + " = 0) ASC, " + c.expr + dir + ", flows.id DESC"
	}
	return " ORDER BY " + c.expr + dir + ", flows.id DESC"
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func cleanExts(in []string) []any {
	var out []any
	for _, x := range in {
		x = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(x)), ".")
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// searchCond builds the search-term condition.
func (fl Filter) searchCond() (string, []any, error) {
	q := fl.Query
	if !fl.Regex {
		q = strings.TrimSpace(q)
	}
	if q == "" {
		return "", nil, nil
	}
	bodyFields := []string{"CAST(b.request AS TEXT)", "COALESCE(CAST(b.response AS TEXT), '')", "b.search"}
	flowFields := []string{"host", "title", "notes"}
	var match func(field string) string
	var arg any
	switch {
	case fl.Regex:
		pat := q
		if !fl.CaseSensitive {
			pat = "(?i)" + pat
		}
		if _, err := compileCached(pat); err != nil {
			return "", nil, fmt.Errorf("invalid regular expression: %w", err)
		}
		arg = pat
		match = func(f string) string { return "regexp(?, " + f + ")" }
	case fl.CaseSensitive:
		arg = q
		match = func(f string) string { return "instr(" + f + ", ?) > 0" }
	default:
		arg = "%" + escapeLike(q) + "%"
		match = func(f string) string { return f + ` LIKE ? ESCAPE '\'` }
	}
	var args []any
	var body, flow []string
	for _, f := range flowFields {
		flow = append(flow, match(f))
		args = append(args, arg)
	}
	for _, f := range bodyFields {
		body = append(body, match(f))
		args = append(args, arg)
	}
	cond := "(" + strings.Join(flow, " OR ") + " OR EXISTS (SELECT 1 FROM flow_bodies b WHERE b.id = flows.id AND (" + strings.Join(body, " OR ") + ")))"
	if fl.Negative {
		cond = "NOT " + cond
	}
	return cond, args, nil
}

// where builds the WHERE clause. scopeKey identifies the store's scope
// matcher for the in_scope() SQL function.
func (fl Filter) where(scopeKey int64) (string, []any, error) {
	var conds []string
	var args []any
	add := func(cond string, a ...any) {
		conds = append(conds, cond)
		args = append(args, a...)
	}
	sc, sargs, err := fl.searchCond()
	if err != nil {
		return "", nil, err
	}
	if sc != "" {
		add(sc, sargs...)
	}
	if fl.Host != "" {
		add(`host LIKE ? ESCAPE '\'`, "%"+escapeLike(fl.Host)+"%")
	}
	if fl.Method != "" {
		add(`method = ? COLLATE NOCASE`, fl.Method)
	}
	if st := strings.ToLower(strings.TrimSpace(fl.Status)); st != "" {
		if len(st) == 3 && strings.HasSuffix(st, "xx") && st[0] >= '0' && st[0] <= '9' {
			base := int(st[0]-'0') * 100
			add(`status >= ? AND status < ?`, base, base+100)
		} else if n, err := strconv.Atoi(st); err == nil {
			add(`status = ?`, n)
		}
	}
	if fl.Source != "" {
		add(`source = ?`, fl.Source)
	}
	if fl.MIME != "" {
		add(`mime LIKE ? ESCAPE '\'`, "%"+escapeLike(fl.MIME)+"%")
	}
	if fl.Highlight != "" {
		add(`highlight = ?`, fl.Highlight)
	}
	if fl.AfterID > 0 {
		add(`flows.id > ?`, fl.AfterID)
	}
	if fl.BeforeID > 0 {
		add(`flows.id < ?`, fl.BeforeID)
	}
	var hc []string
	var hargs []any
	for _, h := range fl.Hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if strings.HasPrefix(h, "*.") {
			hc = append(hc, `(host = ? OR host LIKE ? ESCAPE '\')`)
			hargs = append(hargs, h[2:], "%."+escapeLike(h[2:]))
		} else {
			hc = append(hc, `host = ?`)
			hargs = append(hargs, h)
		}
	}
	if len(hc) > 0 {
		add("("+strings.Join(hc, " OR ")+")", hargs...)
	}
	if fl.ScopeOnly {
		add(`in_scope(?, scheme, host, port, path) = 1`, scopeKey)
	}
	if fl.HideNoResponse {
		add(`status <> 0`)
	}
	if fl.ParamsOnly {
		add(`(instr(path, '?') > 0 OR req_len > 0)`)
	}
	if len(fl.HideMIME) > 0 {
		a := make([]any, len(fl.HideMIME))
		for i, m := range fl.HideMIME {
			a[i] = m
		}
		add("("+mimeCatExpr+") NOT IN ("+placeholders(len(a))+")", a...)
	}
	for _, c := range fl.HideStatus {
		switch c {
		case 2: // informational responses are grouped with success
			add(`NOT (status >= 100 AND status < 300)`)
		case 3, 4, 5:
			add(`NOT (status >= ? AND status < ?)`, c*100, c*100+100)
		}
	}
	if a := cleanExts(fl.ShowExt); len(a) > 0 {
		add("ext IN ("+placeholders(len(a))+")", a...)
	}
	if a := cleanExts(fl.HideExt); len(a) > 0 {
		add("ext NOT IN ("+placeholders(len(a))+")", a...)
	}
	if fl.NotesOnly {
		add(`notes <> ''`)
	}
	if fl.HighlightedOnly {
		add(`highlight <> ''`)
	}
	if fl.ListenerPort > 0 {
		add(`listener_port = ?`, fl.ListenerPort)
	}
	if len(conds) == 0 {
		return "", args, nil
	}
	return " WHERE " + strings.Join(conds, " AND "), args, nil
}

// ---- regexp(pattern, text) SQL function ----

var (
	reMu    sync.Mutex
	reCache = map[string]*regexp.Regexp{}
)

func compileCached(pat string) (*regexp.Regexp, error) {
	reMu.Lock()
	defer reMu.Unlock()
	if re, ok := reCache[pat]; ok {
		return re, nil
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, err
	}
	if len(reCache) > 64 {
		reCache = map[string]*regexp.Regexp{}
	}
	reCache[pat] = re
	return re, nil
}

func init() {
	// Go's regexp is RE2: matching is linear in the input, so a hostile or
	// careless pattern cannot stall the UI.
	sqlite.MustRegisterDeterministicScalarFunction("regexp", 2, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		pat, ok := args[0].(string)
		if !ok {
			return int64(0), nil
		}
		re, err := compileCached(pat)
		if err != nil {
			return nil, err
		}
		var hit bool
		switch v := args[1].(type) {
		case string:
			hit = re.MatchString(v)
		case []byte:
			hit = re.Match(v)
		}
		if hit {
			return int64(1), nil
		}
		return int64(0), nil
	})
}

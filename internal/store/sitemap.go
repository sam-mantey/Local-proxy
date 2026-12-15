package store

import (
	"context"
	"database/sql/driver"
	"strings"
	"sync"
	"sync/atomic"

	"modernc.org/sqlite"

	"lightproxy/internal/scope"
)

// Endpoint is one Site Map entry: a method and URL (query string removed)
// seen in proxy traffic, with figures from its captured requests.
type Endpoint struct {
	ID         int64  `json:"id"`
	Scheme     string `json:"scheme"`
	Host       string `json:"host"`
	Port       int    `json:"port"`
	Method     string `json:"method"`
	Path       string `json:"path"`
	Hits       int    `json:"hits"`
	FirstSeen  int64  `json:"firstSeen"` // unix ms
	LastSeen   int64  `json:"lastSeen"`  // unix ms
	LastFlowID int64  `json:"lastFlowId"`
	Status     int    `json:"status"` // latest status received (0: never answered)
	MIME       string `json:"mime"`
	Title      string `json:"title"`
	RespLen    int    `json:"respLen"`
	Params     bool   `json:"params"`   // seen with a query string or body
	InScope    bool   `json:"inScope"`  // filled in by the caller
	Excluded   bool   `json:"excluded"` // matches an exclude rule; filled in by the caller
}

// Target returns the endpoint as a scope target.
func (e *Endpoint) Target() scope.Target {
	return scope.Target{Scheme: e.Scheme, Host: e.Host, Port: e.Port, Path: e.Path}
}

const endpointCols = `id,scheme,host,port,method,path,hits,first_seen,last_seen,last_flow_id,status,mime,title,resp_len,params`

// Endpoints returns Site Map entries updated after the given flow id
// (0: all of them), oldest update first, at most limit (0: no limit).
// last_flow_id is unique per entry, so it doubles as a paging cursor.
func (s *Store) Endpoints(ctx context.Context, afterFlowID int64, limit int) ([]Endpoint, error) {
	if limit <= 0 {
		limit = -1
	}
	rows, err := s.rdb.QueryContext(ctx, `SELECT `+endpointCols+` FROM endpoints WHERE last_flow_id > ? ORDER BY last_flow_id LIMIT ?`, afterFlowID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Endpoint{}
	for rows.Next() {
		var e Endpoint
		var params int
		if err := rows.Scan(&e.ID, &e.Scheme, &e.Host, &e.Port, &e.Method, &e.Path, &e.Hits, &e.FirstSeen, &e.LastSeen,
			&e.LastFlowID, &e.Status, &e.MIME, &e.Title, &e.RespLen, &params); err != nil {
			return nil, err
		}
		e.Params = params != 0
		out = append(out, e)
	}
	return out, rows.Err()
}

// EndpointFlows returns the captured requests of a Site Map entry, newest first.
func (s *Store) EndpointFlows(ctx context.Context, endpointID int64, limit int) ([]Flow, error) {
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	rows, err := s.rdb.QueryContext(ctx, `SELECT `+summaryCols+` FROM flows WHERE endpoint_id = ? ORDER BY id DESC LIMIT ?`, endpointID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Flow{}
	for rows.Next() {
		var f Flow
		if err := scanSummary(rows, &f); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// DeleteEndpoints removes entries from the Site Map. Their requests stay in
// HTTP History; if the endpoint is visited again it reappears.
func (s *Store) DeleteEndpoints(ctx context.Context, ids []int64) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for len(ids) > 0 {
		n := min(len(ids), 500)
		args := make([]any, n)
		for i, id := range ids[:n] {
			args[i] = id
		}
		// flows.endpoint_id is set to NULL by the foreign key.
		if _, err := tx.Exec(`DELETE FROM endpoints WHERE id IN (`+placeholders(n)+`)`, args...); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return tx.Commit()
}

// ClearSiteMap removes every Site Map entry. HTTP History is not touched.
func (s *Store) ClearSiteMap(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM endpoints`)
	return err
}

// ---- scope rules ----

// ScopeRules returns the saved scope rules in order.
func (s *Store) ScopeRules(ctx context.Context) ([]scope.Rule, error) {
	rows, err := s.rdb.QueryContext(ctx, `SELECT id, mode, type, pattern, enabled FROM scope_rules ORDER BY position, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []scope.Rule{}
	for rows.Next() {
		var r scope.Rule
		var enabled int
		if err := rows.Scan(&r.ID, &r.Mode, &r.Type, &r.Pattern, &enabled); err != nil {
			return nil, err
		}
		r.Enabled = enabled != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// SaveScopeRules replaces all scope rules and returns them with their ids.
func (s *Store) SaveScopeRules(ctx context.Context, rules []scope.Rule) ([]scope.Rule, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM scope_rules`); err != nil {
		return nil, err
	}
	out := make([]scope.Rule, len(rules))
	for i, r := range rules {
		res, err := tx.Exec(`INSERT INTO scope_rules(mode, type, pattern, enabled, position) VALUES(?,?,?,?,?)`,
			r.Mode, r.Type, r.Pattern, boolInt(r.Enabled), i)
		if err != nil {
			return nil, err
		}
		r.ID, _ = res.LastInsertId()
		out[i] = r
	}
	return out, tx.Commit()
}

// Meta returns a value from the key/value table.
func (s *Store) Meta(ctx context.Context, key string) (string, bool) {
	var v string
	err := s.rdb.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	return v, err == nil
}

// SetMeta stores a value in the key/value table.
func (s *Store) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// ---- in_scope(key, scheme, host, port, path) SQL function ----
//
// Scope can contain URL-prefix and regex rules that SQL cannot express, so
// queries call back into Go. The matcher is looked up per store, which keeps
// several open stores (e.g. in tests) independent.

type scopeSlot struct{ m atomic.Pointer[scope.Matcher] }

var (
	scopeKeys atomic.Int64
	scopes    sync.Map // int64 -> *scopeSlot
)

// SetScope sets the matcher used for Filter.ScopeOnly.
func (s *Store) SetScope(m *scope.Matcher) {
	if v, ok := scopes.Load(s.scopeKey); ok {
		v.(*scopeSlot).m.Store(m)
	}
}

func init() {
	sqlite.MustRegisterScalarFunction("in_scope", 5, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		key, _ := args[0].(int64)
		v, ok := scopes.Load(key)
		if !ok {
			return int64(0), nil
		}
		m := v.(*scopeSlot).m.Load()
		if m == nil {
			return int64(0), nil
		}
		t := scope.Target{Scheme: str(args[1]), Host: strings.ToLower(str(args[2])), Path: str(args[4])}
		port, _ := args[3].(int64)
		t.Port = int(port)
		if m.Match(t) {
			return int64(1), nil
		}
		return int64(0), nil
	})
}

func str(v driver.Value) string {
	switch x := v.(type) {
	case string:
		return x
	case []byte:
		return string(x)
	}
	return ""
}

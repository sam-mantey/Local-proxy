// Package store persists HTTP flows in SQLite.
//
// Flow metadata lives in the compact `flows` table; raw messages live in
// `flow_bodies`. Keeping the blobs out of `flows` means listing, filtering,
// sorting and counting tens of thousands of flows never touches body pages.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Flow is one request/response exchange.
type Flow struct {
	ID           int64     `json:"id"`
	Time         time.Time `json:"time"`
	Source       string    `json:"source"` // proxy | repeater | mcp
	Scheme       string    `json:"scheme"`
	Host         string    `json:"host"`
	Port         int       `json:"port"`
	Method       string    `json:"method"`
	Path         string    `json:"path"`
	Status       int       `json:"status"`
	MIME         string    `json:"mime"`
	ReqLen       int       `json:"reqLen"`
	RespLen      int       `json:"respLen"`
	DurationMs   int64     `json:"durationMs"`
	Error        string    `json:"error,omitempty"`
	Edited       bool      `json:"edited"`
	Highlight    string    `json:"highlight"`
	Notes        string    `json:"notes"`
	Ext          string    `json:"ext"`          // file extension of the path, lower-case, no dot
	Title        string    `json:"title"`        // <title> of HTML responses
	IP           string    `json:"ip"`           // remote address the request was sent to
	ListenerPort int       `json:"listenerPort"` // proxy listener that captured it (0: not via proxy)
	EndpointID   int64     `json:"endpointId"`   // site map entry (0: none, e.g. Repeater traffic)
	// ClientProto is the HTTP version on the client side: the connection
	// between the client and LightProxy for proxy traffic ("HTTP/2" when
	// negotiated via ALPN), or the version the request was written in for
	// Repeater/MCP. UpstreamProto is the version LightProxy used towards the
	// server. They differ when LightProxy translated the request (HTTP/2
	// client, HTTP/1.1 upstream). Empty when unknown.
	ClientProto   string `json:"clientProto"`
	UpstreamProto string `json:"upstreamProto"`
	Request       []byte `json:"-"`
	Response      []byte `json:"-"`
	// OrigRequest/OrigResponse hold the message as it was before it was
	// edited while intercepted (nil when it was not edited).
	OrigRequest  []byte `json:"-"`
	OrigResponse []byte `json:"-"`
	Search       string `json:"-"` // extra searchable text (decoded bodies)
}

// URL returns the full URL of the flow.
func (f *Flow) URL() string {
	host := f.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if !((f.Scheme == "http" && f.Port == 80) || (f.Scheme == "https" && f.Port == 443)) {
		host += ":" + strconv.Itoa(f.Port)
	}
	return f.Scheme + "://" + host + f.Path
}

// PathExt returns the lower-case file extension of a request path ("" if none).
func PathExt(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	i := strings.LastIndexByte(p, '.')
	if i <= 0 || i == len(p)-1 {
		return ""
	}
	ext := strings.ToLower(p[i+1:])
	if len(ext) > 10 {
		return ""
	}
	for _, c := range ext {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return ""
		}
	}
	return ext
}

// Store is a SQLite-backed flow store.
type Store struct {
	db       *sql.DB // single writer connection
	rdb      *sql.DB // reader pool (WAL lets readers run concurrently with the writer)
	scopeKey int64   // identifies this store's scope matcher to the in_scope() SQL function
}

// Schema versions (PRAGMA user_version):
//
//	0  empty database, or the v0.1 layout (blobs inside `flows`)
//	2  v0.2 layout; derived columns (ext, title) not yet backfilled
//	3  v0.2 layout, fully populated
//	4  v0.3 layout (site map, scope rules); ext/title not yet backfilled
//	5  v0.3 layout, fully populated
//	6  v0.4 layout (originals of edited traffic); ext/title not yet backfilled
//	7  v0.4 layout, fully populated
//	8  v0.4 layout + client/upstream HTTP versions; ext/title not yet backfilled
//	9  v0.4 layout + client/upstream HTTP versions, fully populated
const (
	versionV2Backfill    = 2
	versionV3Backfill    = 4
	versionV4Backfill    = 6
	versionV4            = 7
	versionNeedsBackfill = 8
	versionCurrent       = 9
)

const schema = `
CREATE TABLE flows(
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  ts            INTEGER NOT NULL,
  source        TEXT NOT NULL DEFAULT 'proxy',
  scheme        TEXT NOT NULL,
  host          TEXT NOT NULL,
  port          INTEGER NOT NULL,
  method        TEXT NOT NULL,
  path          TEXT NOT NULL,
  status        INTEGER NOT NULL DEFAULT 0,
  mime          TEXT NOT NULL DEFAULT '',
  req_len       INTEGER NOT NULL DEFAULT 0,
  resp_len      INTEGER NOT NULL DEFAULT 0,
  duration_ms   INTEGER NOT NULL DEFAULT 0,
  error         TEXT NOT NULL DEFAULT '',
  edited        INTEGER NOT NULL DEFAULT 0,
  highlight     TEXT NOT NULL DEFAULT '',
  notes         TEXT NOT NULL DEFAULT '',
  ext           TEXT NOT NULL DEFAULT '',
  title         TEXT NOT NULL DEFAULT '',
  ip            TEXT NOT NULL DEFAULT '',
  listener_port INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE flow_bodies(
  id       INTEGER PRIMARY KEY REFERENCES flows(id) ON DELETE CASCADE,
  request  BLOB,
  response BLOB,
  search   TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_flows_host ON flows(host);
CREATE INDEX idx_flows_source ON flows(source);
`

// schemaV4 adds the site map, scope rules and a small key/value table.
// Each site map endpoint is one method + URL without query string, so
// repeated visits update a single entry; flows point at their endpoint.
const schemaV4 = `
CREATE TABLE endpoints(
  id           INTEGER PRIMARY KEY AUTOINCREMENT,
  scheme       TEXT NOT NULL,
  host         TEXT NOT NULL,
  port         INTEGER NOT NULL,
  method       TEXT NOT NULL,
  path         TEXT NOT NULL,
  hits         INTEGER NOT NULL DEFAULT 0,
  first_seen   INTEGER NOT NULL DEFAULT 0,
  last_seen    INTEGER NOT NULL DEFAULT 0,
  last_flow_id INTEGER NOT NULL DEFAULT 0,
  status       INTEGER NOT NULL DEFAULT 0,
  mime         TEXT NOT NULL DEFAULT '',
  title        TEXT NOT NULL DEFAULT '',
  resp_len     INTEGER NOT NULL DEFAULT 0,
  params       INTEGER NOT NULL DEFAULT 0,
  UNIQUE(scheme, host, port, method, path)
);
CREATE INDEX idx_endpoints_last ON endpoints(last_flow_id);
ALTER TABLE flows ADD COLUMN endpoint_id INTEGER REFERENCES endpoints(id) ON DELETE SET NULL;
CREATE INDEX idx_flows_endpoint ON flows(endpoint_id);
CREATE TABLE scope_rules(
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  mode     TEXT NOT NULL,
  type     TEXT NOT NULL,
  pattern  TEXT NOT NULL,
  enabled  INTEGER NOT NULL DEFAULT 1,
  position INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE meta(key TEXT PRIMARY KEY, value TEXT NOT NULL);
`

// schemaV5 keeps the original of a message that was edited while
// intercepted. NULL when the message was not edited.
const schemaV5 = `
ALTER TABLE flow_bodies ADD COLUMN orig_request BLOB;
ALTER TABLE flow_bodies ADD COLUMN orig_response BLOB;
`

// schemaV6 records the HTTP version of each side of a flow. Flows captured
// before it were HTTP/1.x end to end: the request line was forwarded as
// received, so its version is both the client's and the upstream one.
var schemaV6 = []string{
	`ALTER TABLE flows ADD COLUMN client_proto TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE flows ADD COLUMN upstream_proto TEXT NOT NULL DEFAULT ''`,
	`UPDATE flows SET client_proto = (
	   SELECT CASE
	     WHEN instr(substr(CAST(b.request AS TEXT), 1, instr(CAST(b.request AS TEXT), char(13)) - 1), ' HTTP/1.1') > 0 THEN 'HTTP/1.1'
	     WHEN instr(substr(CAST(b.request AS TEXT), 1, instr(CAST(b.request AS TEXT), char(13)) - 1), ' HTTP/1.0') > 0 THEN 'HTTP/1.0'
	     ELSE '' END
	   FROM flow_bodies b WHERE b.id = flows.id)
	 WHERE EXISTS (SELECT 1 FROM flow_bodies b WHERE b.id = flows.id)`,
	`UPDATE flows SET upstream_proto = client_proto`,
}

// epPathSQL is the endpoint path of flows.path: the query string removed.
const epPathSQL = `COALESCE(NULLIF(CASE WHEN instr(flows.path, '?') > 0 THEN substr(flows.path, 1, instr(flows.path, '?') - 1) ELSE flows.path END, ''), '/')`

// siteMapBackfill builds the site map from proxy traffic already in history.
var siteMapBackfill = []string{
	`INSERT INTO endpoints(scheme, host, port, method, path, hits, first_seen, last_seen, last_flow_id, params)
	 SELECT scheme, lower(host), port, upper(method), ` + epPathSQL + `, COUNT(*), MIN(ts), MAX(ts), MAX(id),
	        MAX(instr(path, '?') > 0 OR req_len > 0)
	 FROM flows WHERE source = 'proxy'
	 GROUP BY scheme, lower(host), port, upper(method), ` + epPathSQL,
	`UPDATE flows SET endpoint_id = (SELECT e.id FROM endpoints e WHERE e.scheme = flows.scheme AND e.host = lower(flows.host)
	   AND e.port = flows.port AND e.method = upper(flows.method) AND e.path = ` + epPathSQL + `)
	 WHERE source = 'proxy'`,
	refreshEndpointStats,
}

// refreshEndpointStats copies status, MIME type, title and length from each
// endpoint's latest flow that got a response.
const refreshEndpointStats = `UPDATE endpoints SET status = f.status, mime = f.mime, title = f.title, resp_len = f.resp_len
 FROM flows f WHERE f.id = (SELECT MAX(g.id) FROM flows g WHERE g.endpoint_id = endpoints.id AND g.status <> 0)`

// Open opens (creating or upgrading if needed) the database at path.
func Open(path string) (*Store, error) {
	if path == ":memory:" {
		return nil, fmt.Errorf("store: in-memory databases are not supported; use a temp file")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	dsn := path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One writer avoids SQLITE_BUSY; WAL keeps reads fast.
	db.SetMaxOpenConns(1)
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: preparing database: %w", err)
	}
	rdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		db.Close()
		return nil, err
	}
	rdb.SetMaxOpenConns(4)
	s := &Store{db: db, rdb: rdb, scopeKey: scopeKeys.Add(1)}
	scopes.Store(s.scopeKey, &scopeSlot{})
	return s, nil
}

// migrate creates the schema or upgrades an older database. Everything
// happens in one transaction, so a failed or interrupted upgrade leaves the
// old database untouched.
func migrate(db *sql.DB) error {
	var version int
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version >= versionNeedsBackfill {
		return nil
	}
	var legacy int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='flows'`).Scan(&legacy); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Each step brings the schema one layout forward. The ext/title backfill
	// still pending from an older version stays pending.
	pending := version == versionV2Backfill || version == versionV3Backfill || version == versionV4Backfill
	if version < versionV2Backfill {
		if err := migrateV1(tx, legacy > 0); err != nil {
			return err
		}
		pending = pending || legacy > 0
	}
	if version < versionV3Backfill {
		if _, err := tx.Exec(schemaV4); err != nil {
			return err
		}
		for _, q := range siteMapBackfill {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
	}
	if version < versionV4Backfill {
		if _, err := tx.Exec(schemaV5); err != nil {
			return err
		}
	}
	for _, q := range schemaV6 {
		if _, err := tx.Exec(q); err != nil {
			return err
		}
	}
	next := versionCurrent
	if pending {
		next = versionNeedsBackfill
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, next)); err != nil {
		return err
	}
	return tx.Commit()
}

// migrateV1 creates the v0.2 layout, moving v0.1 data into it if present.
func migrateV1(tx *sql.Tx, legacy bool) error {
	if legacy {
		for _, q := range []string{
			`DROP INDEX IF EXISTS idx_flows_host`,
			`DROP INDEX IF EXISTS idx_flows_source`,
			`ALTER TABLE flows RENAME TO flows_v1`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	if legacy {
		const cols = `id,ts,source,scheme,host,port,method,path,status,mime,req_len,resp_len,duration_ms,error,edited,highlight,notes`
		for _, q := range []string{
			`INSERT INTO flows(` + cols + `) SELECT ` + cols + ` FROM flows_v1`,
			`INSERT INTO flow_bodies(id,request,response,search) SELECT id,request,response,search FROM flows_v1`,
			`DROP TABLE flows_v1`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
	}
	return nil
}

// NeedsBackfill reports whether flows from an older version still lack the
// derived columns (extension, page title).
func (s *Store) NeedsBackfill() bool {
	var v int
	_ = s.rdb.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v == versionNeedsBackfill
}

// Backfill computes derived columns for flows written by an older version.
// title is called with each flow's MIME type and raw response.
func (s *Store) Backfill(ctx context.Context, title func(mime string, response []byte) string) error {
	type upd struct {
		id         int64
		ext, title string
	}
	var after int64
	for {
		rows, err := s.rdb.QueryContext(ctx, `SELECT f.id, f.path, f.mime, CASE WHEN f.mime LIKE '%html%' THEN b.response END
			FROM flows f LEFT JOIN flow_bodies b ON b.id = f.id WHERE f.id > ? ORDER BY f.id LIMIT 200`, after)
		if err != nil {
			return err
		}
		var batch []upd
		for rows.Next() {
			var u upd
			var p, mime string
			var resp []byte
			if err := rows.Scan(&u.id, &p, &mime, &resp); err != nil {
				rows.Close()
				return err
			}
			u.ext = PathExt(p)
			if len(resp) > 0 {
				u.title = title(mime, resp)
			}
			batch = append(batch, u)
			after = u.id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, u := range batch {
			if _, err := tx.Exec(`UPDATE flows SET ext=?, title=? WHERE id=?`, u.ext, u.title, u.id); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	// Titles are now known: refresh the site map entries built from these flows.
	if _, err := s.db.ExecContext(ctx, refreshEndpointStats); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, versionCurrent))
	return err
}

// Close closes the database.
func (s *Store) Close() error {
	scopes.Delete(s.scopeKey)
	s.rdb.Close()
	return s.db.Close()
}

// Insert stores a flow and sets its ID.
func (s *Store) Insert(ctx context.Context, f *Flow) error {
	if f.Ext == "" {
		f.Ext = PathExt(f.Path)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO flows
	(ts,source,scheme,host,port,method,path,status,mime,req_len,resp_len,duration_ms,error,edited,highlight,notes,ext,title,ip,listener_port,client_proto,upstream_proto)
	VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.Time.UnixMilli(), f.Source, f.Scheme, f.Host, f.Port, f.Method, f.Path, f.Status, f.MIME,
		f.ReqLen, f.RespLen, f.DurationMs, f.Error, boolInt(f.Edited), f.Highlight, f.Notes,
		f.Ext, f.Title, f.IP, f.ListenerPort, f.ClientProto, f.UpstreamProto)
	if err != nil {
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO flow_bodies(id,request,response,search,orig_request,orig_response) VALUES(?,?,?,?,?,?)`,
		id, f.Request, f.Response, f.Search, f.OrigRequest, f.OrigResponse); err != nil {
		return err
	}
	var endpointID int64
	if f.Source == "proxy" {
		params := strings.Contains(f.Path, "?") || f.ReqLen > 0
		err := tx.QueryRow(`INSERT INTO endpoints(scheme,host,port,method,path,hits,first_seen,last_seen,last_flow_id,status,mime,title,resp_len,params)
			VALUES(?,?,?,?,?,1,?,?,?,?,?,?,?,?)
			ON CONFLICT(scheme,host,port,method,path) DO UPDATE SET
			  hits = hits + 1,
			  last_seen = MAX(last_seen, excluded.last_seen),
			  last_flow_id = excluded.last_flow_id,
			  status   = CASE WHEN excluded.status <> 0 THEN excluded.status   ELSE status   END,
			  mime     = CASE WHEN excluded.status <> 0 THEN excluded.mime     ELSE mime     END,
			  title    = CASE WHEN excluded.status <> 0 THEN excluded.title    ELSE title    END,
			  resp_len = CASE WHEN excluded.status <> 0 THEN excluded.resp_len ELSE resp_len END,
			  params = MAX(params, excluded.params)
			RETURNING id`,
			f.Scheme, strings.ToLower(f.Host), f.Port, strings.ToUpper(f.Method), EndpointPath(f.Path),
			f.Time.UnixMilli(), f.Time.UnixMilli(), id, f.Status, f.MIME, f.Title, f.RespLen, boolInt(params)).Scan(&endpointID)
		if err != nil {
			return fmt.Errorf("updating site map: %w", err)
		}
		if _, err := tx.Exec(`UPDATE flows SET endpoint_id = ? WHERE id = ?`, endpointID, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	f.ID, f.EndpointID = id, endpointID
	return nil
}

// EndpointPath is the site map path of a request target: the query string
// and fragment removed.
func EndpointPath(p string) string {
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if p == "" {
		return "/"
	}
	return p
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

const summaryCols = `flows.id,flows.ts,flows.source,flows.scheme,flows.host,flows.port,flows.method,flows.path,flows.status,flows.mime,` +
	`flows.req_len,flows.resp_len,flows.duration_ms,flows.error,flows.edited,flows.highlight,flows.notes,flows.ext,flows.title,flows.ip,` +
	`flows.listener_port,flows.endpoint_id,flows.client_proto,flows.upstream_proto`

func scanSummary(sc interface{ Scan(...any) error }, f *Flow, extra ...any) error {
	var ts int64
	var edited int
	var endpoint sql.NullInt64
	dest := []any{&f.ID, &ts, &f.Source, &f.Scheme, &f.Host, &f.Port, &f.Method, &f.Path, &f.Status,
		&f.MIME, &f.ReqLen, &f.RespLen, &f.DurationMs, &f.Error, &edited, &f.Highlight, &f.Notes,
		&f.Ext, &f.Title, &f.IP, &f.ListenerPort, &endpoint, &f.ClientProto, &f.UpstreamProto}
	if err := sc.Scan(append(dest, extra...)...); err != nil {
		return err
	}
	f.Time = time.UnixMilli(ts)
	f.Edited = edited != 0
	f.EndpointID = endpoint.Int64
	return nil
}

// Get returns a flow including raw request and response.
func (s *Store) Get(ctx context.Context, id int64) (*Flow, error) {
	row := s.rdb.QueryRowContext(ctx, `SELECT `+summaryCols+`,b.request,b.response,b.orig_request,b.orig_response
		FROM flows LEFT JOIN flow_bodies b ON b.id = flows.id WHERE flows.id=?`, id)
	f := &Flow{}
	err := scanSummary(row, f, &f.Request, &f.Response, &f.OrigRequest, &f.OrigResponse)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("flow %d not found", id)
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

// List returns flow summaries (without raw bodies) matching the filter.
func (s *Store) List(ctx context.Context, fl Filter) ([]Flow, error) {
	where, args, err := fl.where(s.scopeKey)
	if err != nil {
		return nil, err
	}
	q := `SELECT ` + summaryCols + ` FROM flows` + where + fl.orderBy() + ` LIMIT ? OFFSET ?`
	args = append(args, fl.limit(), fl.Offset)
	rows, err := s.rdb.QueryContext(ctx, q, args...)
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

// ListWithCount returns one page of summaries plus the number of flows
// matching the filter (ignoring paging). When a search term is set, both come
// from a single scan, because matching bodies is the expensive part.
func (s *Store) ListWithCount(ctx context.Context, fl Filter) ([]Flow, int, error) {
	if fl.Query == "" || fl.AfterID > 0 || fl.BeforeID > 0 {
		flows, err := s.List(ctx, fl)
		if err != nil {
			return nil, 0, err
		}
		n, err := s.Count(ctx, fl)
		return flows, n, err
	}
	where, args, err := fl.where(s.scopeKey)
	if err != nil {
		return nil, 0, err
	}
	q := `SELECT ` + summaryCols + `, COUNT(*) OVER () FROM flows` + where + fl.orderBy() + ` LIMIT ? OFFSET ?`
	rows, err := s.rdb.QueryContext(ctx, q, append(args, fl.limit(), fl.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Flow{}
	total := 0
	for rows.Next() {
		var f Flow
		if err := scanSummary(rows, &f, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if len(out) == 0 && fl.Offset > 0 {
		total, err = s.Count(ctx, fl) // page past the end: the window had no rows to report on
	}
	return out, total, err
}

// Count returns the number of flows matching the filter (ignoring paging).
func (s *Store) Count(ctx context.Context, fl Filter) (int, error) {
	fl.AfterID, fl.BeforeID = 0, 0
	where, args, err := fl.where(s.scopeKey)
	if err != nil {
		return 0, err
	}
	var n int
	err = s.rdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM flows`+where, args...).Scan(&n)
	return n, err
}

// Annotate sets highlight colour and notes on a flow.
func (s *Store) Annotate(ctx context.Context, id int64, highlight, notes string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE flows SET highlight=?, notes=? WHERE id=?`, highlight, notes, id)
	return err
}

// Delete removes flows by id.
func (s *Store) Delete(ctx context.Context, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	// flow_bodies rows go with them (ON DELETE CASCADE).
	_, err := s.db.ExecContext(ctx, `DELETE FROM flows WHERE id IN (`+ph+`)`, args...)
	return err
}

// Clear deletes all flows and reclaims space.
func (s *Store) Clear(ctx context.Context) error {
	for _, q := range []string{`DELETE FROM flow_bodies`, `DELETE FROM flows`, `VACUUM`} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// Hosts returns distinct hosts with flow counts, most frequent first.
func (s *Store) Hosts(ctx context.Context) ([]HostCount, error) {
	rows, err := s.rdb.QueryContext(ctx, `SELECT host, COUNT(*) c FROM flows GROUP BY host ORDER BY c DESC LIMIT 500`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HostCount{}
	for rows.Next() {
		var h HostCount
		if err := rows.Scan(&h.Host, &h.Count); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// HostCount is a host and its number of flows.
type HostCount struct {
	Host  string `json:"host"`
	Count int    `json:"count"`
}

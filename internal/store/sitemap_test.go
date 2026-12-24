package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"lightproxy/internal/scope"
)

func TestScopeFilter(t *testing.T) {
	s := seed(t)
	m, errs := scope.Compile([]scope.Rule{
		{Mode: scope.Include, Type: scope.TypeHost, Pattern: "*.app.test", Enabled: true},
		{Mode: scope.Exclude, Type: scope.TypePrefix, Pattern: "https://app.test/static", Enabled: true},
	})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	s.SetScope(m)
	if got := ids(t, s, Filter{ScopeOnly: true}); !reflect.DeepEqual(got, []int64{1, 5, 6, 7, 8, 10, 11}) {
		t.Fatalf("in scope: %v", got)
	}
	// Combined with other filters and sorting.
	if got := ids(t, s, Filter{ScopeOnly: true, HideStatus: []int{3, 5}, SortBy: "path"}); !reflect.DeepEqual(got, []int64{1, 11, 10, 5, 6}) {
		t.Fatalf("scope+status+sort: %v", got)
	}
	// Changing the matcher takes effect on the next query.
	m2, _ := scope.Compile([]scope.Rule{{Mode: scope.Include, Type: scope.TypeRegex, Pattern: `^https://cdn\.test/`, Enabled: true}})
	s.SetScope(m2)
	if got := ids(t, s, Filter{ScopeOnly: true}); !reflect.DeepEqual(got, []int64{4}) {
		t.Fatalf("after scope change: %v", got)
	}
	// A second store has its own scope.
	other := seed(t)
	if got := ids(t, other, Filter{ScopeOnly: true}); len(got) != 0 {
		t.Fatalf("scope leaked between stores: %v", got)
	}
}

func insert(t *testing.T, s *Store, source, method, path string, status int) *Flow {
	t.Helper()
	f := &Flow{Time: time.Now(), Source: source, Scheme: "https", Host: "Shop.Test", Port: 443, Method: method, Path: path,
		Status: status, MIME: "text/html", RespLen: 10, Title: fmt.Sprintf("t%d", status), Request: []byte(method + " " + path + " HTTP/1.1\r\n\r\n")}
	if err := s.Insert(ctx, f); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestSiteMap(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	a := insert(t, s, "proxy", "GET", "/users", 200)
	b := insert(t, s, "proxy", "get", "/users?id=1", 200) // same endpoint: method case and query ignored
	c := insert(t, s, "proxy", "GET", "/users?id=2", 0)   // no response: must not clobber status/title
	insert(t, s, "proxy", "POST", "/users", 201)
	insert(t, s, "repeater", "GET", "/repeater-only", 200) // not proxy traffic
	insert(t, s, "proxy", "GET", "/", 302)
	if a.EndpointID == 0 || a.EndpointID != b.EndpointID || b.EndpointID != c.EndpointID {
		t.Fatalf("endpoint ids %d %d %d", a.EndpointID, b.EndpointID, c.EndpointID)
	}
	eps, err := s.Endpoints(ctx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(eps) != 3 {
		t.Fatalf("want 3 endpoints, got %+v", eps)
	}
	var users *Endpoint
	for i := range eps {
		if eps[i].Method == "GET" && eps[i].Path == "/users" {
			users = &eps[i]
		}
	}
	if users == nil || users.Host != "shop.test" || users.Hits != 3 || users.Status != 200 || users.Title != "t200" ||
		!users.Params || users.LastFlowID != c.ID {
		t.Fatalf("GET /users endpoint: %+v", users)
	}
	flows, err := s.EndpointFlows(ctx, users.ID, 0)
	if err != nil || len(flows) != 3 || flows[0].ID != c.ID || flows[0].EndpointID != users.ID {
		t.Fatalf("endpoint flows: %v %+v", err, flows)
	}
	// Incremental fetch returns only entries touched after a flow id.
	d := insert(t, s, "proxy", "GET", "/users?id=3", 200)
	since, _ := s.Endpoints(ctx, c.ID, 0)
	if len(since) != 3 || since[len(since)-1].ID != users.ID || since[len(since)-1].LastFlowID != d.ID {
		t.Fatalf("incremental: %+v", since)
	}
	// Removing from the Site Map keeps the requests in history.
	before, _ := s.Count(ctx, Filter{})
	if err := s.DeleteEndpoints(ctx, []int64{users.ID}); err != nil {
		t.Fatal(err)
	}
	after, _ := s.Count(ctx, Filter{})
	f, _ := s.Get(ctx, a.ID)
	if before != after || f.EndpointID != 0 {
		t.Fatalf("history changed: %d -> %d, endpoint %d", before, after, f.EndpointID)
	}
	if eps, _ := s.Endpoints(ctx, 0, 0); len(eps) != 2 {
		t.Fatalf("after delete: %+v", eps)
	}
	// Visiting it again brings it back as a fresh entry.
	e := insert(t, s, "proxy", "GET", "/users", 200)
	if e.EndpointID == 0 || e.EndpointID == users.ID {
		t.Fatalf("revisit endpoint %d", e.EndpointID)
	}
	// Clearing history leaves the Site Map.
	if err := s.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if eps, _ := s.Endpoints(ctx, 0, 0); len(eps) != 3 {
		t.Fatalf("site map after history clear: %d", len(eps))
	}
	if err := s.ClearSiteMap(ctx); err != nil {
		t.Fatal(err)
	}
	if eps, _ := s.Endpoints(ctx, 0, 0); len(eps) != 0 {
		t.Fatal("site map not cleared")
	}
}

func TestScopeRulesPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rules := []scope.Rule{
		{Mode: scope.Include, Type: scope.TypeHost, Pattern: "*.example.com", Enabled: true},
		{Mode: scope.Exclude, Type: scope.TypeRegex, Pattern: `logout`, Enabled: false},
	}
	saved, err := s.SaveScopeRules(ctx, rules)
	if err != nil || saved[0].ID == 0 || saved[1].ID == 0 {
		t.Fatalf("save: %v %+v", err, saved)
	}
	s.SetMeta(ctx, "k", "v1")
	s.SetMeta(ctx, "k", "v2")
	s.Close()
	s, _ = Open(path)
	defer s.Close()
	got, err := s.ScopeRules(ctx)
	if err != nil || !reflect.DeepEqual(got, saved) {
		t.Fatalf("reload: %v\n%+v\n%+v", err, got, saved)
	}
	if v, ok := s.Meta(ctx, "k"); !ok || v != "v2" {
		t.Fatalf("meta %q %v", v, ok)
	}
	if _, ok := s.Meta(ctx, "missing"); ok {
		t.Fatal("missing meta found")
	}
}

// A database written by v0.2 (schema version 3) gains a Site Map built from
// its proxy history, without needing the title backfill.
func TestUpgradeFromV02(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema + `PRAGMA user_version = 3;`); err != nil {
		t.Fatal(err)
	}
	add := func(source, method, path string, status int, title string) {
		res, err := db.Exec(`INSERT INTO flows(ts,source,scheme,host,port,method,path,status,mime,title,req_len) VALUES(?,?,?,?,?,?,?,?,?,?,0)`,
			time.Now().UnixMilli(), source, "https", "App.Test", 443, method, path, status, "text/html", title)
		if err != nil {
			t.Fatal(err)
		}
		id, _ := res.LastInsertId()
		db.Exec(`INSERT INTO flow_bodies(id, request) VALUES(?, ?)`, id, []byte("x"))
	}
	add("proxy", "GET", "/a?x=1", 200, "First")
	add("proxy", "GET", "/a?x=2", 200, "Latest")
	add("proxy", "GET", "/a?x=3", 0, "")
	add("proxy", "POST", "/a", 500, "")
	add("repeater", "GET", "/b", 200, "")
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if s.NeedsBackfill() {
		t.Fatal("v0.2 data should not need a backfill")
	}
	eps, err := s.Endpoints(ctx, 0, 0)
	if err != nil || len(eps) != 2 {
		t.Fatalf("endpoints: %v %+v", err, eps)
	}
	g := eps[0]
	if g.Method != "GET" {
		g = eps[1]
	}
	if g.Host != "app.test" || g.Path != "/a" || g.Hits != 3 || g.Status != 200 || g.Title != "Latest" || !g.Params || g.LastFlowID != 3 {
		t.Fatalf("GET /a: %+v", g)
	}
	if fl, _ := s.EndpointFlows(ctx, g.ID, 0); len(fl) != 3 {
		t.Fatalf("flows linked: %d", len(fl))
	}
	if f, _ := s.Get(ctx, 5); f.EndpointID != 0 {
		t.Fatal("repeater flow linked to the site map")
	}
	// New traffic lands on the migrated entry.
	f := &Flow{Time: time.Now(), Source: "proxy", Scheme: "https", Host: "app.test", Port: 443, Method: "GET", Path: "/a", Status: 200}
	if err := s.Insert(ctx, f); err != nil || f.EndpointID != g.ID {
		t.Fatalf("insert after upgrade: %v endpoint %d want %d", err, f.EndpointID, g.ID)
	}
}

func TestOriginalsRoundTrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	f := &Flow{Time: time.Now(), Source: "proxy", Scheme: "https", Host: "a.test", Port: 443, Method: "GET", Path: "/edited",
		Request: []byte("GET /edited HTTP/1.1\r\n\r\n"), OrigRequest: []byte("GET /original HTTP/1.1\r\n\r\n"), Edited: true}
	if err := s.Insert(ctx, f); err != nil {
		t.Fatal(err)
	}
	g, err := s.Get(ctx, f.ID)
	if err != nil || string(g.OrigRequest) != string(f.OrigRequest) || g.OrigResponse != nil || string(g.Request) != string(f.Request) {
		t.Fatalf("round trip: %v %+v", err, g)
	}
}

// A v0.3 database (schema 5, or 4 with the title backfill still pending)
// gains the originals columns and keeps everything else.
func TestUpgradeFromV03(t *testing.T) {
	for _, pending := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "h.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		v := 5
		if pending {
			v = 4
		}
		if _, err := db.Exec(schema + schemaV4 + fmt.Sprintf("PRAGMA user_version = %d;", v)); err != nil {
			t.Fatal(err)
		}
		db.Exec(`INSERT INTO scope_rules(mode,type,pattern,enabled,position) VALUES('include','host','keep.test',1,0)`)
		db.Exec(`INSERT INTO flows(ts,source,scheme,host,port,method,path,status) VALUES(1,'proxy','https','keep.test',443,'GET','/x',200)`)
		db.Exec(`INSERT INTO flow_bodies(id,request) VALUES(1,?)`, []byte("GET /x HTTP/1.1\r\n\r\n"))
		db.Close()

		s, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if s.NeedsBackfill() != pending {
			t.Fatalf("pending=%v: NeedsBackfill=%v", pending, s.NeedsBackfill())
		}
		f, err := s.Get(ctx, 1)
		if err != nil || f.Host != "keep.test" || string(f.Request) != "GET /x HTTP/1.1\r\n\r\n" || f.OrigRequest != nil {
			t.Fatalf("flow after upgrade: %v %+v", err, f)
		}
		rules, _ := s.ScopeRules(ctx)
		if len(rules) != 1 || rules[0].Pattern != "keep.test" {
			t.Fatalf("scope after upgrade: %+v", rules)
		}
		s.Close()
	}
}

// A v0.4 database gains the protocol columns; existing flows get the version
// from their request line (they were HTTP/1.x on both sides).
func TestUpgradeFromV04RecordsProtocols(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(schema + schemaV4 + schemaV5 + fmt.Sprintf("PRAGMA user_version = %d;", versionV4)); err != nil {
		t.Fatal(err)
	}
	for i, req := range []string{"GET /a HTTP/1.1\r\nHost: x\r\n\r\n", "GET /b HTTP/1.0\r\n\r\n", "garbage"} {
		db.Exec(`INSERT INTO flows(ts,source,scheme,host,port,method,path,status) VALUES(1,'proxy','http','x',80,'GET','/',200)`)
		db.Exec(`INSERT INTO flow_bodies(id,request) VALUES(?,?)`, i+1, []byte(req))
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for id, want := range map[int64]string{1: "HTTP/1.1", 2: "HTTP/1.0", 3: ""} {
		f, err := s.Get(ctx, id)
		if err != nil || f.ClientProto != want || f.UpstreamProto != want {
			t.Fatalf("flow %d: %v client=%q upstream=%q, want %q", id, err, f.ClientProto, f.UpstreamProto, want)
		}
	}
	f := &Flow{Time: time.Now(), Source: "proxy", Scheme: "https", Host: "y", Port: 443, Method: "GET", Path: "/", ClientProto: "HTTP/2", UpstreamProto: "HTTP/1.1"}
	if err := s.Insert(ctx, f); err != nil {
		t.Fatal(err)
	}
	got, _ := s.Get(ctx, f.ID)
	if got.ClientProto != "HTTP/2" || got.UpstreamProto != "HTTP/1.1" {
		t.Fatalf("round trip: %q %q", got.ClientProto, got.UpstreamProto)
	}
}

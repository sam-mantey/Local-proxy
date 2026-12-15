package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

var ctx = context.Background()

type row struct {
	host, method, path, mime, body string
	status                         int
	reqLen                         int
	notes, highlight               string
	listener                       int
}

func seed(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "h.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	rows := []row{
		{"app.test", "GET", "/", "text/html", "<title>Home</title> Welcome", 200, 0, "", "", 8080},               // 1
		{"app.test", "GET", "/static/app.js", "application/javascript", "var Token=1", 200, 0, "", "", 8080},     // 2
		{"app.test", "GET", "/static/site.css", "text/css", "body{}", 200, 0, "", "", 8080},                      // 3
		{"cdn.test", "GET", "/logo.png", "image/png", "\x89PNG", 200, 0, "", "", 8080},                           // 4
		{"api.app.test", "POST", "/login", "application/json", `{"token":"abc"}`, 200, 20, "check", "red", 8080}, // 5
		{"api.app.test", "GET", "/users?id=7", "application/json", `{"error":"nope"}`, 403, 0, "", "", 9090},     // 6
		{"app.test", "GET", "/old", "", "", 302, 0, "", "", 8080},                                                // 7
		{"app.test", "GET", "/boom.php", "text/plain", "Fatal error", 500, 0, "", "yellow", 8080},                // 8
		{"dead.test", "GET", "/timeout", "", "", 0, 0, "", "", 8080},                                             // 9: no response
		{"app.test", "GET", "/feed.xml", "application/xml", "<rss/>", 200, 0, "", "", 0},                         // 10: repeater
		{"app.test", "GET", "/dl.bin", "application/octet-stream", "\x00\x01", 200, 0, "", "", 8080},             // 11
	}
	for i, r := range rows {
		f := &Flow{
			Time: time.UnixMilli(int64(1000 * (len(rows) - i))), Source: "proxy", Scheme: "https", Host: r.host, Port: 443,
			Method: r.method, Path: r.path, Status: r.status, MIME: r.mime, ReqLen: r.reqLen, RespLen: len(r.body),
			Notes: r.notes, Highlight: r.highlight, ListenerPort: r.listener,
			Request: []byte(r.method + " " + r.path + " HTTP/1.1\r\nHost: " + r.host + "\r\n\r\n"),
		}
		if i == 0 {
			f.Title = "Home"
		}
		if r.status != 0 {
			f.Response = []byte(fmt.Sprintf("HTTP/1.1 %d X\r\n\r\n%s", r.status, r.body))
		}
		if err := s.Insert(ctx, f); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func ids(t *testing.T, s *Store, fl Filter) []int64 {
	t.Helper()
	fl.Ascending = fl.SortBy == ""
	flows, err := s.List(ctx, fl)
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.Count(ctx, fl)
	if err != nil || n != len(flows) {
		t.Fatalf("count %d != %d rows (err %v)", n, len(flows), err)
	}
	out := []int64{}
	for _, f := range flows {
		out = append(out, f.ID)
	}
	// The single-pass variant must agree, including on a page past the end.
	fl.Limit = 4
	page, total, err := s.ListWithCount(ctx, fl)
	if err != nil || total != n || len(page) != min(4, n) {
		t.Fatalf("ListWithCount: %d rows, total %d, want total %d (err %v)", len(page), total, n, err)
	}
	fl.Offset = 100
	if page, total, err = s.ListWithCount(ctx, fl); err != nil || total != n || len(page) != 0 {
		t.Fatalf("ListWithCount past end: %d rows, total %d, want %d (err %v)", len(page), total, n, err)
	}
	return out
}

func TestFilters(t *testing.T) {
	s := seed(t)
	cases := []struct {
		name string
		fl   Filter
		want []int64
	}{
		{"none", Filter{}, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}},
		{"hide no response", Filter{HideNoResponse: true}, []int64{1, 2, 3, 4, 5, 6, 7, 8, 10, 11}},
		{"params only", Filter{ParamsOnly: true}, []int64{5, 6}},
		{"hosts", Filter{Hosts: []string{"*.app.test"}}, []int64{1, 2, 3, 5, 6, 7, 8, 10, 11}},
		{"scope undefined", Filter{ScopeOnly: true}, []int64{}},
		// Uncategorised flows (no response, bodiless redirect) survive the MIME filter.
		{"hide css+image", Filter{HideMIME: []string{"css", "image"}}, []int64{1, 2, 5, 6, 7, 8, 9, 10, 11}},
		{"only html", Filter{HideMIME: []string{"image", "script", "css", "xml", "flash", "text", "binary"}}, []int64{1, 7, 9}},
		{"script includes json", Filter{HideMIME: []string{"script"}}, []int64{1, 3, 4, 7, 8, 9, 10, 11}},
		{"hide 2xx", Filter{HideStatus: []int{2}}, []int64{6, 7, 8, 9}},
		{"hide 3xx 4xx 5xx", Filter{HideStatus: []int{3, 4, 5}}, []int64{1, 2, 3, 4, 5, 9, 10, 11}},
		{"hide everything", Filter{HideNoResponse: true, HideStatus: []int{2, 3, 4, 5}, HideMIME: MIMECategories}, []int64{}},
		{"search ci", Filter{Query: "TOKEN"}, []int64{2, 5}},
		{"search cs", Filter{Query: "Token", CaseSensitive: true}, []int64{2}},
		{"search host", Filter{Query: "cdn.test"}, []int64{4}},
		{"search title", Filter{Query: "home"}, []int64{1}},
		{"search negative", Filter{Query: "app.test", Negative: true}, []int64{4, 9}},
		{"regex", Filter{Query: `"(token|error)":"\w+"`, Regex: true}, []int64{5, 6}},
		{"regex ci", Filter{Query: `^get /static/`, Regex: true}, []int64{2, 3}},
		{"regex cs", Filter{Query: `^get /static/`, Regex: true, CaseSensitive: true}, []int64{}},
		{"regex negative", Filter{Query: `\.(js|css|png)\b`, Regex: true, Negative: true}, []int64{1, 5, 6, 7, 8, 9, 10, 11}},
		{"show ext", Filter{ShowExt: []string{"js", " .CSS "}}, []int64{2, 3}},
		{"hide ext", Filter{HideExt: []string{"js", "css", "png"}}, []int64{1, 5, 6, 7, 8, 9, 10, 11}},
		{"notes", Filter{NotesOnly: true}, []int64{5}},
		{"highlighted", Filter{HighlightedOnly: true}, []int64{5, 8}},
		{"listener", Filter{ListenerPort: 9090}, []int64{6}},
		{"combined", Filter{Hosts: []string{"*.app.test"}, HideNoResponse: true, HideMIME: []string{"css", "image", "binary"},
			HideStatus: []int{3, 5}, HideExt: []string{"js"}, Query: "static", Negative: true}, []int64{1, 5, 6, 10}},
		{"combined 2", Filter{ParamsOnly: true, HideStatus: []int{4}, Query: `tok`, HighlightedOnly: true, ListenerPort: 8080}, []int64{5}},
	}
	for _, c := range cases {
		if got := ids(t, s, c.fl); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if _, err := s.List(ctx, Filter{Query: "(", Regex: true}); err == nil {
		t.Error("invalid regex accepted")
	}
	// Filtering never removes anything.
	if n, _ := s.Count(ctx, Filter{}); n != 11 {
		t.Errorf("flows lost: %d", n)
	}
}

func TestSort(t *testing.T) {
	s := seed(t)
	cases := []struct {
		by   string
		desc bool
		want []int64
	}{
		{"", false, []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}}, // capture order
		{"id", true, []int64{11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}},
		// status: missing (0) last in both directions; ties newest first
		{"status", true, []int64{8, 6, 7, 11, 10, 5, 4, 3, 2, 1, 9}},
		{"status", false, []int64{11, 10, 5, 4, 3, 2, 1, 7, 6, 8, 9}},
		// text: case-insensitive, empty last in both directions
		{"ext", false, []int64{11, 3, 2, 8, 4, 10, 9, 7, 6, 5, 1}},
		{"ext", true, []int64{10, 4, 8, 2, 3, 11, 9, 7, 6, 5, 1}},
		{"title", true, []int64{1, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2}},
		{"time", false, []int64{11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1}}, // seeded with descending timestamps
		{"length", true, []int64{1, 6, 5, 8, 2, 10, 3, 4, 11, 9, 7}},
	}
	for _, c := range cases {
		got := ids(t, s, Filter{SortBy: c.by, SortDesc: c.desc})
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("sort %q desc=%v: got %v, want %v", c.by, c.desc, got, c.want)
		}
	}
	for k := range SortKeys {
		for _, d := range []bool{false, true} {
			if got := ids(t, s, Filter{SortBy: k, SortDesc: d}); len(got) != 11 {
				t.Errorf("sort %q lost rows: %v", k, got)
			}
		}
	}
}

const legacySchema = `
CREATE TABLE flows(
  id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER NOT NULL, source TEXT NOT NULL DEFAULT 'proxy',
  scheme TEXT NOT NULL, host TEXT NOT NULL, port INTEGER NOT NULL, method TEXT NOT NULL, path TEXT NOT NULL,
  status INTEGER NOT NULL DEFAULT 0, mime TEXT NOT NULL DEFAULT '', req_len INTEGER NOT NULL DEFAULT 0,
  resp_len INTEGER NOT NULL DEFAULT 0, duration_ms INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '',
  edited INTEGER NOT NULL DEFAULT 0, highlight TEXT NOT NULL DEFAULT '', notes TEXT NOT NULL DEFAULT '',
  request BLOB, response BLOB, search TEXT NOT NULL DEFAULT '');
CREATE INDEX idx_flows_host ON flows(host);
CREATE INDEX idx_flows_source ON flows(source);`

func TestUpgradeFromV01(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacySchema); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		_, err := db.Exec(`INSERT INTO flows(ts,scheme,host,port,method,path,status,mime,resp_len,highlight,notes,request,response,search)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, i*1000, "https", "old.test", 443, "GET", fmt.Sprintf("/p%d.php?x=1", i), 200, "text/html", 30,
			"blue", "kept", []byte("GET /p HTTP/1.1\r\n\r\n"), []byte(fmt.Sprintf("HTTP/1.1 200 OK\r\n\r\n<title>Page %d</title>", i)), "decoded needle")
		if err != nil {
			t.Fatal(err)
		}
	}
	db.Exec(`DELETE FROM flows WHERE id = 2`)
	db.Close()

	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if !s.NeedsBackfill() {
		t.Fatal("expected backfill to be pending")
	}
	if err := s.Backfill(ctx, func(mime string, resp []byte) string { return "T:" + string(resp[len(resp)-14:]) }); err != nil {
		t.Fatal(err)
	}
	if s.NeedsBackfill() {
		t.Fatal("backfill still pending")
	}
	f, err := s.Get(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if f.Notes != "kept" || f.Highlight != "blue" || f.Ext != "php" || f.Title != "T:Page 3</title>" ||
		string(f.Request) != "GET /p HTTP/1.1\r\n\r\n" || len(f.Response) == 0 {
		t.Fatalf("upgraded flow wrong: %+v", f)
	}
	// The site map was built from the old proxy history, and the title
	// backfill reached it.
	eps, err := s.Endpoints(ctx, 0, 0)
	if err != nil || len(eps) != 2 || eps[1].Path != "/p3.php" || eps[1].Title != "T:Page 3</title>" || !eps[1].Params || eps[1].Hits != 1 {
		t.Fatalf("site map after upgrade: %v %+v", err, eps)
	}
	if got := ids(t, s, Filter{Query: "needle"}); !reflect.DeepEqual(got, []int64{1, 3}) {
		t.Fatalf("search after upgrade: %v", got)
	}
	nf := &Flow{Time: time.Now(), Scheme: "http", Host: "new.test", Port: 80, Method: "GET", Path: "/"}
	if err := s.Insert(ctx, nf); err != nil || nf.ID != 4 {
		t.Fatalf("insert after upgrade: id=%d err=%v", nf.ID, err)
	}
	if err := s.Delete(ctx, []int64{1}); err != nil {
		t.Fatal(err)
	}
	var orphans int
	s.rdb.QueryRow(`SELECT COUNT(*) FROM flow_bodies WHERE id NOT IN (SELECT id FROM flows)`).Scan(&orphans)
	if orphans != 0 {
		t.Fatalf("%d orphaned bodies after delete", orphans)
	}
	s.Close()
	// Re-opening an upgraded database is a no-op.
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if n, _ := s2.Count(ctx, Filter{}); n != 2 || s2.NeedsBackfill() {
		t.Fatalf("reopen: %d flows", n)
	}
}

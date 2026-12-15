package store

import (
	"os"
	"testing"
	"time"
)

// TestPerfOnRealDB times typical History queries against a real database.
// Run with LIGHTPROXY_PERF_DB=/path/to/history.db; skipped otherwise.
func TestPerfOnRealDB(t *testing.T) {
	path := os.Getenv("LIGHTPROXY_PERF_DB")
	if path == "" {
		t.Skip("LIGHTPROXY_PERF_DB not set")
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	all, _ := s.Count(ctx, Filter{})
	t.Logf("%d flows", all)
	cases := []struct {
		name string
		fl   Filter
	}{
		{"capture order, first page", Filter{Limit: 1000}},
		{"sort by host", Filter{Limit: 1000, SortBy: "host", SortDesc: true}},
		{"sort by title", Filter{Limit: 1000, SortBy: "title"}},
		{"sort by length", Filter{Limit: 1000, SortBy: "length", SortDesc: true}},
		{"sort by time, deep page", Filter{Limit: 1000, Offset: 15000, SortBy: "time"}},
		{"mime+status+ext filters", Filter{Limit: 1000, HideMIME: []string{"css", "image", "binary"}, HideStatus: []int{4, 5}, HideExt: []string{"js", "php"}, HideNoResponse: true}},
		{"params only + scope", Filter{Limit: 1000, ParamsOnly: true, Hosts: []string{"localhost"}}},
		{"plain search", Filter{Limit: 1000, Query: "api/items"}},
		{"case-sensitive search", Filter{Limit: 1000, Query: "Needle-CaseSensitive", CaseSensitive: true}},
		{"regex search", Filter{Limit: 1000, Query: `sk_live_\d+7\b`, Regex: true}},
		{"negative regex + sort", Filter{Limit: 1000, Query: `\.(js|css|png)\b`, Regex: true, Negative: true, SortBy: "status", SortDesc: true}},
		{"everything combined", Filter{Limit: 1000, Query: "user", HideMIME: []string{"image"}, HideStatus: []int{5}, HideExt: []string{"css"}, ParamsOnly: true, ListenerPort: 28080, SortBy: "path"}},
	}
	for _, c := range cases {
		t0 := time.Now()
		rows, n, err := s.ListWithCount(ctx, c.fl)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%-28s %4d rows of %5d matching in %6.1f ms", c.name, len(rows), n, float64(time.Since(t0).Microseconds())/1000)
	}
}

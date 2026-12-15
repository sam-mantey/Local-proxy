package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lightproxy/internal/core"
)

func setup(t *testing.T) (*core.Engine, *mcp.ClientSession, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	e, err := core.New(core.Options{ConfigDir: dir + "/c", DataDir: dir + "/d", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Set-Cookie", "sid=1; Path=/")
		fmt.Fprintf(w, "<p>hello %s</p>", r.URL.Query().Get("name"))
	}))
	t.Cleanup(origin.Close)

	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := NewServer(e).Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return e, cs, origin
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	text := res.Content[0].(*mcp.TextContent).Text
	if res.IsError {
		t.Fatalf("%s returned error: %s", name, text)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return map[string]any{"text": text}
	}
	return out
}

func TestMCPWorkflow(t *testing.T) {
	_, cs, origin := setup(t)
	u, _ := url.Parse(origin.URL)
	host, port, _ := net.SplitHostPort(u.Host)

	tools, err := cs.ListTools(context.Background(), nil)
	if err != nil || len(tools.Tools) < 16 {
		t.Fatalf("tools: %v %d", err, len(tools.Tools))
	}

	raw := "GET /?name=<b>x</b> HTTP/1.1\nHost: " + u.Host + "\n\n"
	var p int
	fmt.Sscan(port, &p)
	r := call(t, cs, "send_request", map[string]any{"raw": raw, "host": host, "port": p})
	if r["status"].(float64) != 200 || !strings.Contains(r["response"].(string), "hello <b>x</b>") {
		t.Fatalf("send: %v", r)
	}
	id := r["flowId"].(float64)

	h := call(t, cs, "list_history", map[string]any{"query": "hello"})
	if h["total"].(float64) != 1 {
		t.Fatalf("history: %v", h)
	}
	g := call(t, cs, "get_flow", map[string]any{"id": id})
	if !strings.Contains(g["request"].(string), "GET /?name=") {
		t.Fatalf("get_flow: %v", g)
	}
	a := call(t, cs, "analyze_flow", map[string]any{"id": id})
	b, _ := json.Marshal(a)
	if !strings.Contains(string(b), "Reflected parameter: name") || !strings.Contains(string(b), "Cookie flags missing") {
		t.Fatalf("analyze: %s", b)
	}
	rp := call(t, cs, "replay_flow", map[string]any{"id": id, "path": "/?name=changed"})
	id2 := rp["flowId"].(float64)
	cmp := call(t, cs, "compare_flows", map[string]any{"a": id, "b": id2})
	if cmp["bodyIdentical"].(bool) || !strings.Contains(cmp["bodyDiff"].(string), "+<p>hello changed</p>") {
		t.Fatalf("compare: %v", cmp)
	}
	f := call(t, cs, "find_in_flows", map[string]any{"pattern": "hello \\w+"})
	if len(f["matches"].([]any)) == 0 {
		t.Fatalf("find: %v", f)
	}
	call(t, cs, "annotate_flow", map[string]any{"id": id, "highlight": "red", "notes": "xss?"})
	// Repeater/MCP traffic is not in the Site Map, so it starts empty.
	if sm := call(t, cs, "get_site_map", nil); sm["endpoints"].(float64) != 0 {
		t.Fatalf("site map from non-proxy traffic: %v", sm)
	}
	if h := call(t, cs, "list_history", map[string]any{"in_scope_only": true}); h["total"].(float64) != 0 {
		t.Fatalf("in-scope history without scope: %v", h)
	}
	call(t, cs, "proxy_status", nil)
}

func TestHTTPGuard(t *testing.T) {
	h := guard("secret", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	cases := []struct {
		origin, auth string
		want         int
	}{
		{"", "Bearer secret", 204},
		{"", "", 401},
		{"https://evil.example", "Bearer secret", 403},
		{"http://localhost:3000", "Bearer secret", 204},
	}
	for _, c := range cases {
		req := httptest.NewRequest("POST", "/mcp", nil)
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != c.want {
			t.Fatalf("%+v: got %d", c, w.Code)
		}
	}
}

func TestManagerServesHTTP(t *testing.T) {
	dir := t.TempDir()
	e, err := core.New(core.Options{ConfigDir: dir + "/c", DataDir: dir + "/d", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	s := e.Settings()
	s.MCPAddr = "127.0.0.1:0"
	e.UpdateSettings(s)
	m := NewManager(e, slog.New(slog.NewTextHandler(io.Discard, nil)))
	m.Start()
	defer m.Stop()
	var endpoint string
	for i := 0; i < 50 && endpoint == ""; i++ {
		endpoint = e.Status().MCPURL
		time.Sleep(10 * time.Millisecond)
	}
	ctx := context.Background()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t"}, nil).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: endpoint}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "proxy_status"})
	if err != nil || res.IsError {
		t.Fatalf("%v %+v", err, res)
	}
}

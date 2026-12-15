package mcpserver

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lightproxy/internal/core"
)

// Manager runs the Streamable HTTP MCP endpoint and restarts it when the
// relevant settings change.
type Manager struct {
	e   *core.Engine
	log *slog.Logger
	srv *mcp.Server

	mu      sync.Mutex
	httpSrv *http.Server
	cur     struct {
		enabled bool
		addr    string
		token   string
	}
	unsub func()
}

// NewManager creates a manager. Call Start to apply current settings.
func NewManager(e *core.Engine, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	return &Manager{e: e, log: log, srv: NewServer(e)}
}

// Start applies settings now and on every settings change.
func (m *Manager) Start() {
	m.apply(m.e.Settings())
	m.unsub = m.e.Bus.Subscribe(func(ev core.Event) {
		if ev.Type == core.EventSettings {
			if s, ok := ev.Data.(core.Settings); ok {
				go m.apply(s)
			}
		}
	})
}

// Stop shuts the HTTP endpoint down.
func (m *Manager) Stop() {
	if m.unsub != nil {
		m.unsub()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

func (m *Manager) stopLocked() {
	if m.httpSrv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = m.httpSrv.Shutdown(ctx)
		cancel()
		m.httpSrv = nil
	}
}

func (m *Manager) apply(s core.Settings) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cur.enabled == s.MCPEnabled && m.cur.addr == s.MCPAddr && m.cur.token == s.MCPToken && (m.httpSrv != nil) == s.MCPEnabled {
		return
	}
	m.stopLocked()
	m.cur.enabled, m.cur.addr, m.cur.token = s.MCPEnabled, s.MCPAddr, s.MCPToken
	if !s.MCPEnabled {
		m.e.SetMCPStatus(false, "", "")
		return
	}
	ln, err := net.Listen("tcp", s.MCPAddr)
	if err != nil {
		m.log.Error("mcp: listen", "err", err)
		m.e.SetMCPStatus(false, "", err.Error())
		return
	}
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return m.srv }, nil)
	mux := http.NewServeMux()
	mux.Handle("/mcp", guard(s.MCPToken, h))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("LightProxy MCP server. Endpoint: /mcp (Streamable HTTP)\n"))
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	m.httpSrv = srv
	url := "http://" + ln.Addr().String() + "/mcp"
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			m.log.Error("mcp: serve", "err", err)
			m.e.SetMCPStatus(false, "", err.Error())
		}
	}()
	m.log.Info("mcp listening", "url", url)
	m.e.SetMCPStatus(true, url, "")
}

// guard rejects browser cross-origin requests and enforces the optional token.
func guard(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" {
			u, err := url.Parse(o)
			if err != nil || !isLoopbackHost(u.Hostname()) {
				http.Error(w, "cross-origin requests are not allowed", http.StatusForbidden)
				return
			}
		}
		if token != "" {
			got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="lightproxy"`)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

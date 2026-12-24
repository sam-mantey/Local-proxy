package core

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// Settings are persisted to settings.json in the config directory.
type Settings struct {
	ProxyAddr string `json:"proxyAddr"`

	InterceptRequests  bool     `json:"interceptRequests"`
	InterceptResponses bool     `json:"interceptResponses"`
	InterceptScopeOnly bool     `json:"interceptScopeOnly"`
	InterceptSkipExt   []string `json:"interceptSkipExt"` // file extensions never intercepted
	// Scope is the v0.2 host list. It is imported into the scope rules (Target
	// → Scope) once and then left empty; it is only read for that import.
	Scope       []string `json:"scope,omitempty"`
	Passthrough []string `json:"passthrough"` // hosts whose TLS is tunnelled untouched

	UpstreamProxy  string `json:"upstreamProxy"`
	TimeoutSec     int    `json:"timeoutSec"`
	MaxBodyMB      int    `json:"maxBodyMB"`
	RecordRepeater bool   `json:"recordRepeater"`
	// HTTP2 offers HTTP/2 to clients (ALPN "h2"). When off, clients are
	// held to HTTP/1.1, as LightProxy did before it supported HTTP/2.
	HTTP2 bool `json:"http2"`

	// StartupConfigFiles are configuration files (see config.go) loaded, in
	// order, every time LightProxy starts.
	StartupConfigFiles []string `json:"startupConfigFiles,omitempty"`

	MCPEnabled bool   `json:"mcpEnabled"`
	MCPAddr    string `json:"mcpAddr"`
	MCPToken   string `json:"mcpToken"` // optional bearer token; empty = none
	// MCPAllowIntercept lets agents forward/drop/modify live intercepted traffic.
	MCPAllowIntercept bool `json:"mcpAllowIntercept"`
}

// DefaultSettings returns sensible defaults.
func DefaultSettings() Settings {
	return Settings{
		ProxyAddr:         "127.0.0.1:8080",
		InterceptSkipExt:  []string{"js", "css", "png", "jpg", "jpeg", "gif", "svg", "ico", "woff", "woff2", "ttf", "map", "webp", "mp4"},
		Passthrough:       []string{},
		TimeoutSec:        60,
		MaxBodyMB:         32,
		RecordRepeater:    true,
		HTTP2:             true,
		MCPEnabled:        true,
		MCPAddr:           "127.0.0.1:9876",
		MCPAllowIntercept: true,
	}
}

// Validate checks settings and normalises lists.
func (s *Settings) Validate() error {
	if _, _, err := net.SplitHostPort(s.ProxyAddr); err != nil {
		return fmt.Errorf("proxy address: %w", err)
	}
	if s.MCPEnabled {
		if _, _, err := net.SplitHostPort(s.MCPAddr); err != nil {
			return fmt.Errorf("MCP address: %w", err)
		}
	}
	if s.UpstreamProxy != "" {
		u, err := url.Parse(s.UpstreamProxy)
		if err != nil || u.Host == "" {
			return errors.New("upstream proxy must look like http://host:port or socks5://host:port")
		}
		switch u.Scheme {
		case "http", "socks5", "socks5h":
		default:
			return fmt.Errorf("unsupported upstream proxy scheme %q", u.Scheme)
		}
	}
	if s.TimeoutSec <= 0 {
		s.TimeoutSec = 60
	}
	if s.MaxBodyMB <= 0 {
		s.MaxBodyMB = 32
	}
	clean := func(in []string) []string {
		out := []string{}
		for _, x := range in {
			x = strings.ToLower(strings.TrimSpace(x))
			x = strings.TrimPrefix(x, ".")
			if x != "" {
				out = append(out, x)
			}
		}
		return out
	}
	s.InterceptSkipExt = clean(s.InterceptSkipExt)
	s.Scope = clean(s.Scope)
	s.Passthrough = clean(s.Passthrough)
	files := []string{}
	for _, f := range s.StartupConfigFiles {
		if f = strings.TrimSpace(f); f != "" && !contains(files, f) {
			files = append(files, f)
		}
	}
	s.StartupConfigFiles = files
	return nil
}

func loadSettings(path string) (Settings, error) {
	s := DefaultSettings()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return DefaultSettings(), fmt.Errorf("settings.json is invalid, using defaults: %w", err)
	}
	if err := s.Validate(); err != nil {
		return DefaultSettings(), err
	}
	return s, nil
}

func saveSettings(path string, s Settings) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// MatchHost reports whether host matches any pattern ("example.com" exact,
// "*.example.com" for the domain and all subdomains).
func MatchHost(patterns []string, host string) bool {
	host = strings.ToLower(host)
	for _, p := range patterns {
		if strings.HasPrefix(p, "*.") {
			base := p[2:]
			if host == base || strings.HasSuffix(host, "."+base) {
				return true
			}
		} else if host == p {
			return true
		}
	}
	return false
}

// NewToken returns a random hex token.
func NewToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

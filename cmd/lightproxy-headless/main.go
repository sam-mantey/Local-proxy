// Command lightproxy-headless runs the LightProxy engine without a GUI:
// the intercepting proxy, SQLite history and the MCP server.
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"lightproxy/internal/core"
	"lightproxy/internal/mcpserver"
)

func main() {
	var (
		proxyAddr = flag.String("proxy", "", "proxy listen address (default from settings, 127.0.0.1:8080)")
		mcpAddr   = flag.String("mcp", "", "MCP HTTP listen address (default from settings, 127.0.0.1:9876)")
		noMCP     = flag.Bool("no-mcp", false, "disable the MCP HTTP endpoint")
		stdio     = flag.Bool("stdio", false, "serve MCP over stdin/stdout (for agents that spawn the process); logs go to stderr")
		cfgDir    = flag.String("config-dir", "", "config directory (default ~/.config/lightproxy)")
		dataDir   = flag.String("data-dir", "", "data directory (default ~/.local/share/lightproxy)")
		verbose   = flag.Bool("v", false, "verbose logging")
		cfgFiles  fileList
	)
	flag.Var(&cfgFiles, "config-file", "configuration `file` to load at startup: LightProxy or Burp Suite options JSON (repeatable; later files win; reloaded on SIGHUP)")
	flag.Parse()
	cwd, _ := os.Getwd()
	for i, f := range cfgFiles {
		if !filepath.IsAbs(f) {
			cfgFiles[i] = filepath.Join(cwd, f)
		}
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	e, err := core.New(core.Options{ConfigDir: *cfgDir, DataDir: *dataDir, Logger: log})
	if err != nil {
		fmt.Fprintln(os.Stderr, "lightproxy:", err)
		os.Exit(1)
	}
	defer e.Close()

	// configure loads the configuration files (the startup list from
	// settings, then -config-file) and applies the command-line flags, which
	// win over files.
	configure := func() error {
		cfgErr := e.LoadStartupConfigs(context.Background(), cfgFiles)
		s := e.Settings()
		if *proxyAddr != "" {
			s.ProxyAddr = *proxyAddr
		}
		if *mcpAddr != "" {
			s.MCPAddr = *mcpAddr
		}
		if *noMCP || *stdio {
			s.MCPEnabled = false
		}
		// Interception is a UI-driven feature; never start headless with it on.
		s.InterceptRequests, s.InterceptResponses = false, false
		if err := e.UpdateSettings(s); err != nil {
			return err
		}
		return cfgErr
	}
	// A configuration file that cannot be loaded stops the start: running
	// with other settings or scope than asked for would be worse.
	if err := configure(); err != nil {
		fmt.Fprintln(os.Stderr, "lightproxy:", err)
		os.Exit(1)
	}
	if err := e.StartProxy(); err != nil {
		fmt.Fprintln(os.Stderr, "lightproxy: starting proxy:", err)
		os.Exit(1)
	}
	st := e.Status()
	log.Info("LightProxy running", "proxy", st.ProxyAddr, "ca", st.CAPath, "history", st.DataDir)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// SIGHUP: load the configuration files again while running.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		for range hup {
			log.Info("SIGHUP: reloading configuration files")
			if err := configure(); err != nil {
				log.Error("reloading configuration", "err", err)
			}
		}
	}()

	if *stdio {
		if err := mcpserver.NewServer(e).Run(ctx, &mcp.StdioTransport{}); err != nil && ctx.Err() == nil {
			log.Error("mcp stdio", "err", err)
		}
		return
	}
	m := mcpserver.NewManager(e, log)
	m.Start()
	defer m.Stop()
	<-ctx.Done()
	log.Info("shutting down")
}

// fileList is a repeatable string flag.
type fileList []string

func (f *fileList) String() string     { return strings.Join(*f, ",") }
func (f *fileList) Set(v string) error { *f = append(*f, v); return nil }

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
	)
	flag.Parse()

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

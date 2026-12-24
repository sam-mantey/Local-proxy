// LightProxy desktop application entry point.
package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"

	"lightproxy/internal/core"
	"lightproxy/internal/mcpserver"
	"lightproxy/internal/uiprefs"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var icon []byte

func main() {
	cwd, _ := os.Getwd()
	configFiles, args, err := core.ConfigFileArgs(os.Args[1:], cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "lightproxy:", err)
		os.Exit(2)
	}
	if len(args) > 0 {
		switch args[0] {
		case "mcp-stdio":
			os.Exit(runBridge(args[1:]))
		case "version", "--version", "-v":
			fmt.Println("LightProxy", core.Version)
			return
		case "help", "--help", "-h":
			fmt.Println(`Usage:
  lightproxy                      start the desktop application
  lightproxy --config-file FILE   start it and load a configuration file (LightProxy or
                                  Burp Suite options JSON; may be repeated, later files win).
                                  If LightProxy is already running, the file is loaded into
                                  the running application instead.
  lightproxy mcp-stdio [--url U] [--token T]
                                  bridge MCP stdio <-> the running app (for Claude Desktop etc.)
  lightproxy version`)
			return
		}
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	// WebKitGTK's DMA-BUF renderer shows a blank window on many VMs and
	// NVIDIA setups (common for Kali). Disable it unless the user chose.
	if _, ok := os.LookupEnv("WEBKIT_DISABLE_DMABUF_RENDERER"); !ok {
		os.Setenv("WEBKIT_DISABLE_DMABUF_RENDERER", "1")
	}

	// The window is a regular GTK top-level decorated by the desktop's window
	// manager, which provides move/resize/maximise/minimise/close and edge
	// tiling. The minimum size is kept below half of a 1366px-wide screen so
	// the window manager is always able to snap the window to a screen half.
	const minW, minH = 640, 400
	configDir, _ := core.DefaultDirs()
	prefs := uiprefs.Load(configDir)
	win := prefs.Window(uiprefs.Window{W: 1440, H: 900}, minW, minH)
	startState := options.Normal
	if win.Maximised {
		startState = options.Maximised
	}

	app := NewApp(log, prefs)
	app.configFiles = configFiles
	app.secondary = otherInstanceRunning()
	err = wails.Run(&options.App{
		Title:            "LightProxy",
		Width:            win.W,
		Height:           win.H,
		MinWidth:         minW,
		MinHeight:        minH,
		WindowStartState: startState,
		BackgroundColour: &options.RGBA{R: 22, G: 24, B: 29, A: 255},
		AssetServer:      &assetserver.Options{Assets: assets},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind:             []interface{}{app},
		SingleInstanceLock: &options.SingleInstanceLock{
			UniqueId: singleInstanceID,
			OnSecondInstanceLaunch: func(d options.SecondInstanceData) {
				// "lightproxy --config-file x.json" while running: load it here.
				if files, _, err := core.ConfigFileArgs(d.Args, d.WorkingDirectory); err == nil {
					app.loadConfigFiles(files)
				}
				app.focus()
			},
		},
		Linux: &linux.Options{
			Icon:             icon,
			ProgramName:      "lightproxy",
			WebviewGpuPolicy: linux.WebviewGpuPolicyOnDemand,
		},
		EnableDefaultContextMenu: false,
	})
	if err != nil {
		log.Error("wails", "err", err)
		os.Exit(1)
	}
}

func runBridge(args []string) int {
	fs := flag.NewFlagSet("mcp-stdio", flag.ExitOnError)
	url := fs.String("url", "http://127.0.0.1:9876/mcp", "LightProxy MCP endpoint")
	token := fs.String("token", "", "bearer token if MCP auth is enabled")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := mcpserver.BridgeStdio(ctx, *url, *token); err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, "lightproxy mcp-stdio:", err)
		return 1
	}
	return 0
}

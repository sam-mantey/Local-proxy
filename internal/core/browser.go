package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// LaunchBrowser starts Chromium with an isolated profile that uses the proxy
// and trusts LightProxy's interception certificates (no CA install needed).
func (e *Engine) LaunchBrowser() error {
	st := e.Status()
	if !st.ProxyRunning {
		return errors.New("start the proxy first")
	}
	var bin string
	for _, name := range []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "brave-browser", "microsoft-edge"} {
		if p, err := exec.LookPath(name); err == nil {
			bin = p
			break
		}
	}
	if bin == "" {
		return errors.New("no Chromium-based browser found (install chromium: sudo apt install chromium)")
	}
	profile := filepath.Join(e.dataDir, "browser-profile")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return err
	}
	args := []string{
		"--user-data-dir=" + profile,
		"--proxy-server=http://" + st.ProxyAddr,
		"--proxy-bypass-list=<-loopback>", // proxy localhost too
		"--ignore-certificate-errors-spki-list=" + e.CA.LeafSPKIHash(),
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-sync",
		"--disable-features=OptimizationHints,MediaRouter,Translate",
		"http://lightproxy/",
	}
	if os.Geteuid() == 0 {
		args = append(args, "--no-sandbox") // Chromium refuses to run as root otherwise (common on Kali)
	}
	cmd := exec.Command(bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

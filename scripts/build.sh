#!/usr/bin/env bash
# Build the LightProxy desktop app and headless binary into build/bin/.
#
# Requirements (Kali/Debian): golang, nodejs/npm, and the GTK/WebKit headers:
#   sudo apt install build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev
# The Wails CLI is installed automatically if missing.
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${VERSION:-$(grep -oP 'Version = "\K[^"]+' internal/core/engine.go)}"
LDFLAGS="-s -w -X lightproxy/internal/core.Version=${VERSION}"
WAILS="$(command -v wails || echo "$(go env GOPATH)/bin/wails")"

if ! pkg-config --exists webkit2gtk-4.1 gtk+-3.0; then
  echo "error: GTK3/WebKit2GTK 4.1 development files not found." >&2
  echo "       sudo apt install build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev" >&2
  exit 1
fi
if [ ! -x "$WAILS" ]; then
  echo "==> installing Wails CLI"
  go install github.com/wailsapp/wails/v2/cmd/wails@v2.17.1
fi

echo "==> building desktop app (v${VERSION})"
"$WAILS" build -tags webkit2_41 -trimpath -ldflags "$LDFLAGS" -clean

echo "==> building headless binary"
CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o build/bin/lightproxy-headless ./cmd/lightproxy-headless

ls -lh build/bin/

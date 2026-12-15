#!/usr/bin/env bash
# Package build/bin/* into dist/lightproxy_<version>_<arch>.deb.
# Run scripts/build.sh first.
set -euo pipefail
cd "$(dirname "$0")/.."

VERSION="${VERSION:-$(grep -oP 'Version = "\K[^"]+' internal/core/engine.go)}"
ARCH="$(dpkg --print-architecture)"
PKG="lightproxy_${VERSION}_${ARCH}"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT
ROOT="$STAGE/$PKG"

for f in build/bin/lightproxy build/bin/lightproxy-headless; do
  [ -x "$f" ] || { echo "error: $f missing; run scripts/build.sh first" >&2; exit 1; }
done

install -Dm755 build/bin/lightproxy          "$ROOT/usr/bin/lightproxy"
install -Dm755 build/bin/lightproxy-headless "$ROOT/usr/bin/lightproxy-headless"
install -Dm644 build/linux/lightproxy.desktop "$ROOT/usr/share/applications/lightproxy.desktop"
install -Dm644 build/appicon.svg "$ROOT/usr/share/icons/hicolor/scalable/apps/lightproxy.svg"
for s in 48 64 128 256 512; do
  d="$ROOT/usr/share/icons/hicolor/${s}x${s}/apps"
  mkdir -p "$d"
  if command -v convert >/dev/null; then
    convert build/appicon.png -resize "${s}x${s}" "$d/lightproxy.png"
  else
    cp build/appicon.png "$d/lightproxy.png"
  fi
done
install -Dm644 README.md "$ROOT/usr/share/doc/lightproxy/README.md"
install -Dm644 docs/ARCHITECTURE.md "$ROOT/usr/share/doc/lightproxy/ARCHITECTURE.md"

mkdir -p "$ROOT/DEBIAN"
SIZE="$(du -sk "$ROOT/usr" | cut -f1)"
cat > "$ROOT/DEBIAN/control" <<CTRL
Package: lightproxy
Version: ${VERSION}
Section: net
Priority: optional
Architecture: ${ARCH}
Installed-Size: ${SIZE}
Depends: libgtk-3-0t64 | libgtk-3-0, libwebkit2gtk-4.1-0, libc6
Suggests: chromium
Maintainer: LightProxy <lightproxy@localhost>
Homepage: https://github.com/lightproxy/lightproxy
Description: lightweight intercepting HTTP/HTTPS proxy with MCP support
 LightProxy is a native desktop proxy for authorised penetration testing.
 It intercepts and edits HTTP/HTTPS traffic, records searchable history in
 SQLite, replays requests in a Repeater, and exposes captured traffic to AI
 agents (Claude, Cursor, ...) through a built-in MCP server.
CTRL
cat > "$ROOT/DEBIAN/postinst" <<'SH'
#!/bin/sh
set -e
command -v update-desktop-database >/dev/null && update-desktop-database -q /usr/share/applications || true
command -v gtk-update-icon-cache >/dev/null && gtk-update-icon-cache -q -t /usr/share/icons/hicolor || true
exit 0
SH
cp "$ROOT/DEBIAN/postinst" "$ROOT/DEBIAN/postrm"
chmod 755 "$ROOT/DEBIAN/postinst" "$ROOT/DEBIAN/postrm"

mkdir -p dist
dpkg-deb --root-owner-group -Zxz --build "$ROOT" "dist/${PKG}.deb" >/dev/null
echo "==> dist/${PKG}.deb"
dpkg-deb --info "dist/${PKG}.deb" | sed -n '/Package:/,/Description:/p'

package proxy

import (
	"fmt"
	"io"
	"strings"

	"lightproxy/internal/httpmsg"
)

const localPage = `<!doctype html>
<html><head><meta charset="utf-8"><title>LightProxy</title>
<style>
body{background:#16181d;color:#d6d9e0;font:15px/1.5 system-ui,sans-serif;max-width:720px;margin:60px auto;padding:0 20px}
h1{color:#ff6a3d;margin-bottom:4px}a.btn{display:inline-block;background:#ff6a3d;color:#fff;padding:10px 18px;border-radius:6px;text-decoration:none;margin:6px 8px 6px 0}
code{background:#23262e;padding:2px 6px;border-radius:4px}li{margin:6px 0}.muted{color:#8a90a0}
</style></head><body>
<h1>LightProxy</h1><p class="muted">Intercepting proxy for authorised security testing.</p>
<p>To intercept HTTPS traffic, install and trust the LightProxy CA certificate.</p>
<a class="btn" href="/cert">Download CA (DER)</a><a class="btn" href="/cert.pem">Download CA (PEM)</a>
<h3>Firefox</h3><ol><li>Settings → Privacy &amp; Security → Certificates → <b>View Certificates…</b></li>
<li>Authorities → <b>Import…</b> → select the file → tick <i>Trust this CA to identify websites</i>.</li></ol>
<h3>Chromium</h3><ol><li>Settings → Privacy and security → Security → <b>Manage certificates</b> → Authorities → Import.</li></ol>
<h3>System-wide (curl, etc.)</h3>
<p><code>sudo cp lightproxy-ca.crt /usr/local/share/ca-certificates/ &amp;&amp; sudo update-ca-certificates</code></p>
<p class="muted">SHA-256 fingerprint: %s</p>
</body></html>`

// serveLocal answers requests addressed to the proxy itself (the
// "http://lightproxy/" page). It returns false if the connection should close.
func (p *Proxy) serveLocal(w io.Writer, req *httpmsg.Request) bool {
	path := req.Path()
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	var ctype, disp string
	var body []byte
	switch path {
	case "/cert", "/cert.der", "/cert.crt":
		ctype, disp, body = "application/x-x509-ca-cert", `attachment; filename="lightproxy-ca.der"`, p.cfg.CA.CertDER()
	case "/cert.pem":
		ctype, disp, body = "application/x-pem-file", `attachment; filename="lightproxy-ca.crt"`, p.cfg.CA.CertPEM
	case "/", "/index.html":
		ctype, body = "text/html; charset=utf-8", []byte(fmt.Sprintf(localPage, p.cfg.CA.Fingerprint()))
	default:
		writeSimple(w, 404, "Not Found", "not found", false)
		return true
	}
	h := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: %s\r\nContent-Length: %d\r\nCache-Control: no-store\r\n", ctype, len(body))
	if disp != "" {
		h += "Content-Disposition: " + disp + "\r\n"
	}
	if req.Method == "HEAD" {
		body = nil
	}
	if _, err := io.WriteString(w, h+"\r\n"); err != nil {
		return false
	}
	_, err := w.Write(body)
	return err == nil
}

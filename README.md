# LightProxy

A lightweight, native Linux intercepting proxy for **authorised** penetration
testing and application security research. It runs on its own: you don't need
Burp Suite, a browser-hosted UI, or a JVM.

* **Proxy**: intercept HTTP/HTTPS requests and responses, then edit, forward or drop them
* **Target**: a Site Map built automatically from proxy traffic (origin → folders → endpoints) and include/exclude scope rules shared by the whole app
* **HTTP History**: SQLite-backed history with a Burp-style filter dialog, three-state column sorting, a customisable table layout, highlights and notes
* **Repeater**: tabbed request editor, response history per tab, line diff between responses
* **Inspector**: structured, editable view of every request and response (parameters, headers, cookies, JSON/XML/form/multipart bodies) kept in sync with the raw message, with URL/Base64/HTML encoding and decoding
* **MCP server**: lets Claude, Cursor and other agents inspect traffic, replay or modify requests, drive interception, and analyse responses
* **Configuration files**: load settings and scope from a file at startup or while running, including Burp Suite options files
* **Open Browser**: launches an isolated Chromium that already trusts LightProxy, so you don't have to install a CA
* Go engine, Wails + React/TypeScript UI, a single 18 MB binary, packaged as a `.deb`

See [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) for the design.

## Install (Kali / Debian)

```bash
sudo apt install ./dist/lightproxy_0.5.0_amd64.deb
lightproxy            # or launch "LightProxy" from the applications menu
```

Runtime dependencies (`libgtk-3-0`, `libwebkit2gtk-4.1-0`) are installed automatically by apt.

## Quick start

1. Start LightProxy. The proxy listens on `127.0.0.1:8080`.
2. Click **Open Browser** (Proxy tab), or point your own browser at `127.0.0.1:8080`
   and install the CA from `http://lightproxy/` (or **Settings → Export CA…**).
3. Browse the target. Traffic appears in **HTTP History**.
4. Toggle **Intercept** (`Ctrl+I`) to pause requests. `Ctrl+F` forwards, `Ctrl+D` drops, `Ctrl+R` sends to Repeater.
5. In **Repeater**, edit and send with `Ctrl+Enter`. Use **Compare responses** to diff two attempts.

Switch views with `Alt+1`…`Alt+5` (Proxy, Target, HTTP History, Repeater,
Settings). Right-click history rows for more actions (copy as curl, add a note,
highlight, add to scope, analyse, delete).

### Target

**Site map.** Every request that passes through the proxy is filed under its
origin (`scheme://host[:port]`), its folders and its endpoint. An endpoint is a
method plus a URL without its query string, so `GET /users?id=1` and
`GET /users?id=2` are one entry with two captured requests; the entry shows the
request count, latest status, MIME type and page title. Repeater and MCP
requests are not added. The tree updates live as traffic arrives.

* Select a host or folder to list the endpoints beneath it; select an endpoint
  to list its captured requests. The request and response (with parameters,
  headers and body) open below. Double-click an endpoint, or press `Ctrl+R`, to
  send its latest request to Repeater.
* Filter by search text, host, method, latest status and scope status.
* Right-click a host, folder or endpoint to add it to scope, remove it from
  scope, send it to Repeater, copy its URL or hostname, open its request, or
  remove it from the Site Map.
* Keyboard: arrows move and expand/collapse, `Enter` opens, `Delete` removes.
* Removing entries, or **Clear site map…**, never touches HTTP History; an
  entry reappears when its URL is visited again. Clearing HTTP History keeps
  the Site Map.

Scope markers: ● in scope, ◐ partly in scope, ○ not in scope (dimmed once a
scope is defined), ⊘ excluded by a rule (struck through).

**Scope.** A URL is in scope when it matches an enabled *include* rule and no
enabled *exclude* rule. Scope decides what the History and Site Map
"in-scope" filters show, what the optional *only intercept in-scope items*
setting pauses, and what AI agents see as in scope. It never blocks or changes
traffic, and changes apply immediately everywhere.

| Rule type | Matches | Example |
|-----------|---------|---------|
| Host | a host name or IP address; `*.` adds every subdomain; `:port` limits the port; CIDR ranges | `*.example.com`, `10.0.0.0/24` |
| URL prefix | a URL and everything below it (`/api` covers `/api/x`, not `/apiv2`); omit the scheme to match http and https | `https://example.com/api` |
| Exact URL | exactly that URL, with any query string | `https://example.com/login` |
| Regex | an RE2 regular expression searched in the full URL (default ports omitted) | `^https://[^/]+\.example\.com/admin` |

The rule dialog previews how many Site Map endpoints a rule matches before you
save it, and **Test a URL** explains which rule includes or excludes a URL.
Removing a node from scope deletes its own include rule; if a broader rule
still covers it, an exclude rule is added instead.

### HTTP History

* **Filter** opens the history filter dialog. Options combine with AND and only
  change what is shown; captured traffic is never deleted by filtering.

  | Section | Options |
  |---------|---------|
  | Request type | in-scope only (scope is defined in Target → Scope), hide items without responses, parameterized requests only (query string or body) |
  | MIME type | HTML, Script (JavaScript and JSON), XML, CSS, Images, Flash, Other text, Other binary |
  | Status code | 2xx, 3xx, 4xx, 5xx |
  | Search term | searches requests, responses (decoded bodies included), host, title and notes; optional regex (RE2 syntax), case-sensitive, negative |
  | File extension | show only / hide a comma-separated list |
  | Annotation | only items with notes, only highlighted items |
  | Listener | proxy listener port |

  *Apply* keeps the dialog open, *Apply & Close* and *Cancel* do what they say,
  *Revert Changes* discards pending edits, *Show All* resets every option and
  *Hide All* unticks every MIME type and status code. The dialog shows how many
  requests the pending changes would match before you apply them. An orange
  strip under the toolbar summarises the active filter and the matching/total counts.
* **Sorting**: click a column heading for descending (▼), again for ascending
  (▲), a third time to return to capture order. Sorting is done in the database
  over the whole history, and missing values always sort last.
* **Columns** opens the table layout: tick columns to show them, drag rows to
  reorder, *Restore Defaults* to reset. Drag a heading's right edge to resize a
  column (double-click to reset). The table scrolls horizontally rather than
  squeezing columns.
* The filter, sort order, table layout, pane sizes and window size are
  remembered across restarts.

### Message editors and the Inspector

Every request and response is shown with two tabs:

* **Pretty** is for reading: long lines (cookies, tokens, Referer, CSP…)
  wrap to the panel width and JSON bodies are indented. Wrapping and
  indentation are display-only: copying, editing or sending never adds line
  breaks or spaces.
* **Raw** is the exact message, one line per line.

In Repeater and for intercepted traffic both tabs are editable and an edit in
either changes only the bytes you edited; line endings (CRLF), duplicate
headers, header order, number formats and escapes are kept exactly. Captured
traffic in HTTP History and the Site Map is read-only.

The **Inspector** (right of the editors; hide it with ×, reopen from the strip)
shows the request and response in sections: attributes (method, path,
protocol, host / status, reason, version), query parameters, body parameters,
cookies (request cookies; response Set-Cookie with its attributes), headers and
body details (format, sizes, Content-Length check, structure tree).

* Recognised bodies: URL-encoded forms, multipart/form-data (text and file
  parts), JSON (every value, with its path) and XML (attributes and text).
  Duplicate headers and repeated parameter names are listed separately.
* Click an item to highlight it in the editor. Select text in the editor to
  highlight the item it belongs to; the **Selected text** section shows the
  selection URL-, Base64- and HTML-decoded.
* On editable messages, click an item to edit it, use **Add** in a section
  header, or hover and press × to remove it. Values are shown decoded and
  encoded again on Apply when **URL-encode** / **JSON string** / **XML-escape**
  is ticked; untick it to write the value exactly as typed. “Sent as” shows the
  bytes that will be written. Content-Length is updated when it was correct
  before the edit. **Undo** in the Inspector header reverts Inspector changes.
* Encoding: the edit form has URL/Base64/HTML encode and decode buttons (they
  act on the selected part of the value, or all of it). In an editable Raw or
  Pretty editor, select text and press `Ctrl+U` to URL-encode or `Ctrl+Alt+U`
  to URL-decode it, or right-click for all six operations; the Inspector's
  Selected text section offers the same.
* Messages edited while intercepted are stored twice: what was sent, and the
  original as captured. HTTP History shows an **Edited / Original** switch for
  them, and MCP `get_flow` returns both.

## AI agents (MCP)

The desktop app serves MCP over Streamable HTTP at `http://127.0.0.1:9876/mcp`.
**Settings → MCP server** shows ready-to-copy configuration snippets.

```bash
# Claude Code
claude mcp add --transport http lightproxy http://127.0.0.1:9876/mcp
```

```jsonc
// Cursor: ~/.cursor/mcp.json
{ "mcpServers": { "lightproxy": { "url": "http://127.0.0.1:9876/mcp" } } }

// Claude Desktop (stdio-only clients): bridge to the running app
{ "mcpServers": { "lightproxy": { "command": "lightproxy", "args": ["mcp-stdio"] } } }
```

| Tool | Purpose |
|------|---------|
| `proxy_status` | listener, interception state, paused count |
| `list_history`, `list_hosts` | browse/filter captured traffic (`in_scope_only` limits to the target scope) |
| `get_site_map` | unique endpoints from the Site Map with hit counts, latest status and scope status |
| `get_flow` | full raw request/response (bodies decoded, truncated for context); for traffic edited while intercepted, also the originals |
| `find_in_flows` | regex search with snippets (tokens, IDs, errors) |
| `analyze_flow` | passive checks: security headers, cookie flags, CORS, reflected params, error leakage, secrets |
| `compare_flows` | status/length/header diff and body line diff |
| `send_request`, `replay_flow` | Repeater: raw send, or resend with method/path/header/body changes |
| `open_in_repeater` | open a tab in the UI for the human to continue |
| `annotate_flow` | highlight + notes |
| `list_intercepted`, `forward_intercepted`, `drop_intercepted`, `set_intercept` | drive live interception (can be disabled in Settings) |

Security: the endpoint binds to loopback, rejects non-loopback `Host`/`Origin`
headers (DNS-rebinding protection), and supports an optional bearer token.

### Headless mode

`lightproxy-headless` runs the same engine without a GUI:

```bash
lightproxy-headless -proxy 127.0.0.1:8080 -mcp 127.0.0.1:9876
lightproxy-headless -stdio      # MCP over stdio for agents that spawn the process
```

## Configuration files

A configuration file sets settings and/or the scope. Load one

* **at startup**: `lightproxy --config-file FILE` (repeatable; later files
  win), or add it under **Settings → Configuration files → Loaded at every
  startup**;
* **while running**: **Settings → Configuration files → Load configuration
  file…** shows what the file would change and applies it when you confirm.
  Running `lightproxy --config-file FILE` again while LightProxy is open loads
  the file into the open window;
* **headless**: `lightproxy-headless -config-file FILE` (repeatable). Send
  `SIGHUP` to load the files again. A file that cannot be loaded stops the
  start. `-proxy` and `-mcp` win over files.

**Save configuration file…** writes the current settings and scope. Files may
be partial — only what is in the file changes:

```json
{
  "lightproxy_config": 1,
  "settings": { "upstreamProxy": "socks5://127.0.0.1:9050", "http2": false,
                "passthrough": ["*.mozilla.org"] },
  "scope": { "mode": "replace", "rules": [
    { "mode": "include", "type": "host",   "pattern": "*.example.com" },
    { "mode": "exclude", "type": "prefix", "pattern": "https://example.com/logout" }
  ] }
}
```

`settings` uses the names in `~/.config/lightproxy/settings.json`. Scope
`mode` is `replace` (default) or `merge`; rule types are `host`, `prefix`,
`exact` and `regex`. A file is validated first and applied completely or not
at all. Loaded settings are saved, like changes made in Settings. The
intercept on/off switches cannot be set from a file, and saved files leave
out the MCP token.

**Burp Suite files.** Project and user options saved from Burp (JSON) can be
loaded the same way. Imported: the target scope (simple and advanced mode;
replaces the current scope), TLS pass-through hosts (added) and the upstream
HTTP or SOCKS proxy. Empty sections change nothing, Burp's proxy listeners
are not imported (LightProxy keeps its own listen address), and everything
that was not used is listed after loading. Advanced-mode scope expressions
must be valid RE2 (no look-ahead or back-references).

## Data

| What | Where |
|------|-------|
| Settings, CA cert + key | `~/.config/lightproxy/` |
| UI preferences (filters, table layout, window size) | `~/.config/lightproxy/ui.json` |
| History database | `~/.local/share/lightproxy/history.db` |

Scope rules and the Site Map live in the history database. On first start,
v0.3 builds the Site Map from the proxy traffic already in history and imports
the v0.2 scope host list from `settings.json` as include rules.

A history database from v0.1 is upgraded automatically, in a single
transaction, the first time a newer version opens it.

The CA private key never leaves `~/.config/lightproxy/ca.key` (mode 0600).
Delete both `ca.*` files to generate a new CA.

## Building from source

```bash
sudo apt install golang nodejs npm build-essential pkg-config libgtk-3-dev libwebkit2gtk-4.1-dev
make test     # Go tests (race detector), frontend tests and typecheck
make deb      # builds build/bin/* and dist/lightproxy_<ver>_amd64.deb
make dev      # live-reload development
make headless # GUI-less binary, no CGO required
```

## Troubleshooting

* **Blank window in a VM**: LightProxy already sets `WEBKIT_DISABLE_DMABUF_RENDERER=1`.
  If the window is still blank, try `WEBKIT_DISABLE_COMPOSITING_MODE=1 lightproxy`.
* **Port in use**: change the listener in Settings, or stop the other proxy (for example Burp on 8080).
* **Certificate errors**: make sure the browser trusts the *current* CA (fingerprint in Settings),
  or use **Open Browser**. Add certificate-pinned hosts to *TLS pass-through*.

## Legal

Only use LightProxy against systems you own or are explicitly authorised to test.

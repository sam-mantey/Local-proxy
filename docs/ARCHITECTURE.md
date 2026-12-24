# LightProxy — Architecture

LightProxy is a self-contained intercepting HTTP/HTTPS proxy for authorised
penetration testing. A single Go binary contains the proxy engine, the SQLite
history store, the MCP server and (in the desktop build) a Wails/WebKitGTK UI.

```
                 ┌──────────────────────────── lightproxy (one process) ───────────────────────────┐
 Browser ──────▶ │ proxy (MITM)  ──▶ intercept queue ──▶ sender (raw HTTP/1.1, pooled) ──▶ │ ──▶ Target
 (127.0.0.1:8080)│      │                  ▲                     ▲                         │
                 │      ▼                  │                     │                         │
                 │   store (SQLite) ◀── core.Engine ──▶ event bus ──▶ Wails UI (React/TS)   │
                 │                          ▲                                               │
 AI agent ─────▶ │ mcpserver (Streamable HTTP 127.0.0.1:9876/mcp, or stdio in headless)     │
                 └──────────────────────────────────────────────────────────────────────────┘
```

## Packages

| Package               | Responsibility |
|-----------------------|----------------|
| `internal/httpmsg`    | Order- and case-preserving HTTP/1.x parser/serialiser for raw requests/responses (chunked, CL, read-to-close), the HTTP/2 text form and its HTTP/1.1 translation (`proto.go`), body decoding (gzip/deflate/br/zstd), query/form/cookie param extraction. |
| `internal/ca`         | Root CA generation/persistence and on-the-fly leaf certificates (ECDSA P-256, cached per host). |
| `internal/sender`     | Sends raw request bytes to `host:port` over TCP/TLS with a keep-alive connection pool and optional upstream HTTP proxy. Used by the proxy, Repeater and MCP — what you edit is exactly what is sent. |
| `internal/intercept`  | Thread-safe queue of paused requests/responses. Proxy goroutines block on a decision (forward / forward-edited / drop). |
| `internal/proxy`      | Listener, CONNECT handling, TLS MITM (TLS sniffing so non-TLS tunnels pass), HTTP/2 towards clients (`h2.go`), WebSocket passthrough, streaming of large/SSE bodies, built-in `http://lightproxy/` CA download page. |
| `internal/store`      | SQLite (pure Go, `modernc.org/sqlite`, WAL) flow history. Metadata lives in `flows`, raw messages in `flow_bodies`, so filtering, sorting and counting never read body pages. `Filter` builds the WHERE/ORDER BY for the History view and MCP; a `regexp()` SQL function backed by Go's RE2 engine powers regex search. Schema upgrades are transactional (`PRAGMA user_version`). |
| `internal/scope`      | Scope rules (host, URL prefix, exact URL, regex; include/exclude) and the matcher every scope decision goes through: interception, History's `in_scope()` SQL function, the Site Map and MCP. |
| `internal/uiprefs`    | Desktop UI preferences (history filter, table layout, split positions, window geometry) in `ui.json`. |
| `internal/analyze`    | Passive heuristics for responses (security headers, cookie flags, reflected params, error leakage). |
| `internal/core`       | `Engine`: owns config, wires components, settings persistence, event bus. The UI and MCP only talk to the Engine. |
| `internal/mcpserver`  | MCP tools over the official Go SDK (`github.com/modelcontextprotocol/go-sdk`). |
| `main.go`, `app.go`   | Wails desktop entry point and bound methods (thin adapter over `core.Engine`). |
| `cmd/lightproxy-headless` | Same engine with no GUI: proxy + MCP (HTTP or stdio). Useful on servers and for CI. |
| `frontend/`           | React + TypeScript (Vite). Proxy, History, Repeater and Settings views. |
| `build/linux`, `scripts/` | `.desktop` file, icon, `.deb` packaging. |

## Key design decisions

* **Raw-first HTTP model.** Flows are stored and edited as raw message text,
  with header order and case preserved. Go's `net/http` canonicalises headers,
  so the proxy uses its own small parser and sender instead.
* **Real protocol versions, per connection.** See "HTTP versions" below.
* **One engine, many front-ends.** The UI, MCP server and headless CLI are all
  thin adapters over `core.Engine`, which keeps the MCP and UI behaviour identical.
* **Local-only by default.** The proxy binds to `127.0.0.1:8080`. MCP binds to
  `127.0.0.1:9876` and rejects non-loopback `Host`/`Origin` headers to block
  DNS-rebinding; an optional bearer token can be required.
* **No CGO for SQLite.** Wails needs CGO for WebKitGTK, but keeping SQLite pure Go
  means the `.deb` only depends on GTK3 + WebKit2GTK 4.1 at runtime.

## HTTP versions

A proxy has two connections per exchange and may speak a different HTTP
version on each, so LightProxy records them separately and never infers one
from the other:

* `flows.client_proto` — client → LightProxy. For proxy traffic this is what
  was negotiated: `HTTP/2` when the MITM TLS handshake selected ALPN `h2` (or
  the client sent the cleartext HTTP/2 preface), otherwise the version in the
  client's HTTP/1.x request line (`HTTP/1.1`, `HTTP/1.0`). For Repeater/MCP it
  is the version the request was written in.
* `flows.upstream_proto` — LightProxy → server: the request line actually sent.
* The response's own version is its status line, kept as the server sent it.

**HTTP/2 to clients** (Settings → "Offer HTTP/2 to clients", on by default).
`internal/proxy/h2.go` terminates the client's HTTP/2 connection with the
`x/net/http2` framer and HPACK codec directly (not `net/http`'s server, whose
header map would lose field order). Each stream is stored in a text form that
keeps what HTTP/2 sent instead of pretending it was HTTP/1.1:

```
POST /api?x=1 HTTP/2           ← :method, :path, negotiated version
:scheme: https                 ← remaining pseudo-headers, wire order
:authority: example.com        ← not rewritten into Host
content-type: application/json ← regular fields, wire order (lower-case)
```

The same form is shown in Proxy, History, Target and Inspector (which lists
the pseudo-headers under Request attributes) and opens in Repeater unchanged.

**Upstream is HTTP/1.1.** The sender offers only `http/1.1`. HTTP/2 requests
are translated by `Request.ToHTTP1` for the copy that goes out (pseudo-headers
removed, `:authority` → `Host` unless one is present, split `cookie` fields
joined, `content-length` added when needed); the captured request is never
replaced by the translation. Responses are translated the other way for the
client (`:status`, lower-case names, connection-level fields dropped). The UI
marks translated exchanges (`HTTP/2 → HTTP/1.1` chips, the Inspector's
Connection section) and Repeater can show the exact bytes sent. Fields the
user deliberately adds to an HTTP/2 request (e.g. `transfer-encoding`) are
forwarded as written, which allows H2→H1 downgrade testing.

**HTTP/3** is not used through LightProxy: it runs over QUIC (UDP), and
clients do not send it through an HTTP CONNECT proxy — they fall back to
HTTP/2 or HTTP/1.1, which is then what LightProxy records.

Flows recorded before these columns existed were HTTP/1.x on both sides (the
request line was forwarded unchanged); the schema upgrade fills both columns
from the stored request line.

## Configuration files

`internal/core/config.go`. A file is turned into a *plan* (new settings, new
scope rules, a report of changes and unused parts) by `planConfig`, which
changes nothing; the UI shows the plan's report as a preview, and
`Engine.LoadConfigFile` re-plans against the then-current state and applies
it through the normal `UpdateSettings` / `SetScopeRules` paths, so a loaded
file behaves exactly like the same edits made in the UI (persisted, events
emitted, listener restarted if needed). Every load, also a failed one, is kept
as a `ConfigReport` (`Engine.ConfigReports`, `config` event).

* Native format: `{"lightproxy_config": 1, "settings": {…}, "scope": {…}}`.
  Settings are overlaid key by key, so files can be partial.
  `interceptRequests/Responses`, the legacy `scope` list and
  `startupConfigFiles` cannot be set from a file.
* Burp Suite options files are recognised by their top-level keys and mapped
  by `planBurp`: `target.scope`, `proxy.ssl_pass_through`,
  `{project,user}_options.connections.{upstream_proxy,socks_proxy}`. Advanced
  scope rules (separate protocol/host/port/file regexes) become one URL regex.
* Startup: `Settings.StartupConfigFiles`, then `--config-file` arguments
  (`Engine.LoadStartupConfigs`), before the proxy starts. The desktop app's
  single-instance hook passes `--config-file` from a second launch to the
  running instance; the headless binary reloads on SIGHUP.

## Data locations

* Config + CA: `~/.config/lightproxy/` (`settings.json`, `ca.crt`, `ca.key`)
* History, Site Map and scope rules: `~/.local/share/lightproxy/history.db`
* UI preferences: `~/.config/lightproxy/ui.json`

## Desktop window

The main window is an ordinary GTK top-level: the desktop's window manager
draws the title bar and provides move, resize, maximise, minimise, close and
edge tiling. The frontend draws no window controls. The minimum size (640×400)
is deliberately smaller than half of a 1366 px screen so the window manager can
always tile the window to a screen half; below roughly 700 px, side-by-side
panes stack vertically and toolbars wrap.

## Roadmap

1. **Engine** — httpmsg, CA, sender, proxy with intercept, SQLite history, tests.
2. **Headless binary** — run and verify the proxy end-to-end with curl.
3. **MCP server** — history/search/inspect/replay/intercept tools.
4. **Desktop UI** — Wails app, Proxy/History/Repeater/Settings, dark theme.
5. **Packaging** — `wails build` + `.deb` (depends on `libgtk-3-0`, `libwebkit2gtk-4.1-0`).
6. **Target** — Site Map from proxy traffic and include/exclude scope rules (done in v0.3).
7. **Inspector** — structured, editable request/response view synced with Raw/Pretty editors (done in v0.4).
8. **Later** — match-and-replace rules, WebSocket history,
   HTTP/2 upstream (the client side is done), project files, Intruder-style fuzzing, SOCKS upstream.

## Target (Site Map and scope)

* `endpoints` holds one row per method + scheme + host + port + path (query
  removed). `Store.Insert` upserts it in the same transaction as each proxy
  flow and sets `flows.endpoint_id`, so the Site Map never needs a scan of
  history and stays consistent with it. Deleting an endpoint sets the flows'
  `endpoint_id` to NULL (foreign key), leaving History intact.
* `scope_rules` holds the rules; `core.Engine` compiles them into a
  `scope.Matcher` shared through an atomic pointer. The store registers the
  matcher for its `in_scope(key, scheme, host, port, path)` SQL function, so
  "in-scope only" History queries always use the current rules.
* The desktop UI fetches the Site Map in compact pages of 2,000 entries
  (origins sent once, entries as arrays) and then incrementally by
  `last_flow_id`, which is unique per entry. Wails on Linux delivers each reply
  by evaluating it as one script in WebKit; a single multi-megabyte reply at
  startup froze every pending call, so large datasets are always paged. The
  tree is rebuilt in the frontend (about 0.1 s for 16,600 endpoints), and live
  rebuilds are spaced by their measured cost.

## Message editing (Raw, Pretty, Inspector)

The frontend keeps every message as its true text (`raw`, CRLF preserved) and
never re-serialises it. Three pure modules, tested with `npm test`
(`node --test`, no browser needed), do the work:

* `lib/msgview.ts` — a *view* is the text shown in a `<textarea>` plus, for
  each displayed character, the raw offset and number of raw characters it
  stands for. Raw view: CRLF shown as LF (a textarea cannot show CR and always
  returns LF). Pretty view: additionally, a JSON body is re-indented by
  inserting display-only whitespace between tokens; tokens are copied
  verbatim (no JSON.parse/stringify, so big integers, `1.50` and `\u003c`
  survive). An edit in the textarea is diffed against the view and mapped to
  the smallest raw splice; typed line breaks become CRLF where that part of
  the message uses CRLF. The view the user typed into is kept, so their own
  Pretty formatting stays while they type.
* `lib/httpparse.ts` — a tolerant parser that records the raw offsets of every
  start-line part, header, query/body parameter, cookie and Set-Cookie, and of
  JSON values and XML attributes/text. It never throws; problems become
  warnings. These offsets drive highlighting (editor selection → Inspector row,
  and back).
* `lib/httpedit.ts` — Inspector edits as splices. Each operation re-parses the
  current message, finds its target by id and refuses (EditError) if the item
  changed since it was opened. Unchanged values are never re-encoded;
  Content-Length is updated only if it matched the body before the edit.

Wrapping in Pretty is CSS only (`white-space: pre-wrap; overflow-wrap:
anywhere`): the highlighted `<pre>` and the transparent `<textarea>` sit in one
scroll box with identical font and padding, so they wrap at the same places.
Read-only views display at most 512 KB (WebKit is slow to lay out multi-MB
text, worst with long unbroken lines); the Inspector still analyses up to 2 MB.

Intercepted messages that the user edits are stored with their originals
(`flow_bodies.orig_request` / `orig_response`, schema version 6/7).

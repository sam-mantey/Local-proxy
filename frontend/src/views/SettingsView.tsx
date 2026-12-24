import { useEffect, useState } from 'react'
import { api, errMsg, onEvent } from '../lib/api'
import { baseName, useApp } from '../lib/store'
import { showTargetTab } from './TargetView'
import { fmtTime } from '../lib/http'
import type { ConfigReport, ScopeRule, Settings } from '../lib/types'

const lines = (a: string[] | null) => (a ?? []).join('\n')
const parseLines = (s: string) => s.split(/[\n,]/).map((x) => x.trim()).filter(Boolean)

export function SettingsView({ active }: { active: boolean }) {
  const { status, toast, setView } = useApp()
  const [s, setS] = useState<Settings | null>(null)
  const [saved, setSaved] = useState<string>('')
  const [snippets, setSnippets] = useState<Record<string, string>>({})
  const [scopeRules, setScopeRules] = useState<ScopeRule[]>([])
  const [pass, setPass] = useState('')
  const [skip, setSkip] = useState('')
  const [reports, setReports] = useState<ConfigReport[]>([])

  const reload = () =>
    api.settings().then((v) => {
      setS(v)
      setSaved(JSON.stringify(v))
      setPass(lines(v.passthrough))
      setSkip((v.interceptSkipExt ?? []).join(', '))
    }).catch((e) => toast(errMsg(e), 'error'))

  useEffect(() => {
    if (!active) return
    reload()
    api.mcpConfig().then(setSnippets).catch(() => {})
    api.scopeRules().then(setScopeRules).catch(() => {})
    api.configReports().then((r) => setReports(r ?? [])).catch(() => {})
    // A configuration file was loaded (here, or by "lightproxy --config-file"
    // while running): show the new settings and the report.
    return onEvent<ConfigReport>('config', () => {
      reload()
      api.scopeRules().then(setScopeRules).catch(() => {})
      api.configReports().then((r) => setReports(r ?? [])).catch(() => {})
      api.mcpConfig().then(setSnippets).catch(() => {})
    })
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active])

  if (!s) return <div className="empty">Loading…</div>

  const merged: Settings = { ...s, passthrough: parseLines(pass), interceptSkipExt: parseLines(skip) }
  const dirty = JSON.stringify(merged) !== saved
  const set = <K extends keyof Settings>(k: K, v: Settings[K]) => setS({ ...s, [k]: v })

  const save = async () => {
    try {
      // Keep live intercept toggles; they are controlled from the Proxy tab.
      const cur = await api.settings()
      await api.saveSettings({ ...merged, interceptRequests: cur.interceptRequests, interceptResponses: cur.interceptResponses })
      toast('Settings saved', 'ok')
      await reload()
      api.mcpConfig().then(setSnippets).catch(() => {})
    } catch (e) {
      toast(errMsg(e), 'error')
    }
  }
  // The startup list is saved as soon as it changes; keep it out of "unsaved changes".
  const setStartup = (list: string[] | null) => {
    if (!list) return
    setS((cur) => (cur ? { ...cur, startupConfigFiles: list } : cur))
    setSaved((sv) => { try { return JSON.stringify({ ...JSON.parse(sv), startupConfigFiles: list }) } catch { return sv } })
  }
  const startup = s.startupConfigFiles ?? []
  const loadConfig = () => api.loadConfigFile().catch((e) => toast(errMsg(e), 'error'))
  const copy = (t: string) => api.clipboard(t).then(() => toast('Copied', 'ok')).catch((e) => toast(errMsg(e), 'error'))

  return (
    <div className="settings-view">
      <div className="settings-bar">
        <h2>Settings</h2>
        <span className="spacer" />
        {dirty && <span className="muted small">Unsaved changes</span>}
        <button disabled={!dirty} onClick={reload}>Discard</button>
        <button className="primary" disabled={!dirty} onClick={save}>Save</button>
      </div>
      <div className="settings-grid">
        <section className="card">
          <h3>Proxy listener</h3>
          <div className="row">
            <label>Listen address</label>
            <input className="mono" value={s.proxyAddr} onChange={(e) => set('proxyAddr', e.target.value)} />
          </div>
          <div className="row">
            <label>Status</label>
            <div className="inline-row">
              <span className={`dot ${status?.proxyRunning ? 'ok' : 'bad'}`} />
              <span>{status?.proxyRunning ? `Running on ${status.proxyAddr}` : `Stopped${status?.proxyError ? ': ' + status.proxyError : ''}`}</span>
              <span className="spacer" />
              {status?.proxyRunning ? (
                <button onClick={() => api.stopProxy().catch((e) => toast(errMsg(e), 'error'))}>Stop</button>
              ) : (
                <button className="primary" onClick={() => api.startProxy().catch((e) => toast(errMsg(e), 'error'))}>Start</button>
              )}
            </div>
          </div>
          <p className="hint">Binding to 0.0.0.0 exposes the proxy to your network (e.g. for mobile testing). Only do this on trusted networks.</p>
          <div className="row">
            <label>Upstream proxy</label>
            <input className="mono" placeholder="http://127.0.0.1:8081 or socks5://127.0.0.1:9050" value={s.upstreamProxy} onChange={(e) => set('upstreamProxy', e.target.value)} />
          </div>
          <div className="row two">
            <div>
              <label>Timeout (s)</label>
              <input type="number" min={1} value={s.timeoutSec} onChange={(e) => set('timeoutSec', +e.target.value)} />
            </div>
            <div>
              <label>Max buffered body (MB)</label>
              <input type="number" min={1} value={s.maxBodyMB} onChange={(e) => set('maxBodyMB', +e.target.value)} />
            </div>
          </div>
          <label className="check"><input type="checkbox" checked={s.recordRepeater} onChange={(e) => set('recordRepeater', e.target.checked)} /> Record Repeater and MCP requests in history</label>
          <label className="check"><input type="checkbox" checked={s.http2} onChange={(e) => set('http2', e.target.checked)} /> Offer HTTP/2 to clients</label>
          <p className="hint">
            Browsers then talk HTTP/2 to LightProxy, and history records it as HTTP/2 with its pseudo-headers. Connections to servers
            use HTTP/1.1, so HTTP/2 requests are translated on the way out; both versions are shown. When off, clients are held to
            HTTP/1.1. Changing this restarts the proxy listener. (HTTP/3 runs over QUIC/UDP, which browsers do not send through an HTTP proxy.)
          </p>
        </section>

        <section className="card">
          <h3>Configuration files</h3>
          <p className="muted">
            Load settings and scope from a file, now or at every startup. LightProxy's own files and Burp Suite options files
            (project or user options JSON) are accepted; from Burp files the target scope, TLS pass-through hosts and upstream
            proxy are imported. You see what a file changes before it is applied.
          </p>
          <div className="inline-row">
            <button className="primary" onClick={loadConfig} disabled={dirty}
              title={dirty ? 'Save or discard the unsaved changes on this page first' : 'Choose a file, review what it changes, then apply it'}>Load configuration file…</button>
            <button onClick={() => api.saveConfigFile().then((p) => p && toast('Saved ' + p, 'ok')).catch((e) => toast(errMsg(e), 'error'))}
              title="Write the current settings and scope to a file (the MCP token is left out)">Save configuration file…</button>
          </div>
          <div className="row">
            <label>Loaded at every startup, in this order (later files win)</label>
            {startup.length === 0 && <span className="muted small">None.</span>}
            {startup.map((f) => (
              <div className="inline-row cfg-file" key={f}>
                <code title={f}>{f}</code>
                <span className="spacer" />
                <button className="small" onClick={() => api.removeStartupConfigFile(f).then(setStartup).catch((e) => toast(errMsg(e), 'error'))}>Remove</button>
              </div>
            ))}
            <div className="inline-row">
              <button onClick={() => api.addStartupConfigFile('').then(setStartup).catch((e) => toast(errMsg(e), 'error'))}>Add file…</button>
            </div>
          </div>
          <p className="hint">
            Command line: <code>lightproxy --config-file FILE</code> (repeatable) loads files at startup, or into this window if
            LightProxy is already running. <code>lightproxy-headless -config-file FILE</code> does the same and reloads on SIGHUP.
          </p>
          {reports.length > 0 && (
            <div className="row">
              <label>Loaded since LightProxy started</label>
              {[...reports].reverse().map((r, i) => (
                <details className={`cfg-report ${r.error ? 'bad' : ''}`} key={`${r.time}-${i}`} open={i === 0}>
                  <summary>
                    <span className={`dot ${r.error ? 'bad' : 'ok'}`} />
                    <span className="mono" title={r.file}>{baseName(r.file)}</span>
                    {r.format === 'burp' && <span className="tag">Burp</span>}
                    {r.startup && <span className="tag">startup</span>}
                    <span className="muted small">
                      {fmtTime(r.time)} · {r.error ? 'not loaded' : `${r.changes.length} change${r.changes.length === 1 ? '' : 's'}`}
                      {r.warnings.length > 0 && ` · ${r.warnings.length} not used`}
                    </span>
                    <span className="spacer" />
                    {!r.error && !startup.includes(r.file) && (
                      <button className="small" onClick={(e) => { e.preventDefault(); api.addStartupConfigFile(r.file).then(setStartup).catch((er) => toast(errMsg(er), 'error')) }}>Load at startup</button>
                    )}
                  </summary>
                  {r.error && <div className="cfg-line err">{r.error}</div>}
                  {!r.error && r.changes.length === 0 && <div className="cfg-line muted">Nothing to change: everything in the file was already set.</div>}
                  {r.changes.map((c, j) => <div className="cfg-line" key={j}>{c}</div>)}
                  {r.warnings.map((w, j) => <div className="cfg-line warn" key={j}>Not used: {w}</div>)}
                </details>
              ))}
            </div>
          )}
        </section>

        <section className="card">
          <h3>CA certificate</h3>
          <p className="muted">HTTPS interception needs the LightProxy CA to be trusted by your browser. The <b>Open Browser</b> button on the Proxy tab launches Chromium that already trusts it.</p>
          <div className="row"><label>SHA-256</label><code className="fp">{status?.caFingerprint.match(/.{1,2}/g)?.join(':')}</code></div>
          <div className="row"><label>File</label><code>{status?.caPath}</code></div>
          <div className="inline-row">
            <button className="primary" onClick={() => api.exportCA().then((p) => p && toast('Saved ' + p, 'ok')).catch((e) => toast(errMsg(e), 'error'))}>Export CA…</button>
            <button onClick={() => api.launchBrowser().catch((e) => toast(errMsg(e), 'error'))}>Open Browser</button>
          </div>
          <details>
            <summary>Install in Firefox / system</summary>
            <ol className="steps small">
              <li>Firefox: Settings → Privacy &amp; Security → View Certificates → Authorities → Import → tick “Trust this CA to identify websites”.</li>
              <li>System (curl, Python, Go tools): <code>sudo cp lightproxy-ca.crt /usr/local/share/ca-certificates/ &amp;&amp; sudo update-ca-certificates</code></li>
              <li>Or browse to <code>http://lightproxy/</code> through the proxy to download it.</li>
            </ol>
          </details>
        </section>

        <section className="card">
          <h3>Interception rules</h3>
          <label className="check"><input type="checkbox" checked={s.interceptScopeOnly} onChange={(e) => set('interceptScopeOnly', e.target.checked)} /> Only intercept in-scope items</label>
          <div className="row">
            <label>Scope</label>
            <div className="inline-row">
              <span>
                {scopeRules.filter((r) => r.enabled && r.mode === 'include').length} include and{' '}
                {scopeRules.filter((r) => r.enabled && r.mode === 'exclude').length} exclude rules
              </span>
              <span className="spacer" />
              <button onClick={() => { showTargetTab('scope'); setView('target') }}>Edit scope in Target…</button>
            </div>
          </div>
          <div className="row">
            <label>Never intercept these file extensions</label>
            <input className="mono" value={skip} onChange={(e) => setSkip(e.target.value)} />
          </div>
          <div className="row">
            <label>TLS pass-through hosts (tunnelled, not decrypted or recorded)</label>
            <textarea rows={3} className="mono" value={pass} onChange={(e) => setPass(e.target.value)} placeholder={'*.mozilla.org\n*.googleapis.com'} />
          </div>
        </section>

        <section className="card">
          <h3>MCP server (AI agents)</h3>
          <label className="check"><input type="checkbox" checked={s.mcpEnabled} onChange={(e) => set('mcpEnabled', e.target.checked)} /> Enable MCP endpoint</label>
          <div className="row">
            <label>Listen address</label>
            <input className="mono" value={s.mcpAddr} onChange={(e) => set('mcpAddr', e.target.value)} />
          </div>
          <div className="row">
            <label>Bearer token (optional, recommended if other users share this machine)</label>
            <div className="inline-row">
              <input className="mono grow" value={s.mcpToken} onChange={(e) => set('mcpToken', e.target.value)} placeholder="none" />
              <button onClick={() => api.generateToken().then((t) => set('mcpToken', t))}>Generate</button>
              {s.mcpToken && <button onClick={() => set('mcpToken', '')}>Clear</button>}
            </div>
          </div>
          <label className="check"><input type="checkbox" checked={s.mcpAllowIntercept} onChange={(e) => set('mcpAllowIntercept', e.target.checked)} /> Allow agents to control live interception (forward / edit / drop)</label>
          <div className="row">
            <label>Status</label>
            <div className="inline-row">
              <span className={`dot ${status?.mcpRunning ? 'ok' : 'off'}`} />
              <span>{status?.mcpRunning ? status.mcpUrl : status?.mcpError || 'Disabled'}</span>
            </div>
          </div>
          {status?.mcpRunning && (
            <div className="snippets">
              <Snippet title="Claude Code" text={snippets.claudeCode} onCopy={copy} />
              <Snippet title="Cursor (~/.cursor/mcp.json)" text={snippets.cursor} onCopy={copy} />
              <Snippet title="Claude Desktop (stdio bridge)" text={snippets.claudeDesktop} onCopy={copy} />
            </div>
          )}
        </section>
      </div>
    </div>
  )
}

function Snippet({ title, text, onCopy }: { title: string; text?: string; onCopy: (t: string) => void }) {
  if (!text) return null
  return (
    <div className="snippet">
      <div className="snippet-head"><span>{title}</span><button className="small" onClick={() => onCopy(text)}>Copy</button></div>
      <pre>{text}</pre>
    </div>
  )
}

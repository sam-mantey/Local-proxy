import { useEffect, useState } from 'react'
import { api, errMsg } from '../lib/api'
import { useApp } from '../lib/store'
import { showTargetTab } from './TargetView'
import type { ScopeRule, Settings } from '../lib/types'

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

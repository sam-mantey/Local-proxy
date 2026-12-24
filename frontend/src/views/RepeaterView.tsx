import { useCallback, useEffect, useMemo, useState } from 'react'
import { api, errMsg } from '../lib/api'
import { useApp, type RepeaterTab } from '../lib/store'
import { MessageViewer, viewRaw } from '../components/MessageViewer'
import { MessageEditor } from '../components/MessageEditor'
import { Inspector, WithInspector, useInspectorLink } from '../components/Inspector'
import { ProtoChip } from '../components/ProtoChip'
import { Split } from '../components/Split'
import { fmtBytes, lineDiff, protoOfRaw, statusClass, targetFromRaw, willSendAs } from '../lib/http'

export function RepeaterView() {
  const { tabs, activeTab, setActiveTab, closeTab, newTab, updateTab } = useApp()
  const [renaming, setRenaming] = useState<string | null>(null)
  const tab = tabs.find((t) => t.id === activeTab) ?? tabs[0]

  return (
    <div className="repeater-view">
      <div className="tabstrip">
        {tabs.map((t) => (
          <div
            key={t.id}
            className={`rtab ${t.id === tab?.id ? 'active' : ''}`}
            onClick={() => setActiveTab(t.id)}
            onDoubleClick={() => setRenaming(t.id)}
            onAuxClick={(e) => e.button === 1 && closeTab(t.id)}
            title="Double-click to rename, middle-click to close"
          >
            {renaming === t.id ? (
              <input
                autoFocus
                defaultValue={t.name}
                onBlur={(e) => { updateTab(t.id, { name: e.target.value || t.name }); setRenaming(null) }}
                onKeyDown={(e) => { if (e.key === 'Enter' || e.key === 'Escape') (e.target as HTMLInputElement).blur() }}
              />
            ) : (
              <span className="name">{t.name}</span>
            )}
            {t.sending && <span className="spinner" />}
            <button className="x" onClick={(e) => { e.stopPropagation(); closeTab(t.id) }}>×</button>
          </div>
        ))}
        <button className="rtab-add" onClick={newTab} title="New tab">+</button>
      </div>
      {tab && <RepeaterPanel key={tab.id} tab={tab} />}
    </div>
  )
}

function RepeaterPanel({ tab }: { tab: RepeaterTab }) {
  const { updateTab, toast, view } = useApp()
  const [compare, setCompare] = useState(false)
  const [showSent, setShowSent] = useState(false)
  const link = useInspectorLink()
  const result = tab.index >= 0 ? tab.results[tab.index] : null
  // The version the request is written in (its start line) and the one it
  // will go out with; the result records what was actually used.
  const reqProto = useMemo(() => protoOfRaw(tab.raw), [tab.raw])
  const translated = !!result && !!result.sentProto && !!result.requestProto && result.sentProto !== result.requestProto
  useEffect(() => { if (!translated) setShowSent(false) }, [translated])

  const send = useCallback(async () => {
    if (tab.sending) return
    let { host, port } = tab
    if (!host) {
      const t = targetFromRaw(tab.raw, tab.tls)
      if (!t) { toast('Set a target host (or add a Host header)', 'error'); return }
      host = t.host; port = t.port
      updateTab(tab.id, { host, port })
    }
    updateTab(tab.id, { sending: true })
    try {
      const r = await api.send({ host, port, tls: tab.tls, raw: tab.raw, fixLength: tab.fixLength })
      updateTab(tab.id, (t) => {
        const results = [...t.results, r].slice(-50)
        return { results, index: results.length - 1, sending: false }
      })
      if (r.error) toast(r.error, 'error')
    } catch (e) {
      updateTab(tab.id, { sending: false })
      toast(errMsg(e), 'error')
    }
  }, [tab, updateTab, toast])

  useEffect(() => {
    if (view !== 'repeater') return
    const onKey = (e: KeyboardEvent) => {
      // The editor handles Ctrl+Enter itself (and calls preventDefault).
      if (e.ctrlKey && e.key === 'Enter' && !e.defaultPrevented) { e.preventDefault(); send() }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [view, send])

  const setTLS = (tls: boolean) => {
    const port = tab.port === (tab.tls ? 443 : 80) ? (tls ? 443 : 80) : tab.port
    updateTab(tab.id, { tls, port })
  }

  return (
    <div className="repeater-panel">
      <div className="toolbar">
        <button className="primary send" onClick={send} disabled={tab.sending} title="Ctrl+Enter">
          {tab.sending ? 'Sending…' : 'Send'}
        </button>
        <div className="nav-arrows">
          <button disabled={tab.index <= 0} onClick={() => updateTab(tab.id, { index: tab.index - 1 })} title="Previous response">‹</button>
          <span className="muted small">{tab.results.length ? `${tab.index + 1}/${tab.results.length}` : '0/0'}</span>
          <button disabled={tab.index >= tab.results.length - 1} onClick={() => updateTab(tab.id, { index: tab.index + 1 })} title="Next response">›</button>
        </div>
        <span className="divider" />
        <span className="muted">Target</span>
        <div className="target">
          <button className={`scheme ${tab.tls ? 'on' : ''}`} onClick={() => setTLS(!tab.tls)} title="Toggle HTTPS">{tab.tls ? 'https' : 'http'}</button>
          <input className="host" placeholder="host (from Host header if empty)" value={tab.host} onChange={(e) => updateTab(tab.id, { host: e.target.value.trim() })} />
          <span>:</span>
          <input className="port" type="number" value={tab.port} onChange={(e) => updateTab(tab.id, { port: parseInt(e.target.value, 10) || 0 })} />
        </div>
        <label className="check" title="Recalculate Content-Length before sending">
          <input type="checkbox" checked={tab.fixLength} onChange={(e) => updateTab(tab.id, { fixLength: e.target.checked })} /> Update Content-Length
        </label>
        <span className="spacer" />
        <button disabled={tab.results.length < 2} className={compare ? 'on' : ''} onClick={() => setCompare((c) => !c)}>
          {compare ? 'Close compare' : 'Compare responses'}
        </button>
      </div>

      {compare ? (
        <CompareView tab={tab} />
      ) : (
        <WithInspector id="repeater" inspector={(close) => (
          <Inspector
            link={link}
            messageKey={tab.id}
            onClose={close}
            request={{ raw: tab.raw, onChange: (raw) => updateTab(tab.id, { raw }), scheme: tab.tls ? 'https' : 'http' }}
            response={result?.response ? { raw: viewRaw(result.response), meta: result.response } : null}
            protocols={{ kind: 'repeater', client: reqProto, upstream: willSendAs(reqProto), pending: true }}
          />
        )}>
          <Split dir="h" initial={0.5} storageKey="repeater" stackBelow={700}>
            <MessageEditor
              raw={tab.raw}
              onChange={(raw) => updateTab(tab.id, { raw })}
              title={<>Request<ProtoChip kind="repeater" client={reqProto} upstream={willSendAs(reqProto)} /></>}
              prefKey="repeater-req"
              onSubmit={send}
              onSelectRaw={link.selectRequest}
              locate={link.locate.request}
            />
            {showSent && result ? (
              <MessageEditor
                raw={result.sent}
                title={<>Sent request<span className="proto-chip xlat" title={`Translated from ${result.requestProto}`}>{result.sentProto}</span></>}
                prefKey="repeater-sent"
                actions={<button className="small" onClick={() => setShowSent(false)}>Show response</button>}
              />
            ) : (
            <MessageViewer
              title={result ? (result.error ? 'Error' : `Response`) : 'Response'}
              msg={result?.response}
              prefKey="repeater-resp"
              onSelectRaw={link.selectResponse}
              locate={link.locate.response}
              emptyText={result?.error ? result.error : tab.sending ? 'Waiting for response…' : 'Send the request to see the response.'}
              actions={result && !result.error && (
                <span className="resp-meta">
                  <span className={`status-chip ${statusClass(result.status)}`}>{result.status}</span>
                  {result.responseProto && <span className="proto-chip" title="Version in the server's status line">{result.responseProto}</span>}
                  <span>{result.durationMs} ms</span>
                  {result.flowId > 0 && <span className="muted">#{result.flowId}</span>}
                  {translated && (
                    <button className="small" onClick={() => setShowSent(true)}
                      title={`LightProxy's upstream connections use HTTP/1.1: this ${result.requestProto} request was sent as ${result.sentProto}. Show exactly what was sent.`}>
                      Sent as {result.sentProto}…
                    </button>
                  )}
                </span>
              )}
            />
            )}
          </Split>
        </WithInspector>
      )}
    </div>
  )
}

function CompareView({ tab }: { tab: RepeaterTab }) {
  const n = tab.results.length
  const [a, setA] = useState(Math.max(0, n - 2))
  const [b, setB] = useState(n - 1)
  const [mode, setMode] = useState<'all' | 'changes'>('changes')
  const ra = tab.results[a], rb = tab.results[b]
  const textOf = (r?: (typeof tab.results)[number]) => (r?.response ? r.response.raw : r?.error ?? '')
  const diff = useMemo(() => lineDiff(textOf(ra), textOf(rb)), [ra, rb])
  const adds = diff.filter((d) => d.type === 'add').length
  const dels = diff.filter((d) => d.type === 'del').length

  const shown = useMemo(() => {
    if (mode === 'all') return diff
    // Show changes with 2 lines of context.
    const keep = new Array(diff.length).fill(false)
    diff.forEach((d, i) => {
      if (d.type !== 'same') for (let k = Math.max(0, i - 2); k <= Math.min(diff.length - 1, i + 2); k++) keep[k] = true
    })
    const out: (typeof diff[number] | null)[] = []
    diff.forEach((d, i) => {
      if (keep[i]) out.push(d)
      else if (out.length && out[out.length - 1] !== null) out.push(null)
    })
    return out
  }, [diff, mode])

  const label = (i: number) => {
    const r = tab.results[i]
    return `#${i + 1} — ${r.error ? 'error' : r.status} · ${r.response ? fmtBytes(r.response.decodedSize) : '-'} · ${r.durationMs} ms`
  }
  return (
    <div className="compare">
      <div className="toolbar sub">
        <span className="muted">A</span>
        <select value={a} onChange={(e) => setA(+e.target.value)}>{tab.results.map((_, i) => <option key={i} value={i}>{label(i)}</option>)}</select>
        <span className="muted">B</span>
        <select value={b} onChange={(e) => setB(+e.target.value)}>{tab.results.map((_, i) => <option key={i} value={i}>{label(i)}</option>)}</select>
        <div className="seg">
          <button className={mode === 'changes' ? 'on' : ''} onClick={() => setMode('changes')}>Changes</button>
          <button className={mode === 'all' ? 'on' : ''} onClick={() => setMode('all')}>Full</button>
        </div>
        <span className="spacer" />
        <span className="diff-stat"><span className="add">+{adds}</span> <span className="del">−{dels}</span></span>
      </div>
      <div className="diff">
        {adds + dels === 0 && <div className="empty">Responses are identical.</div>}
        {shown.map((d, i) =>
          d === null ? (
            <div key={i} className="dl gap">⋯</div>
          ) : (
            <div key={i} className={`dl ${d.type}`}>
              <span className="ln">{d.a ?? ''}</span>
              <span className="ln">{d.b ?? ''}</span>
              <span className="mark">{d.type === 'add' ? '+' : d.type === 'del' ? '−' : ' '}</span>
              <span className="tx">{d.text}</span>
            </div>
          ),
        )}
      </div>
    </div>
  )
}

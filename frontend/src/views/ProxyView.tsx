import { useCallback, useEffect, useRef, useState } from 'react'
import { api, errMsg, onEvent } from '../lib/api'
import { useApp } from '../lib/store'
import type { InterceptItem } from '../lib/types'
import { MessageEditor } from '../components/MessageEditor'
import { Inspector, WithInspector, useInspectorLink, type ProtocolInfo } from '../components/Inspector'
import { ProtoChip } from '../components/ProtoChip'
import { Split } from '../components/Split'
import { fmtTime, protoOfRaw, willSendAs } from '../lib/http'

export function ProxyView() {
  const { status, toast, openRepeater, view } = useApp()
  const [items, setItems] = useState<InterceptItem[]>([])
  const [selected, setSelected] = useState<number | null>(null)
  const [edits, setEdits] = useState<Record<number, string>>({})
  const [interceptResp, setInterceptResp] = useState(false)
  const busy = useRef(false)
  const link = useInspectorLink()

  useEffect(() => {
    api.queue().then(setItems).catch(() => {})
    return onEvent<InterceptItem[]>('queue', (q) => setItems(q ?? []))
  }, [])

  // Keep a valid selection: default to the oldest pending item.
  useEffect(() => {
    if (!items.length) {
      setSelected(null)
      return
    }
    if (selected === null || !items.some((i) => i.id === selected)) setSelected(items[0].id)
    setEdits((e) => {
      const live = new Set(items.map((i) => i.id))
      const next: Record<number, string> = {}
      for (const k in e) if (live.has(Number(k))) next[k] = e[k]
      return next
    })
  }, [items, selected])

  const item = items.find((i) => i.id === selected) ?? null
  const text = item ? edits[item.id] ?? item.raw : ''
  // Connection versions. A paused request has not been sent: what it will be
  // sent as follows its (possibly edited) start line — HTTP/2 is translated
  // for LightProxy's HTTP/1.1 upstream connection.
  const protocols: ProtocolInfo | null = !item ? null : item.kind === 'request'
    ? { kind: 'proxy', client: item.clientProto, upstream: willSendAs(protoOfRaw(text)) || item.upstreamProto, pending: true }
    : { kind: 'proxy', client: item.clientProto, upstream: item.upstreamProto }
  const reqOn = !!status?.interceptRequests
  const respOn = !!status?.interceptResponses

  const toggle = useCallback(
    (req: boolean, resp: boolean) => api.setIntercept(req, resp).catch((e) => toast(errMsg(e), 'error')),
    [toast],
  )

  const forward = useCallback(async () => {
    if (!item || busy.current) return
    busy.current = true
    try {
      const edited = edits[item.id]
      await api.forward(item.id, edited !== undefined && edited !== item.raw ? edited : '', item.kind === 'request' && interceptResp)
      setInterceptResp(false)
    } catch (e) {
      toast(errMsg(e), 'error')
    } finally {
      busy.current = false
    }
  }, [item, edits, interceptResp, toast])

  const drop = useCallback(async () => {
    if (!item) return
    try {
      await api.drop(item.id)
    } catch (e) {
      toast(errMsg(e), 'error')
    }
  }, [item, toast])

  const toRepeater = useCallback(() => {
    if (!item || item.kind !== 'request') return
    openRepeater({ name: item.host, host: item.host, port: item.port, tls: item.tls, raw: text })
  }, [item, text, openRepeater])

  useEffect(() => {
    if (view !== 'proxy') return
    const onKey = (e: KeyboardEvent) => {
      if (!e.ctrlKey || e.altKey) return
      const k = e.key.toLowerCase()
      if (k === 'f') { e.preventDefault(); forward() }
      else if (k === 'd') { e.preventDefault(); drop() }
      else if (k === 'i') { e.preventDefault(); toggle(!reqOn, respOn) }
      else if (k === 'r') { e.preventDefault(); toRepeater() }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [view, forward, drop, toggle, toRepeater, reqOn, respOn])

  return (
    <div className="proxy-view">
      <div className="toolbar">
        <button className={`intercept-btn ${reqOn ? 'on' : ''}`} onClick={() => toggle(!reqOn, respOn)} title="Ctrl+I">
          <span className="dot" /> Intercept is {reqOn ? 'on' : 'off'}
        </button>
        <label className="check" title="Also pause responses">
          <input type="checkbox" checked={respOn} onChange={(e) => toggle(reqOn, e.target.checked)} /> Intercept responses
        </label>
        <span className="divider" />
        <button className="primary" disabled={!item} onClick={forward} title="Ctrl+F">Forward</button>
        <button className="danger" disabled={!item} onClick={drop} title="Ctrl+D">Drop</button>
        <button disabled={!items.length} onClick={() => api.forwardAll()}>Forward all ({items.length})</button>
        <label className="check" title="Pause the response to this request">
          <input type="checkbox" disabled={item?.kind !== 'request'} checked={interceptResp} onChange={(e) => setInterceptResp(e.target.checked)} />
          Intercept response to this request
        </label>
        <span className="spacer" />
        <button disabled={item?.kind !== 'request'} onClick={toRepeater} title="Ctrl+R">Send to Repeater</button>
        <button onClick={() => api.launchBrowser().catch((e) => toast(errMsg(e), 'error'))}>Open Browser</button>
      </div>

      {items.length === 0 ? (
        <EmptyState reqOn={reqOn} />
      ) : (
        <Split dir="h" initial={0.28} storageKey="proxy" stackBelow={700}>
          <div className="queue">
            <div className="pane-header"><span className="pane-title">Paused ({items.length})</span></div>
            <div className="queue-list">
              {items.map((it) => (
                <button key={it.id} className={`queue-item ${it.id === selected ? 'sel' : ''}`} onClick={() => setSelected(it.id)}>
                  <span className={`kind ${it.kind}`}>{it.kind === 'request' ? 'REQ' : 'RESP'}</span>
                  <span className="m">{it.method}</span>
                  {it.kind === 'response' && <span className="st">{it.status}</span>}
                  <span className="u" title={it.url}>{it.url}</span>
                  {it.clientProto === 'HTTP/2' && <ProtoChip client={it.clientProto} />}
                  <span className="t">{fmtTime(it.time)}</span>
                  {edits[it.id] !== undefined && edits[it.id] !== it.raw && <span className="edited">edited</span>}
                </button>
              ))}
            </div>
          </div>
          <div className="intercept-editor">
            {item && (
              <WithInspector id="proxy" inspector={(close) => {
                const edit = { raw: text, onChange: (v: string) => setEdits((e) => ({ ...e, [item.id]: v })), scheme: (item.tls ? 'https' : 'http') as 'https' | 'http' }
                return (
                  <Inspector
                    link={link}
                    messageKey={item.id}
                    onClose={close}
                    request={item.kind === 'request' ? edit : item.request ? { raw: item.request, scheme: edit.scheme, note: 'Headers only: the request has already been sent.' } : null}
                    response={item.kind === 'response' ? edit : null}
                    protocols={protocols}
                  />
                )
              }}>
                <MessageEditor
                  raw={text}
                  onChange={(v) => setEdits((e) => ({ ...e, [item.id]: v }))}
                  onSubmit={forward}
                  prefKey="proxy"
                  onSelectRaw={item.kind === 'request' ? link.selectRequest : link.selectResponse}
                  locate={item.kind === 'request' ? link.locate.request : link.locate.response}
                  title={
                    <>
                      {item.kind === 'response' ? 'Response from ' : 'Request to '}
                      <span className="mono">{`${item.tls ? 'https' : 'http'}://${item.host}:${item.port}`}</span>
                      {protocols && (item.kind === 'request'
                        ? <ProtoChip client={protocols.client} upstream={protocols.upstream} />
                        : <>
                            <span className="proto-chip" title="The response is shown as the server sent it">from server: {protoOfRaw(text) || protocols.upstream}</span>
                            {protocols.client && protocols.client !== (protoOfRaw(text) || protocols.upstream) && (
                              <span className="proto-chip h2" title="Version of the client's connection to LightProxy">to client: {protocols.client}</span>
                            )}
                          </>)}
                    </>
                  }
                  actions={edits[item.id] !== undefined && edits[item.id] !== item.raw && (
                    <button className="link" onClick={() => setEdits((e) => { const n = { ...e }; delete n[item.id]; return n })}>Revert edits</button>
                  )}
                />
              </WithInspector>
            )}
          </div>
        </Split>
      )}
    </div>
  )
}

function EmptyState({ reqOn }: { reqOn: boolean }) {
  const { status, toast } = useApp()
  return (
    <div className="empty-state">
      <div className="card">
        <h2>{reqOn ? 'Waiting for traffic…' : 'Interception is off'}</h2>
        <p className="muted">
          {reqOn
            ? 'Requests passing through the proxy will pause here so you can inspect, edit, forward or drop them.'
            : 'Traffic flows straight through and is recorded in HTTP History. Turn interception on to pause requests.'}
        </p>
        <ol className="steps">
          <li>
            Point your browser at <code>{status?.proxyAddr ?? '127.0.0.1:8080'}</code>, or click
            <button className="primary inline" onClick={() => api.launchBrowser().catch((e) => toast(errMsg(e), 'error'))}>Open Browser</button>
            for a pre-configured Chromium that needs no setup.
          </li>
          <li>
            For HTTPS in your own browser, install the CA certificate: visit <code>http://lightproxy/</code> through the proxy or
            <button className="inline" onClick={() => api.exportCA().then((p) => p && toast('Saved ' + p, 'ok')).catch((e) => toast(errMsg(e), 'error'))}>Export CA…</button>
          </li>
          <li>Keyboard: <kbd>Ctrl</kbd>+<kbd>I</kbd> toggle · <kbd>Ctrl</kbd>+<kbd>F</kbd> forward · <kbd>Ctrl</kbd>+<kbd>D</kbd> drop · <kbd>Ctrl</kbd>+<kbd>R</kbd> to Repeater</li>
        </ol>
      </div>
    </div>
  )
}


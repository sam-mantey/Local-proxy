import { useCallback, useDeferredValue, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { api, errMsg } from '../lib/api'
import { useApp } from '../lib/store'
import { getPref, setPref } from '../lib/prefs'
import type { MessageView } from '../lib/types'
import { TRANSFORMS, decodings, utf8Length } from '../lib/codec'
import { header, itemsAt, locatable, parseMessage, type BodyInfo, type Param, type ParsedMessage, type Span, type StructNode } from '../lib/httpparse'
import {
  EditError, addHeader, addParam, defaultEncode, encodeLabel, encodeValue, removeHeader, removeParam, setAttr, setHeader,
  setParam, transformSpan, type Attr,
} from '../lib/httpedit'
import { fmtBytes, normProto } from '../lib/http'
import { headBounds } from '../lib/msgview'
import type { Locate } from './MessageEditor'
import { ChevronIcon, CloseIcon } from './Icons'
import { Split } from './Split'

type Side = 'request' | 'response'

export interface InspectorSide {
  /** The message as currently shown/edited (CRLF preserved). */
  raw: string | null
  /** Present when this message may be edited (Repeater, intercepted traffic). */
  onChange?: (raw: string) => void
  /** Backend facts about a captured message (wire size, decoding). */
  meta?: MessageView | null
  scheme?: 'http' | 'https'
  /** Shown when the message is partial, e.g. "Headers only". */
  note?: string
}

/** Selection and locate state shared by a view's editors and its Inspector. */
export function useInspectorLink() {
  const [selection, setSelection] = useState<{ side: Side; span: Span } | null>(null)
  const [locate, setLocate] = useState<{ request: Locate | null; response: Locate | null }>({ request: null, response: null })
  const seq = useRef(0)
  const selectRequest = useCallback((span: Span) => setSelection({ side: 'request', span }), [])
  const selectResponse = useCallback((span: Span) => setSelection({ side: 'response', span }), [])
  const doLocate = useCallback((side: Side, span: Span) => {
    seq.current++
    setLocate((l) => ({ ...l, [side]: { span, seq: seq.current } }))
  }, [])
  const clear = useCallback(() => setSelection(null), [])
  return { selection, selectRequest, selectResponse, locate, doLocate, clear }
}
export type InspectorLink = ReturnType<typeof useInspectorLink>

/** Protocol info of a recorded flow. */
export function protocolsOfFlow(f: { source: string; clientProto: string; upstreamProto: string }): ProtocolInfo {
  return { kind: f.source === 'proxy' ? 'proxy' : 'repeater', client: f.clientProto ?? '', upstream: f.upstreamProto ?? '' }
}

/**
 * HTTP versions of the two connections an exchange used. A proxy can
 * negotiate different versions with the client and with the server, so they
 * are reported separately and never inferred from each other.
 */
export interface ProtocolInfo {
  /** 'proxy': captured traffic (client → LightProxy → server). 'repeater': a request written in Repeater/MCP. */
  kind: 'proxy' | 'repeater'
  /** Client → LightProxy (proxy), or the version the request is written in (repeater). '' = unknown. */
  client: string
  /** LightProxy → server. '' = nothing sent (yet), or unknown. */
  upstream: string
  /** For messages not sent yet: the upstream version is what it will be sent as. */
  pending?: boolean
}

interface Props {
  request?: InspectorSide | null
  response?: InspectorSide | null
  link: InspectorLink
  /** Changes when a different message is shown; resets forms and selection. */
  messageKey: string | number
  onClose: () => void
  /** Explains why messages are read-only here, e.g. in HTTP History. */
  readOnlyHint?: string
  /** Connection-level HTTP versions (not derivable from the message text alone). */
  protocols?: ProtocolInfo | null
}

const SECTION_DEFAULTS: Record<string, boolean> = {
  sel: true, 'request:attrs': true, 'request:query': true, 'request:body-params': true, 'request:cookies': true,
  'request:headers': true, 'request:body': false, 'response:attrs': true, 'response:headers': true,
  'response:cookies': true, 'response:body': true, conn: true,
}

interface Editing {
  side: Side
  key: string // row id, or 'new:<section>'
  name: string
  value: string
  encode: boolean
  error: string
}

/** Structured view of the selected request and response, with editing for editable messages. */
export function Inspector({ request, response, link, messageKey, onClose, readOnlyHint, protocols }: Props) {
  const { toast } = useApp()
  const [open, setOpen] = useState<Record<string, boolean>>(() => ({ ...SECTION_DEFAULTS, ...getPref<Record<string, boolean>>('inspector.sections', {}) }))
  const [editing, setEditing] = useState<Editing | null>(null)
  const [focus, setFocus] = useState<{ side: Side; id: string } | null>(null)
  // Inspector edits can be undone (the editor's own Ctrl+Z only covers typing).
  const [undo, setUndo] = useState<{ side: Side; before: string; after: string; what: string }[]>([])
  const bodyRef = useRef<HTMLDivElement>(null)

  const toggle = (id: string) => setOpen((o) => {
    const n = { ...o, [id]: !o[id] }
    setPref('inspector.sections', n)
    return n
  })

  // Parse lazily so typing in a large message stays responsive.
  const reqRaw = useDeferredValue(request?.raw ?? null)
  const respRaw = useDeferredValue(response?.raw ?? null)
  const req = useMemo(() => (reqRaw !== null ? parseMessage(reqRaw, 'request') : null), [reqRaw])
  const resp = useMemo(() => (respRaw !== null ? parseMessage(respRaw, 'response') : null), [respRaw])

  // A different message: close forms and forget the old selection.
  const clearLink = link.clear
  useEffect(() => { setEditing(null); setFocus(null); setUndo([]); clearLink() }, [messageKey, clearLink])

  // Items under the editor selection (offsets are always in current coordinates).
  const sel = link.selection
  const selSide = sel ? (sel.side === 'request' ? request : response) : null
  const selRaw = selSide?.raw ?? null
  const selValid = !!sel && selRaw !== null && sel.span[1] <= selRaw.length
  const linked = useMemo(() => {
    if (!selValid || !sel) return new Set<string>()
    const p = sel.side === 'request' ? req : resp
    if (!p) return new Set<string>()
    return new Set(itemsAt(locatable(p), sel.span[0], sel.span[1]).map((id) => `${sel.side}:${id}`))
  }, [sel, selValid, req, resp])

  // Scroll the first linked row into view.
  useLayoutEffect(() => {
    if (!linked.size) return
    const el = bodyRef.current?.querySelector('.irow.linked')
    if (el) (el as HTMLElement).scrollIntoView({ block: 'nearest' })
  }, [linked])

  const sideOf = (s: Side) => (s === 'request' ? request : response)

  /** Run an edit against the current message; on success highlight what changed. */
  const apply = (side: Side, op: (raw: string) => string, what = 'edit'): boolean => {
    const s = sideOf(side)
    if (!s?.raw || !s.onChange) return false
    try {
      const out = op(s.raw)
      if (out !== s.raw) {
        const before = s.raw
        setUndo((u) => [...u.slice(-49), { side, before, after: out, what }])
        s.onChange(out)
        link.clear() // offsets of the old selection no longer apply
        link.doLocate(side, changedSpan(s.raw, out))
      }
      return true
    } catch (e) {
      const msg = e instanceof EditError ? e.message : errMsg(e)
      if (editing) setEditing({ ...editing, error: msg })
      else toast(msg, 'error')
      return false
    }
  }

  const locate = (side: Side, id: string, span: Span) => {
    setFocus({ side, id })
    link.doLocate(side, span)
  }

  const copy = (t: string) => api.clipboard(t).then(() => toast('Copied', 'ok')).catch((e) => toast(errMsg(e), 'error'))

  const ctx: Ctx = { open, toggle, editing, setEditing, apply, locate, linked, focus, copy }

  // Undo is offered only while the message is still exactly as the edit left it.
  const last = undo[undo.length - 1]
  const canUndo = !!last && sideOf(last.side)?.raw === last.after
  const doUndo = () => {
    if (!last || !canUndo) return
    const s = sideOf(last.side)
    s?.onChange?.(last.before)
    setUndo((u) => u.slice(0, -1))
    setEditing(null)
    link.clear()
    link.doLocate(last.side, changedSpan(last.after, last.before))
  }

  return (
    <div className="inspector">
      <div className="pane-header insp-head">
        <span className="pane-title">Inspector</span>
        <span className="spacer" />
        {canUndo && <button className="small" onClick={doUndo} title={`Undo the last Inspector change (${last.what})`}>Undo {last.what}</button>}
        <button className="icon-only" onClick={onClose} title="Hide the Inspector"><CloseIcon /></button>
      </div>
      <div className="insp-body" ref={bodyRef}>
        {readOnlyHint && <div className="insp-hint">{readOnlyHint}</div>}
        {selValid && sel && selSide && selRaw !== null && (
          <SelectionSection side={sel.side} span={sel.span} raw={selRaw} editable={!!selSide.onChange} ctx={ctx}
            onTransform={(id) => {
              const t = TRANSFORMS.find((x) => x.id === id)!
              apply(sel.side, (raw) => transformSpan(raw, sel.span[0], sel.span[1], t.apply).raw, t.short)
            }} />
        )}
        {!request && !response && <div className="empty">Select a request to inspect it.</div>}
        {protocols && (request || response) && <ConnectionSection info={protocols} req={req} resp={resp} ctx={ctx} />}
        {request && (request.raw === null ? null : req ? <RequestSections side={request} p={req} ctx={ctx} /> : null)}
        {response && (response.raw === null ? null : resp ? <ResponseSections side={response} p={resp} ctx={ctx} protocols={protocols} /> : null)}
      </div>
    </div>
  )
}

/**
 * Span of the text that differs between two versions (for highlighting an
 * edit). When the body changed, only the body edit is highlighted, not the
 * Content-Length update that came with it.
 */
function changedSpan(a: string, b: string): Span {
  const ba = headBounds(a).bodyStart, bb = headBounds(b).bodyStart
  const bodyA = a.slice(ba), bodyB = b.slice(bb)
  if (bodyA !== bodyB && a.slice(0, ba) !== b.slice(0, bb)) {
    const [s, e] = diffSpan(bodyA, bodyB)
    return [bb + s, bb + e]
  }
  return diffSpan(a, b)
}

function diffSpan(a: string, b: string): Span {
  let s = 0
  const max = Math.min(a.length, b.length)
  while (s < max && a.charCodeAt(s) === b.charCodeAt(s)) s++
  let e = 0
  while (e < max - s && a.charCodeAt(a.length - 1 - e) === b.charCodeAt(b.length - 1 - e)) e++
  return [s, Math.max(s, b.length - e)]
}

interface Ctx {
  open: Record<string, boolean>
  toggle: (id: string) => void
  editing: Editing | null
  setEditing: (e: Editing | null) => void
  apply: (side: Side, op: (raw: string) => string, what?: string) => boolean
  locate: (side: Side, id: string, span: Span) => void
  linked: Set<string>
  focus: { side: Side; id: string } | null
  copy: (t: string) => void
}

function Section({ id, title, count, ctx, actions, children, empty, hot }: {
  id: string; title: string; count?: number; ctx: Ctx; actions?: React.ReactNode; children?: React.ReactNode; empty?: string
  /** Contains the item under the editor selection: shown open. */
  hot?: boolean
}) {
  const isOpen = ctx.open[id] || !!hot
  return (
    <div className={`isec ${isOpen ? 'open' : ''}`}>
      <div className="isec-head" onClick={() => ctx.toggle(id)}>
        <ChevronIcon open={isOpen} />
        <span className="isec-title">{title}</span>
        {count !== undefined && <span className="isec-count">{count.toLocaleString()}</span>}
        <span className="spacer" />
        <span onClick={(e) => e.stopPropagation()} className="isec-actions">{actions}</span>
      </div>
      {isOpen && <div className="isec-body">{count === 0 && empty ? <div className="insp-empty">{empty}</div> : children}</div>}
    </div>
  )
}

// ---------- connection ----------

const UNKNOWN_PROTO = 'not recorded'

/** The HTTP version of each connection, and whether LightProxy translated between them. */
function ConnectionSection({ info, req, resp, ctx }: { info: ProtocolInfo; req: ParsedMessage | null; resp: ParsedMessage | null; ctx: Ctx }) {
  const reqText = normProto(req?.proto?.text)
  const respText = normProto(resp?.proto?.text)
  const client = info.client || ''
  const upstream = info.upstream || ''
  const translated = !!client && !!upstream && client !== upstream
  const rows: [string, string, string?][] = info.kind === 'proxy'
    ? [
        ['Client → LightProxy', client || UNKNOWN_PROTO],
        [info.pending ? 'LightProxy → server (will use)' : 'LightProxy → server', upstream || (info.pending ? '' : 'not sent')],
      ]
    : [
        ['Request written as', reqText || client || UNKNOWN_PROTO],
        [info.pending ? 'Will be sent as' : 'Sent to server as', upstream || (info.pending ? '' : 'not sent')],
      ]
  if (respText) rows.push(['Server responded with', respText])
  return (
    <Section id="conn" title="Connection" ctx={ctx}>
      <table className="insp-kv conn">
        <tbody>{rows.filter((r) => r[1]).map(([k, v]) => <tr key={k}><th>{k}</th><td className="mono">{v}</td></tr>)}</tbody>
      </table>
      {translated && (
        <div className="insp-hint conn-note">
          {info.kind === 'proxy'
            ? <>LightProxy {info.pending ? 'will translate' : 'translated'} this {client} request to {upstream} for the server (its upstream connections use HTTP/1.1).
                The request is shown as the client sent it{resp ? ', the response as the server sent it' : ''}.</>
            : <>LightProxy's upstream connections use HTTP/1.1, so this {client} request {info.pending ? 'will be' : 'was'} translated to {upstream}: pseudo-headers removed, :authority sent as Host, cookies joined.</>}
        </div>
      )}
      {info.kind === 'proxy' && !client && <div className="insp-hint conn-note">This flow was recorded without connection details.</div>}
    </Section>
  )
}

// ---------- request ----------

function RequestSections({ side, p, ctx }: { side: InspectorSide; p: ParsedMessage; ctx: Ctx }) {
  const editable = !!side.onChange
  const s: Side = 'request'
  // HTTP/2 names the target with :authority and :scheme instead of Host.
  const isH2 = normProto(p.proto?.text) === 'HTTP/2'
  const host = header(p, 'host') ?? header(p, ':authority')
  const pseudoScheme = header(p, ':scheme')
  const url = useMemo(() => {
    const t = p.target?.text ?? ''
    if (/^https?:\/\//i.test(t)) return t
    return host ? `${pseudoScheme?.value ?? side.scheme ?? 'http'}://${host.value}${t}` : ''
  }, [p, host, pseudoScheme, side.scheme])
  const bodyKinds = [...new Set(p.bodyParams.map((x) => x.kind))]
  const bodyAdd = editable && (p.bodyInfo.format === 'none' || p.bodyInfo.format === 'form' || p.bodyInfo.format === 'json' || p.bodyInfo.format === 'multipart')
  const MAX = 500
  return (
    <>
      {p.warnings.length > 0 && (
        <div className="insp-warn">{p.warnings.slice(0, 5).map((w, i) => <div key={i}>{w}</div>)}{p.warnings.length > 5 && <div>…and {p.warnings.length - 5} more</div>}</div>
      )}
      <Section id="request:attrs" title="Request attributes" ctx={ctx} hot={hot(ctx, s, ['attr:method', 'attr:target', 'attr:proto'])}>
        <AttrRow side={s} id="attr:method" label={isH2 ? 'Method (:method)' : 'Method'} value={p.method?.text ?? ''} span={p.method?.span ?? p.startLine} attr="method" editable={editable} ctx={ctx} />
        <AttrRow side={s} id="attr:target" label={isH2 ? 'Path (:path)' : 'Path'} value={p.target?.text ?? ''} span={p.target?.span ?? p.startLine} attr="target" editable={editable} ctx={ctx} />
        <AttrRow side={s} id="attr:proto" label="Protocol" value={p.proto?.text ?? ''} span={p.proto?.span ?? p.startLine} attr="proto" editable={editable} ctx={ctx} />
        {pseudoScheme && <AttrRow side={s} id={`h:${pseudoScheme.index}`} label="Scheme (:scheme)" value={pseudoScheme.value} span={[pseudoScheme.line[0], pseudoScheme.valueSpan[1]]} editable={false} ctx={ctx} />}
        <AttrRow side={s} id={host ? `h:${host.index}` : 'attr:host'} label={host?.name === ':authority' ? 'Authority (:authority)' : 'Host'} value={host?.value ?? ''} span={host ? [host.line[0], host.valueSpan[1]] : p.startLine} attr="host" editable={editable} ctx={ctx} />
        {url && <AttrRow side={s} id="attr:url" label="URL" value={url} span={p.target?.span ?? p.startLine} editable={false} ctx={ctx} />}
      </Section>
      <Section id="request:query" title="Query parameters" count={p.query.length} ctx={ctx} empty="No query string." hot={hot(ctx, s, p.query.map((x) => x.id))}
        actions={editable && <AddButton ctx={ctx} side={s} section="query" />}>
        {ctx.editing?.side === s && ctx.editing.key === 'new:query' && <ItemForm ctx={ctx} kind="query" onApply={(e) => ctx.apply(s, (raw) => addParam(raw, 'request', 'query', e), 'add')} adding />}
        {p.query.slice(0, MAX).map((x) => <ParamRow key={x.id} side={s} x={x} editable={editable} ctx={ctx} />)}
        {p.query.length > MAX && <div className="insp-empty">{p.query.length - MAX} more not shown.</div>}
      </Section>
      <Section id="request:body-params" title={`Body parameters${bodyKinds.length ? ' · ' + bodyKinds.map(kindLabel).join(', ') : ''}`} count={p.bodyParams.length} ctx={ctx} hot={hot(ctx, s, p.bodyParams.map((x) => x.id))}
        empty={p.bodyInfo.error || (p.bodyInfo.format === 'none' ? 'No body.' : `No parameters in this ${formatLabel(p.bodyInfo.format)} body.`)}
        actions={bodyAdd && <AddButton ctx={ctx} side={s} section="body" />}>
        {ctx.editing?.side === s && ctx.editing.key === 'new:body' && (
          <ItemForm ctx={ctx} kind={p.bodyInfo.format === 'json' ? 'json' : p.bodyInfo.format === 'multipart' ? 'multipart' : 'form'} adding
            onApply={(e) => ctx.apply(s, (raw) => addParam(raw, 'request', 'body', e), 'add')} />
        )}
        {p.bodyInfo.error && p.bodyParams.length > 0 && <div className="insp-warn">{p.bodyInfo.error}</div>}
        {p.bodyParams.slice(0, MAX).map((x) => <ParamRow key={x.id} side={s} x={x} editable={editable} ctx={ctx} />)}
        {p.bodyParams.length > MAX && <div className="insp-empty">{p.bodyParams.length - MAX} more not shown.</div>}
      </Section>
      <Section id="request:cookies" title="Request cookies" count={p.cookies.length} ctx={ctx} empty="No Cookie header." hot={hot(ctx, s, p.cookies.map((x) => x.id))}
        actions={editable && <AddButton ctx={ctx} side={s} section="cookie" />}>
        {ctx.editing?.side === s && ctx.editing.key === 'new:cookie' && <ItemForm ctx={ctx} kind="cookie" adding onApply={(e) => ctx.apply(s, (raw) => addParam(raw, 'request', 'cookie', e), 'add')} />}
        {p.cookies.map((x) => <ParamRow key={x.id} side={s} x={x} editable={editable} ctx={ctx} />)}
      </Section>
      <HeadersSection side={s} p={p} editable={editable} ctx={ctx} />
      <BodySection side={s} p={p} meta={side.meta} note={side.note} ctx={ctx} />
    </>
  )
}

// ---------- response ----------

function ResponseSections({ side, p, ctx, protocols }: { side: InspectorSide; p: ParsedMessage; ctx: Ctx; protocols?: ProtocolInfo | null }) {
  const editable = !!side.onChange
  const s: Side = 'response'
  // The response text is as the server sent it; say so when the client got it over another version.
  const fromServer = normProto(p.proto?.text)
  const delivered = protocols?.kind === 'proxy' && protocols.client && fromServer && protocols.client !== fromServer ? protocols.client : ''
  return (
    <>
      {p.warnings.length > 0 && <div className="insp-warn">{p.warnings.slice(0, 5).map((w, i) => <div key={i}>{w}</div>)}</div>}
      <Section id="response:attrs" title="Response attributes" ctx={ctx} hot={hot(ctx, s, ['attr:status', 'attr:reason', 'attr:proto'])}>
        <AttrRow side={s} id="attr:status" label="Status code" value={p.status?.text ?? ''} span={p.status?.span ?? p.startLine} attr="status" editable={editable} ctx={ctx} />
        <AttrRow side={s} id="attr:reason" label="Reason phrase" value={p.reason?.text ?? ''} span={p.reason?.span ?? p.startLine} attr="reason" editable={editable} ctx={ctx} />
        <AttrRow side={s} id="attr:proto" label={delivered ? 'HTTP version (from server)' : 'HTTP version'} value={p.proto?.text ?? ''} span={p.proto?.span ?? p.startLine} attr="proto" editable={editable} ctx={ctx} />
        {delivered && <AttrRow side={s} id="attr:delivered" label="Delivered to client as" value={delivered} span={p.proto?.span ?? p.startLine} editable={false} ctx={ctx} />}
      </Section>
      <HeadersSection side={s} p={p} editable={editable} ctx={ctx} />
      <Section id="response:cookies" title="Response cookies" count={p.setCookies.length} ctx={ctx} empty="No Set-Cookie headers." hot={hot(ctx, s, p.setCookies.map((c) => c.id))}>
        {p.setCookies.map((c) => <SetCookieRow key={c.id} c={c} ctx={ctx} />)}
      </Section>
      <BodySection side={s} p={p} meta={side.meta} note={side.note} ctx={ctx} />
    </>
  )
}

// ---------- shared sections ----------

function HeadersSection({ side, p, editable, ctx }: { side: Side; p: ParsedMessage; editable: boolean; ctx: Ctx }) {
  const title = side === 'request' ? 'Request headers' : 'Response headers'
  return (
    <Section id={`${side}:headers`} title={title} count={p.headers.length} ctx={ctx} empty="No headers." hot={hot(ctx, side, p.headers.map((h) => `h:${h.index}`))}
      actions={editable && <AddButton ctx={ctx} side={side} section="header" />}>
      {ctx.editing?.side === side && ctx.editing.key === 'new:header' && (
        <ItemForm ctx={ctx} kind="header" adding onApply={(e) => ctx.apply(side, (raw) => addHeader(raw, side, e.name, e.value), 'add')} />
      )}
      {p.headers.map((h) => {
        const id = `h:${h.index}`
        const key = `${side}:${id}`
        const isEditing = ctx.editing?.side === side && ctx.editing.key === id
        return (
          <Row key={key} side={side} id={id} name={h.malformed ? '(not a header)' : h.name} value={h.malformed ? h.name : h.value}
            span={[h.line[0], h.valueSpan[1]]} ctx={ctx} warn={h.malformed}
            canEdit={editable} canRemove={editable}
            onEdit={() => ctx.setEditing({ side, key: id, name: h.malformed ? '' : h.name, value: h.malformed ? h.name : h.value, encode: false, error: '' })}
            onRemove={() => ctx.apply(side, (raw) => removeHeader(raw, side, h.index), 'remove')}>
            {isEditing ? (
              <ItemForm ctx={ctx} kind="header" onApply={(e) => ctx.apply(side, (raw) => setHeader(raw, side, h.index, e.name, e.value, { name: h.name, value: h.value }))}
                onRemove={() => ctx.apply(side, (raw) => removeHeader(raw, side, h.index), 'remove')} />
            ) : (
              <Details value={h.value} ctx={ctx} />
            )}
          </Row>
        )
      })}
    </Section>
  )
}

function BodySection({ side, p, meta, note, ctx }: { side: Side; p: ParsedMessage; meta?: MessageView | null; note?: string; ctx: Ctx }) {
  const bi = p.bodyInfo
  const binary = meta?.isBinary || bi.format === 'binary'
  const rows: [string, React.ReactNode][] = []
  rows.push(['Format', binary ? 'Binary' : formatLabel(bi.format)])
  if (bi.contentType) rows.push(['Content-Type', bi.contentType])
  if (bi.charset) rows.push(['Charset', bi.charset])
  if (bi.boundary) rows.push(['Boundary', bi.boundary])
  if (meta) {
    rows.push(['Size on the wire', fmtBytesExact(meta.bodySize)])
    if (meta.encoding) rows.push(['Content-Encoding', `${meta.encoding} (shown decoded: ${fmtBytesExact(meta.decodedSize)})`])
  } else {
    rows.push(['Size', fmtBytesExact(bi.size)])
    if (bi.contentEncoding) rows.push(['Content-Encoding', bi.contentEncoding])
  }
  if (bi.declaredLength !== null) {
    const actual = meta ? meta.bodySize : bi.size
    const ok = bi.declaredLength === actual
    rows.push(['Content-Length', <span key="cl" className={ok ? '' : 'warn-text'}>{bi.declaredLength.toLocaleString()}{ok ? '' : ` — body is ${actual.toLocaleString()} bytes${side === 'request' ? ' (fixed on send if “Update Content-Length” is on)' : ''}`}</span>])
  }
  if (bi.transferEncoding) rows.push(['Transfer-Encoding', bi.transferEncoding])
  if (bi.lines > 1 && !binary) rows.push(['Lines', bi.lines.toLocaleString()])
  if (meta?.truncated) rows.push(['Display', 'Truncated for display'])
  const title = side === 'request' ? 'Request body' : 'Response body'
  const none = !p.body.length && !meta?.isBinary && !(meta && meta.bodySize > 0)
  return (
    <Section id={`${side}:body`} title={title} ctx={ctx}>
      {note && <div className="insp-empty">{note}</div>}
      {none ? <div className="insp-empty">No body.</div> : (
        <>
          <table className="insp-kv"><tbody>{rows.map(([k, v]) => <tr key={k}><th>{k}</th><td>{v}</td></tr>)}</tbody></table>
          {bi.error && <div className="insp-warn">{bi.error}</div>}
          {binary && <div className="insp-empty">Binary content is not shown as text. Its bytes are kept unchanged.</div>}
          {bi.tree && !binary && (
            <div className="itree">
              <TreeNode node={bi.tree} depth={0} side={side} ctx={ctx} initiallyOpen />
            </div>
          )}
        </>
      )}
    </Section>
  )
}

function TreeNode({ node, depth, side, ctx, initiallyOpen }: { node: StructNode; depth: number; side: Side; ctx: Ctx; initiallyOpen?: boolean }) {
  const [open, setOpen] = useState(!!initiallyOpen || depth < 1)
  const [limit, setLimit] = useState(200)
  const kids = node.children ?? []
  const has = kids.length > 0
  const summary = node.kind === 'object' ? `{${node.count ?? kids.length}}` : node.kind === 'array' ? `[${node.count ?? kids.length}]` : node.kind === 'element' && has ? `<${node.count ?? 0}>` : ''
  return (
    <div className="tnode-i">
      <div className={`trow-i k-${node.kind}`} style={{ paddingLeft: 4 + depth * 12 }}
        onClick={() => ctx.locate(side, `tree:${node.span[0]}`, node.span)} title="Click to locate in the Raw editor">
        <span className="twisty-i" onClick={(e) => { e.stopPropagation(); if (has) setOpen(!open) }}>{has && <ChevronIcon open={open} />}</span>
        <span className="tlabel-i">{node.label}</span>
        {node.value !== undefined && node.value !== '' && <span className="tvalue-i">{oneLine(node.value)}</span>}
        {summary && <span className="tsum-i">{summary}</span>}
      </div>
      {open && has && (
        <>
          {kids.slice(0, limit).map((c, i) => <TreeNode key={i} node={c} depth={depth + 1} side={side} ctx={ctx} />)}
          {kids.length > limit && <button className="link small tmore" style={{ marginLeft: 16 + depth * 12 }} onClick={() => setLimit(limit + 500)}>Show {Math.min(500, kids.length - limit)} more of {kids.length - limit}</button>}
        </>
      )}
    </div>
  )
}

// ---------- rows ----------

function Row({ side, id, name, value, span, ctx, canEdit, canRemove, onEdit, onRemove, badge, warn, children }: {
  side: Side; id: string; name: string; value: string; span: Span; ctx: Ctx
  canEdit: boolean; canRemove: boolean; onEdit: () => void; onRemove?: () => void; badge?: string; warn?: boolean; children?: React.ReactNode
}) {
  const key = `${side}:${id}`
  const expanded = (ctx.editing?.side === side && ctx.editing.key === id) || (ctx.focus?.side === side && ctx.focus.id === id && !canEdit)
  const linked = ctx.linked.has(key)
  return (
    <div className={`irow ${linked ? 'linked' : ''} ${expanded ? 'expanded' : ''} ${warn ? 'warn' : ''}`}>
      <div className="irow-main" onClick={() => {
        ctx.locate(side, id, span)
        if (canEdit && !(ctx.editing?.side === side && ctx.editing.key === id)) onEdit()
      }} title={canEdit ? 'Click to edit and locate in the Raw editor' : 'Click to locate in the Raw editor'}>
        <span className="iname">{name || <i className="muted">(empty)</i>}</span>
        <span className="ivalue">{oneLine(value)}</span>
        {badge && <span className="ibadge">{badge}</span>}
        {canRemove && onRemove && (
          <button className="irm" title="Remove" onClick={(e) => { e.stopPropagation(); onRemove() }}><CloseIcon /></button>
        )}
      </div>
      {expanded && <div className="irow-detail" onClick={(e) => e.stopPropagation()}>{children}</div>}
    </div>
  )
}

function ParamRow({ side, x, editable, ctx }: { side: Side; x: Param; editable: boolean; ctx: Ctx }) {
  const kind: Side = side
  const canEdit = editable && x.editable
  const badge = x.file ? 'file' : x.decoded ? 'decoded' : x.kind === 'json' && x.jsonType !== 'string' ? x.jsonType : undefined
  const isEditing = ctx.editing?.side === side && ctx.editing.key === x.id
  const displayValue = x.file ? `${x.file.filename} · ${fmtBytes(x.file.size)}${x.file.contentType ? ' · ' + x.file.contentType : ''}` : x.value
  return (
    <Row side={side} id={x.id} name={x.name} value={displayValue} span={x.span} ctx={ctx} badge={badge}
      canEdit={canEdit} canRemove={editable && x.removable}
      onEdit={() => ctx.setEditing({ side, key: x.id, name: x.name, value: x.value, encode: defaultEncode(x.kind, x.jsonType), error: '' })}
      onRemove={() => ctx.apply(side, (raw) => removeParam(raw, kind, x.id), 'remove')}>
      {isEditing ? (
        <ItemForm ctx={ctx} kind={x.kind} param={x}
          onApply={(e) => ctx.apply(side, (raw) => setParam(raw, kind, x.id, e, { rawName: x.rawName, rawValue: x.rawValue }))}
          onRemove={x.removable ? () => ctx.apply(side, (raw) => removeParam(raw, kind, x.id), 'remove') : undefined} />
      ) : (
        <Details value={x.value} raw={x.decoded ? x.rawValue : undefined} ctx={ctx} />
      )}
    </Row>
  )
}

function AttrRow({ side, id, label, value, span, attr, editable, ctx }: {
  side: Side; id: string; label: string; value: string; span: Span; attr?: Attr; editable: boolean; ctx: Ctx
}) {
  const canEdit = editable && !!attr
  const isEditing = ctx.editing?.side === side && ctx.editing.key === id
  return (
    <Row side={side} id={id} name={label} value={value} span={span} ctx={ctx} canEdit={canEdit} canRemove={false}
      onEdit={() => ctx.setEditing({ side, key: id, name: label, value, encode: false, error: '' })}>
      {isEditing && attr ? (
        <ItemForm ctx={ctx} kind="attr" fixedName={label} onApply={(e) => ctx.apply(side, (raw) => setAttr(raw, side, attr, e.value))} />
      ) : (
        <Details value={value} ctx={ctx} />
      )}
    </Row>
  )
}

function SetCookieRow({ c, ctx }: { c: ParsedMessage['setCookies'][number]; ctx: Ctx }) {
  const flags = c.attrs.map((a) => a.name.toLowerCase())
  return (
    <Row side="response" id={c.id} name={c.name} value={c.value} span={c.span} ctx={ctx} canEdit={false} canRemove={false} onEdit={() => {}}
      badge={c.attrs.length ? `${c.attrs.length} attr${c.attrs.length === 1 ? '' : 's'}` : undefined}>
      <Details value={c.value} ctx={ctx} />
      <table className="insp-kv attrs">
        <tbody>
          {c.attrs.map((a, i) => <tr key={i}><th>{a.name}</th><td>{a.value ?? <span className="muted">(flag)</span>}</td></tr>)}
          {!flags.includes('httponly') && <tr><th className="warn-text">HttpOnly</th><td className="muted">not set</td></tr>}
          {!flags.includes('secure') && <tr><th className="warn-text">Secure</th><td className="muted">not set</td></tr>}
          {!flags.includes('samesite') && <tr><th className="warn-text">SameSite</th><td className="muted">not set</td></tr>}
        </tbody>
      </table>
    </Row>
  )
}

/** Read-only details: full value, raw form and decodings, with copy buttons. */
function Details({ value, raw, ctx }: { value: string; raw?: string; ctx: Ctx }) {
  const decs = useMemo(() => (value.length < 100_000 ? decodings(value) : []), [value])
  return (
    <div className="idetails">
      <div className="idl"><span>Value</span><button className="link small" onClick={() => ctx.copy(value)}>Copy</button></div>
      <pre className="ival">{value || <span className="muted">(empty)</span>}</pre>
      {raw !== undefined && raw !== value && (
        <>
          <div className="idl"><span>As sent</span><button className="link small" onClick={() => ctx.copy(raw)}>Copy</button></div>
          <pre className="ival">{raw}</pre>
        </>
      )}
      {decs.map((d) => (
        <div key={d.label}>
          <div className="idl"><span>{d.label}</span><button className="link small" onClick={() => ctx.copy(d.text)}>Copy</button></div>
          <pre className="ival">{d.text}</pre>
        </div>
      ))}
    </div>
  )
}

type FormKind = Param['kind'] | 'header' | 'attr'

/** Edit form for a parameter, header, cookie or attribute. */
function ItemForm({ ctx, kind, param, adding, fixedName, onApply, onRemove }: {
  ctx: Ctx; kind: FormKind; param?: Param; adding?: boolean; fixedName?: string
  onApply: (e: { name: string; value: string; encode: boolean }) => boolean; onRemove?: () => void
}) {
  const ed = ctx.editing!
  const valRef = useRef<HTMLTextAreaElement>(null)
  const nameRef = useRef<HTMLInputElement>(null)
  const set = (patch: Partial<Editing>) => ctx.setEditing({ ...ed, ...patch, error: patch.error ?? '' })
  const encLabel = kind === 'header' || kind === 'attr' ? null : encodeLabel(kind)
  const renamable = adding || (param ? param.renamable : kind === 'header')
  const multiline = kind === 'multipart' || ed.value.includes('\n') || ed.value.length > 60
  useEffect(() => {
    const t = setTimeout(() => (adding || (kind === 'header' && !ed.name) ? nameRef.current : valRef.current)?.focus(), 0)
    return () => clearTimeout(t)
  }, []) // eslint-disable-line react-hooks/exhaustive-deps
  // Auto-size the value box.
  useLayoutEffect(() => {
    const t = valRef.current
    if (!t) return
    t.style.height = 'auto'
    t.style.height = Math.min(220, t.scrollHeight + 2) + 'px'
  }, [ed.value])

  let preview = ''
  let previewErr = ''
  if (kind !== 'header' && kind !== 'attr') {
    try {
      preview = encodeValue(kind as Param['kind'], ed.value, ed.encode, param?.xmlAttr)
    } catch (e) {
      previewErr = (e as Error).message
    }
  }

  const doTransform = (id: string) => {
    const t = TRANSFORMS.find((x) => x.id === id)!
    const el = valRef.current
    const s = el ? el.selectionStart : 0
    const e = el ? el.selectionEnd : 0
    const whole = s === e
    const src = whole ? ed.value : ed.value.slice(s, e)
    const out = t.apply(src)
    if (out === null) { set({ error: `Not valid input for ${t.label}.` }); return }
    const next = whole ? out : ed.value.slice(0, s) + out + ed.value.slice(e)
    set({ value: next })
    requestAnimationFrame(() => {
      if (!el) return
      el.focus()
      if (whole) el.setSelectionRange(0, out.length)
      else el.setSelectionRange(s, s + out.length)
    })
  }

  const submit = () => {
    if (onApply({ name: fixedName ?? ed.name, value: ed.value, encode: ed.encode })) ctx.setEditing(null)
  }
  const key = (e: React.KeyboardEvent) => {
    if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); ctx.setEditing(null) }
    // Enter applies a one-line value (Shift+Enter adds a line break);
    // in a multi-line value Enter is a line break and Ctrl+Enter applies.
    if (e.key !== 'Enter') return
    const inInput = (e.target as HTMLElement).tagName === 'INPUT'
    if (e.ctrlKey || e.metaKey || inInput || (!multiline && !e.shiftKey)) { e.preventDefault(); submit() }
  }

  return (
    <div className="iform" onKeyDown={key}>
      {!fixedName && (
        <label className="if-row">
          <span>Name</span>
          <input ref={nameRef} className="mono" value={ed.name} disabled={!renamable} spellCheck={false} onChange={(e) => set({ name: e.target.value })}
            title={renamable ? '' : 'This name is part of the body structure and cannot be renamed here'} />
        </label>
      )}
      <div className="if-row top">
        <span>{fixedName ?? 'Value'}</span>
        <textarea ref={valRef} className={`mono ${multiline ? '' : 'single'}`} value={ed.value} spellCheck={false} rows={multiline ? 2 : 1}
          onChange={(e) => set({ value: e.target.value })} />
      </div>
      <div className="if-tools">
        {TRANSFORMS.filter((t) => t.id !== 'url-enc-all').map((t) => (
          <button key={t.id} className="small" title={`${t.label} the selected part of the value (or all of it)`} onMouseDown={(e) => e.preventDefault()} onClick={() => doTransform(t.id)}>{t.short}</button>
        ))}
      </div>
      {encLabel && (
        <label className="check small if-enc" title="Off: the value is written exactly as typed">
          <input type="checkbox" checked={ed.encode} onChange={(e) => set({ encode: e.target.checked })} /> {encLabel}
        </label>
      )}
      {encLabel && !previewErr && <div className="if-preview"><span>Sent as</span><code>{preview === '' ? '(empty)' : oneLine(preview, 400)}</code></div>}
      {(ed.error || previewErr) && <div className="if-error">{ed.error || previewErr}</div>}
      <div className="if-buttons">
        {onRemove && <button className="small danger" onClick={onRemove}>Remove</button>}
        <span className="spacer" />
        <button className="small" onClick={() => ctx.setEditing(null)}>Cancel</button>
        <button className="small primary" onClick={submit} title={multiline ? 'Ctrl+Enter (Enter adds a line break)' : 'Enter (Shift+Enter adds a line break)'}>{adding ? 'Add' : 'Apply'}</button>
      </div>
    </div>
  )
}

function AddButton({ ctx, side, section }: { ctx: Ctx; side: Side; section: 'query' | 'body' | 'cookie' | 'header' }) {
  return (
    <button className="small" onClick={() => ctx.setEditing({ side, key: `new:${section}`, name: '', value: '', encode: section === 'query' || section === 'body', error: '' })}>Add</button>
  )
}

function SelectionSection({ side, span, raw, editable, ctx, onTransform }: {
  side: Side; span: Span; raw: string; editable: boolean; ctx: Ctx; onTransform: (id: string) => void
}) {
  const [s, e] = span
  const text = raw.slice(s, Math.min(e, s + 100_000))
  const decs = useMemo(() => (text ? decodings(text) : []), [text])
  if (s === e) return null
  return (
    <Section id="sel" title={`Selected text · ${side}`} count={e - s} ctx={ctx}>
      <div className="idetails">
        <div className="idl"><span>{utf8Length(raw.slice(s, e)).toLocaleString()} bytes</span><button className="link small" onClick={() => ctx.copy(raw.slice(s, e))}>Copy</button></div>
        <pre className="ival">{text.length > 2000 ? text.slice(0, 2000) + '…' : text}</pre>
        {decs.map((d) => (
          <div key={d.label}>
            <div className="idl"><span>{d.label}</span><button className="link small" onClick={() => ctx.copy(d.text)}>Copy</button></div>
            <pre className="ival">{d.text.length > 2000 ? d.text.slice(0, 2000) + '…' : d.text}</pre>
          </div>
        ))}
        {editable && (
          <div className="if-tools sel-tools">
            <span className="muted small">Replace selection:</span>
            {TRANSFORMS.filter((t) => t.id !== 'url-enc-all').map((t) => (
              <button key={t.id} className="small" title={`${t.label} the selected text in the message`} onClick={() => onTransform(t.id)}>{t.short}</button>
            ))}
          </div>
        )}
      </div>
    </Section>
  )
}

// ---------- helpers ----------

/** Whether one of these items is under the editor selection. */
function hot(ctx: Ctx, side: Side, ids: string[]): boolean {
  if (!ctx.linked.size) return false
  return ids.some((id) => ctx.linked.has(`${side}:${id}`))
}

function oneLine(s: string, max = 300): string {
  const t = s.length > max ? s.slice(0, max) + '…' : s
  return t.replace(/\r\n|\r|\n/g, '⏎').replace(/\t/g, '⇥')
}

function fmtBytesExact(n: number): string {
  return n < 1024 ? `${n} bytes` : `${fmtBytes(n)} (${n.toLocaleString()} bytes)`
}

function kindLabel(k: Param['kind']): string {
  return { query: 'query', form: 'form', multipart: 'multipart', json: 'JSON', xml: 'XML', cookie: 'cookie' }[k]
}

function formatLabel(f: BodyInfo['format']): string {
  return { none: 'None', json: 'JSON', xml: 'XML', html: 'HTML', form: 'URL-encoded form', multipart: 'Multipart form', text: 'Text', binary: 'Binary' }[f]
}

/**
 * Lays out a view's message editors with the Inspector to their right. The
 * Inspector can be hidden to a thin strip; its width and visibility are
 * remembered per view. In narrow windows it moves below the editors.
 */
export function WithInspector({ id, children, inspector }: {
  id: string
  children: React.ReactNode
  inspector: (close: () => void) => React.ReactNode
}) {
  const [open, setOpenState] = useState(() => getPref<boolean>('inspector.visible.' + id, true))
  const setOpen = (v: boolean) => {
    setOpenState(v)
    setPref('inspector.visible.' + id, v)
  }
  if (!open) {
    return (
      <div className="with-insp closed">
        <div className="with-insp-main">{children}</div>
        <button className="insp-strip" onClick={() => setOpen(true)} title="Show the Inspector">
          <span>Inspector</span>
        </button>
      </div>
    )
  }
  return (
    <div className="with-insp">
      <Split dir="h" initial={0.72} storageKey={'inspector-' + id} min={240} stackBelow={820}>
        <div className="with-insp-main">{children}</div>
        {inspector(() => setOpen(false))}
      </Split>
    </div>
  )
}

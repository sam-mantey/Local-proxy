import { useCallback, useEffect, useRef, useState } from 'react'
import { api, errMsg } from '../lib/api'
import { useApp } from '../lib/store'
import { getPref, setPref } from '../lib/prefs'
import { TRANSFORMS, utf8Length } from '../lib/codec'
import { fmtBytes } from '../lib/http'
import { applyViewEdit, prettyView, rawToView, rawView, spliceView, viewToRaw, type View } from '../lib/msgview'
import type { Span } from '../lib/httpparse'
import { HttpEditor, type HttpEditorHandle } from './HttpEditor'
import { ContextMenu, type MenuItem, type MenuState } from './ContextMenu'

export type EditorTab = 'pretty' | 'raw' | 'render'

/** A request to highlight a raw span; seq changes each time so repeats re-scroll. */
export interface Locate { span: Span; seq: number }

interface Props {
  /** The true message text (CRLF preserved). null shows emptyText. */
  raw: string | null
  /** Omit for read-only (captured traffic). */
  onChange?: (raw: string) => void
  title: React.ReactNode
  actions?: React.ReactNode
  meta?: React.ReactNode
  emptyText?: string
  /** Shown after the message in read-only views (e.g. "binary body omitted"). */
  note?: string
  /** False when raw is only part of the message (the backend truncated it). */
  complete?: boolean
  /** HTML body for the Render tab (read-only views). */
  html?: string | null
  /** Remembers the chosen tab per kind of editor. */
  prefKey: string
  placeholder?: string
  onSubmit?: () => void
  /** Selection (or caret) in raw offsets; null when the editor loses its text. */
  onSelectRaw?: (span: Span) => void
  locate?: Locate | null
}

interface ViewState { raw: string; tab: EditorTab; view: View }

const build = (raw: string, tab: EditorTab): View => (tab === 'pretty' ? prettyView(raw) : rawView(raw))

/**
 * Read-only views show at most this much text. WebKit takes seconds to lay
 * out multi-megabyte text (worst with long unbroken lines); the Inspector
 * still analyses the whole message, and "Copy full message" copies all of it.
 */
const READ_ONLY_LIMIT = 512 * 1024

/**
 * Message editor with Pretty and Raw tabs over one true message. Pretty wraps
 * long lines and re-indents JSON for display; Raw shows the exact message.
 * Edits in either tab change only the edited bytes of the message.
 */
export function MessageEditor({
  raw, onChange, title, actions, meta, emptyText, note, html, prefKey, placeholder, onSubmit, onSelectRaw, locate, complete = true,
}: Props) {
  const { toast } = useApp()
  const editable = !!onChange
  const [tab, setTabState] = useState<EditorTab>(() => {
    const t = getPref<string>('editor.tab.' + prefKey, editable ? 'raw' : 'pretty')
    return t === 'pretty' || t === 'raw' ? t : 'pretty'
  })
  const setTab = (t: EditorTab) => {
    setTabState(t)
    if (t !== 'render') setPref('editor.tab.' + prefKey, t)
  }
  const showRender = !editable && !!html
  const active: EditorTab = tab === 'render' && !showRender ? 'pretty' : tab
  const viewTab: EditorTab = active === 'render' ? 'raw' : active

  // The view is derived from raw, except right after our own edit: then the
  // view the user typed into is kept (their Pretty formatting stays put).
  const vs = useRef<ViewState | null>(null)
  if (raw !== null && (!vs.current || vs.current.raw !== raw || vs.current.tab !== viewTab)) {
    vs.current = { raw, tab: viewTab, view: build(raw, viewTab) }
  }
  const view = raw === null ? null : vs.current!.view
  const [, force] = useState(0)
  const edRef = useRef<HttpEditorHandle>(null)
  const [menu, setMenu] = useState<MenuState | null>(null)

  // Locating: highlight the span in the current tab (Render switches to Raw).
  // The highlight lasts until the message changes.
  const [mark, setMark] = useState<{ seq: number; raw: string } | null>(null)
  useEffect(() => {
    if (!locate || raw === null) return
    if (active === 'render') setTab('raw')
    setMark({ seq: locate.seq, raw })
  }, [locate?.seq]) // eslint-disable-line react-hooks/exhaustive-deps
  const markView = mark && view && locate && mark.raw === raw && mark.seq === locate.seq
    ? { s: rawToView(view, locate.span[0], 'start'), e: rawToView(view, locate.span[1], 'end'), seq: mark.seq }
    : null

  const commit = useCallback((text: string) => {
    if (!onChange || raw === null || !vs.current) return
    const r = applyViewEdit(raw, vs.current.view, text)
    if (r.raw === raw) return
    vs.current = { raw: r.raw, tab: viewTab, view: r.view }
    force((n) => n + 1)
    onChange(r.raw)
  }, [onChange, raw, viewTab])

  const reportSelect = useCallback((s: number, e: number) => {
    if (!onSelectRaw || !vs.current) return
    const v = vs.current.view
    const [rs, re] = viewToRaw(v, Math.min(s, v.text.length), Math.min(e, v.text.length))
    onSelectRaw(s === e ? [rs, rs] : [rs, re])
  }, [onSelectRaw])

  const transform = useCallback((id: string, s: number, e: number) => {
    if (!onChange || raw === null || !vs.current || s === e) return
    const t = TRANSFORMS.find((x) => x.id === id)!
    const out = t.apply(vs.current.view.text.slice(s, e))
    if (out === null) { toast(`The selection is not valid input for ${t.label}`, 'error'); return }
    const r = spliceView(raw, vs.current.view, s, e, out)
    vs.current = { raw: r.raw, tab: viewTab, view: r.view }
    force((n) => n + 1)
    onChange(r.raw)
    requestAnimationFrame(() => edRef.current?.select(s, s + out.length, true))
  }, [onChange, raw, viewTab, toast])

  const openMenu = (e: React.MouseEvent, s: number, end: number) => {
    if (!view) return
    const sel = view.text.slice(s, end)
    const items: MenuItem[] = [
      { label: 'Copy', hint: 'Ctrl+C', onClick: () => api.clipboard(sel).catch((err) => toast(errMsg(err), 'error')) },
      {
        label: complete ? 'Copy full message' : 'Copy loaded part of the message',
        onClick: () => raw !== null && api.clipboard(raw).then(() => toast(complete ? 'Copied the full message' : 'Copied the loaded part', 'ok')).catch((err) => toast(errMsg(err), 'error')),
      },
    ]
    if (editable && s !== end) {
      items.push({ separator: true })
      for (const t of TRANSFORMS) {
        items.push({ label: `${t.label} selection`, hint: t.id === 'url-enc' ? 'Ctrl+U' : t.id === 'url-dec' ? 'Ctrl+Alt+U' : undefined, onClick: () => transform(t.id, s, end) })
      }
    } else if (s !== end) {
      items.push({ separator: true })
      for (const t of TRANSFORMS.filter((x) => x.id.endsWith('-dec'))) {
        items.push({
          label: `Copy ${t.label}d`, // "Copy URL-decoded" etc.
          onClick: () => {
            const out = t.apply(sel)
            if (out === null) toast(`The selection is not valid input for ${t.label}`, 'error')
            else api.clipboard(out).then(() => toast('Copied', 'ok')).catch((err) => toast(errMsg(err), 'error'))
          },
        })
      }
    }
    setMenu({ x: e.clientX, y: e.clientY, items })
  }

  // Ctrl+U URL-encodes the selection; Ctrl+Alt+U decodes it. (Ctrl+Shift+U
  // also decodes where the desktop does not reserve it for Unicode input.)
  const onKey = useCallback((e: React.KeyboardEvent<HTMLTextAreaElement>, s: number, end: number) => {
    if (!editable || !e.ctrlKey || e.code !== 'KeyU' || s === end) return false
    transform(e.altKey || e.shiftKey ? 'url-dec' : 'url-enc', s, end)
    return true
  }, [editable, transform])

  const tabs: EditorTab[] = showRender ? ['pretty', 'raw', 'render'] : ['pretty', 'raw']
  const label = (t: EditorTab) => (t === 'pretty' ? 'Pretty' : t === 'raw' ? 'Raw' : 'Render')
  let text = view ? view.text : ''
  if (view && !editable) {
    let notes = note ?? ''
    if (text.length > READ_ONLY_LIMIT) {
      const cut = text.lastIndexOf('\n', READ_ONLY_LIMIT)
      const at = cut > READ_ONLY_LIMIT - 4096 ? cut : READ_ONLY_LIMIT
      notes = `[… display limited to the first ${fmtBytes(at)} for speed. Right-click → “${complete ? 'Copy full message' : 'Copy loaded part of the message'}” to copy all ${fmtBytes(utf8Length(raw ?? ''))}.]` + (notes ? '\n' + notes : '')
      text = text.slice(0, at)
    }
    if (notes) text += (text.endsWith('\n') ? '\n' : '\n\n') + notes
  }

  return (
    <div className="msg-viewer">
      <div className="pane-header">
        <span className="pane-title">{title}</span>
        <div className="seg">
          {tabs.map((t) => (
            <button key={t} className={active === t ? 'on' : ''} onClick={() => setTab(t)}
              title={t === 'pretty' ? 'Readable: long lines wrap and JSON is indented. The message itself is not changed.' : t === 'raw' ? 'The exact message' : 'Render the HTML (scripts disabled)'}>
              {label(t)}
            </button>
          ))}
        </div>
        {view?.reformatted && active === 'pretty' && <span className="muted small" title="Only the display is indented; edits change just the bytes you edit">JSON indented</span>}
        <span className="spacer" />
        {meta}
        {actions}
      </div>
      <div className="pane-body">
        {raw === null || !view ? (
          <div className="empty">{emptyText ?? 'Nothing selected'}</div>
        ) : active === 'render' ? (
          // Sandboxed: no scripts, no same-origin, so rendered pages cannot act.
          <iframe className="render" sandbox="" srcDoc={html ?? ''} title="render" />
        ) : (
          <HttpEditor
            ref={edRef}
            value={text}
            onChange={editable ? commit : undefined}
            readOnly={!editable}
            wrap={active === 'pretty'}
            placeholder={placeholder}
            onSubmit={onSubmit}
            mark={markView}
            onSelect={reportSelect}
            onContextMenu={openMenu}
            onKey={onKey}
          />
        )}
      </div>
      <ContextMenu menu={menu} onClose={() => setMenu(null)} />
    </div>
  )
}

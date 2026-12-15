import { useCallback, useEffect, useState } from 'react'
import { api, errMsg } from '../lib/api'
import {
  MIME_CATS, STATUS_CLASSES, hideAll, sameFilter, showAll, toBackend, type HistoryFilter,
} from '../lib/historyFilter'
import { Dialog } from './Dialog'

interface Props {
  applied: HistoryFilter
  matching: number
  total: number
  onApply: (f: HistoryFilter) => void
  onClose: () => void
}

const fmt = (n: number) => n.toLocaleString()

/** The HTTP History filter. Edits a draft; nothing changes until Apply. */
export function FilterDialog({ applied, matching, total, onApply, onClose }: Props) {
  const [draft, setDraft] = useState<HistoryFilter>(applied)
  const [scopeDefined, setScopeDefined] = useState<boolean | null>(null)
  const [listener, setListener] = useState('')
  const [preview, setPreview] = useState<{ n: number } | { error: string } | null>(null)
  const dirty = !sameFilter(draft, applied)
  const set = <K extends keyof HistoryFilter>(k: K, v: HistoryFilter[K]) => setDraft((d) => ({ ...d, [k]: v }))

  useEffect(() => {
    api.settings().then((s) => setListener(s.proxyAddr.split(':').pop() ?? '')).catch(() => {})
    api.scopeRules().then((r) => setScopeDefined(r.some((x) => x.enabled && x.mode === 'include'))).catch(() => setScopeDefined(false))
  }, [])

  // Live count of what the pending changes would show.
  useEffect(() => {
    if (!dirty) { setPreview(null); return }
    let stale = false
    const t = setTimeout(() => {
      api.history({ ...toBackend(draft), limit: 1 })
        .then((p) => !stale && setPreview({ n: p.total }))
        .catch((e) => !stale && setPreview({ error: errMsg(e) }))
    }, 250)
    return () => { stale = true; clearTimeout(t) }
  }, [draft, dirty])

  const invalid = preview !== null && 'error' in preview
  const apply = useCallback(() => { if (!invalid) onApply(draft) }, [draft, invalid, onApply])
  const applyClose = () => { if (!invalid) { onApply(draft); onClose() } }

  type BoolKey = 'inScope' | 'hideNoResponse' | 'paramsOnly' | 'regex' | 'caseSensitive' | 'negative' | 'notesOnly' | 'highlightedOnly'
  const check = (k: BoolKey, label: string, title?: string) => (
    <label className="check" title={title}>
      <input type="checkbox" checked={draft[k]} onChange={(e) => set(k, e.target.checked)} /> {label}
    </label>
  )

  return (
    <Dialog
      title="HTTP history filter"
      width={780}
      onClose={onClose}
      className="filter-dlg"
      footer={
        <>
          <div className="dlg-status">
            <span>Showing <b>{fmt(matching)}</b> of <b>{fmt(total)}</b> requests</span>
            {preview && ('error' in preview
              ? <span className="err">{preview.error}</span>
              : <span className="pending">Pending changes would show <b>{fmt(preview.n)}</b></span>)}
          </div>
          <div className="dlg-buttons">
            <button onClick={() => setDraft(showAll)} title="Reset every option so that all items are shown">Show All</button>
            <button onClick={() => setDraft(hideAll)} title="Untick every MIME type and status code and hide items without responses">Hide All</button>
            <button disabled={!dirty} onClick={() => setDraft(applied)} title="Discard pending changes and go back to the applied filter">Revert Changes</button>
            <span className="spacer" />
            <button onClick={onClose}>Cancel</button>
            <button disabled={!dirty || invalid} onClick={apply}>Apply</button>
            <button className="primary" disabled={invalid} onClick={applyClose}>Apply &amp; Close</button>
          </div>
        </>
      }
    >
      <div className="filter-grid">
        <div className="fgroup">
          <div className="fgroup-title">Filter by request type</div>
          {check('inScope', 'Show only in-scope items')}
          {draft.inScope && scopeDefined === false && (
            <div className="field-note warn">No include rules are enabled in Target → Scope, so nothing is in scope.</div>
          )}
          {check('hideNoResponse', 'Hide items without responses')}
          {check('paramsOnly', 'Show only parameterized requests', 'Requests with a query string or a body')}
        </div>

        <div className="fgroup">
          <div className="fgroup-title">Filter by MIME type</div>
          <div className="two-col">
            {MIME_CATS.map((c) => (
              <label key={c.id} className="check" title={c.hint}>
                <input type="checkbox" checked={draft.mime[c.id]} onChange={(e) => set('mime', { ...draft.mime, [c.id]: e.target.checked })} /> {c.label}
              </label>
            ))}
          </div>
        </div>

        <div className="fgroup">
          <div className="fgroup-title">Filter by status code</div>
          {STATUS_CLASSES.map((c) => (
            <label key={c.id} className="check">
              <input type="checkbox" checked={draft.status[c.id]} onChange={(e) => set('status', { ...draft.status, [c.id]: e.target.checked })} />
              <span className="mono">{c.label}</span> <span className="muted">{c.desc}</span>
            </label>
          ))}
        </div>

        <div className="fgroup wide">
          <div className="fgroup-title">Filter by search term</div>
          <input
            className={`grow mono ${invalid ? 'invalid' : ''}`}
            autoFocus
            spellCheck={false}
            placeholder="URL, hostname, path, parameter, header value or any text in the request or response"
            value={draft.search}
            onChange={(e) => set('search', e.target.value)}
            onKeyDown={(e) => { if (e.key === 'Enter') apply() }}
          />
          <div className="inline-row wrap">
            {check('regex', 'Regex')}
            {check('caseSensitive', 'Case-sensitive')}
            {check('negative', 'Negative search', 'Exclude items that match the search term')}
          </div>
        </div>

        <div className="fgroup">
          <div className="fgroup-title">Filter by file extension</div>
          <label className="check"><input type="checkbox" checked={draft.showExtOn} onChange={(e) => set('showExtOn', e.target.checked)} /> Show only:</label>
          <input className="mono" spellCheck={false} disabled={!draft.showExtOn} value={draft.showExt} onChange={(e) => set('showExt', e.target.value)} placeholder="asp,aspx,jsp,php" />
          <label className="check"><input type="checkbox" checked={draft.hideExtOn} onChange={(e) => set('hideExtOn', e.target.checked)} /> Hide:</label>
          <input className="mono" spellCheck={false} disabled={!draft.hideExtOn} value={draft.hideExt} onChange={(e) => set('hideExt', e.target.value)} placeholder="js,css,png,jpg,svg" />
        </div>

        <div className="fgroup">
          <div className="fgroup-title">Filter by annotation</div>
          {check('notesOnly', 'Show only items with notes')}
          {check('highlightedOnly', 'Show only highlighted items')}
        </div>

        <div className="fgroup">
          <div className="fgroup-title">Filter by listener</div>
          <div className="inline-row">
            <span className="muted">Port</span>
            <input
              className="mono port-input"
              inputMode="numeric"
              placeholder={listener ? `e.g. ${listener}` : 'any'}
              value={draft.listenerPort}
              onChange={(e) => set('listenerPort', e.target.value.replace(/\D/g, '').slice(0, 5))}
            />
          </div>
          <div className="field-note">Empty shows every listener. Repeater and MCP requests have none.</div>
        </div>
      </div>
    </Dialog>
  )
}

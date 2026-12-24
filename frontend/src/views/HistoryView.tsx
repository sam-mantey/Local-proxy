import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api, errMsg, onEvent } from '../lib/api'
import { useApp } from '../lib/store'
import { getPref, setPref } from '../lib/prefs'
import type { Filter, FlowDetail, FlowSummary, Report } from '../lib/types'
import {
  describeFilter, isShowAll, normalizeFilter, showAll, toBackend, type HistoryFilter,
} from '../lib/historyFilter'
import { COLUMNS, MIN_COL_WIDTH, colWidth, normalizeLayout, visibleCols, type Col, type Layout } from '../lib/columns'
import { MessageViewer, useOriginals, viewRaw } from '../components/MessageViewer'
import { Inspector, WithInspector, protocolsOfFlow, useInspectorLink } from '../components/Inspector'
import { ProtoChip, serverProtoChip } from '../components/ProtoChip'
import { Split } from '../components/Split'
import { ContextMenu, type MenuState } from '../components/ContextMenu'
import { FilterDialog } from '../components/FilterDialog'
import { ColumnsDialog } from '../components/ColumnsDialog'
import { Dialog } from '../components/Dialog'
import { ColumnsIcon, FilterIcon, SortDown, SortUp, TrashIcon } from '../components/Icons'
import { fmtTime, toCurl } from '../lib/http'

const ROW_H = 24
const HEAD_H = 26
const PAGE = 1000
const MAX_ROWS = 100000 // rows kept in the (virtualised) table
const REFRESH_MAX = 20000 // most rows re-read at once when a sorted view is refreshed
const HIGHLIGHTS = ['', 'red', 'orange', 'yellow', 'green', 'blue', 'purple']
const fmt = (n: number) => n.toLocaleString()

/** null: capture order (newest first). */
type Sort = { key: string; desc: boolean } | null

function loadSort(): Sort {
  const s = getPref<Sort>('history.sort', null)
  return s && COLUMNS.some((c) => c.id === s.key) ? { key: s.key, desc: !!s.desc } : null
}

export function HistoryView({ active }: { active: boolean }) {
  const { toast, sendFlowToRepeater } = useApp()
  const [rows, setRows] = useState<FlowSummary[]>([])
  const [total, setTotal] = useState(0) // flows matching the filter
  const [all, setAll] = useState(0) // flows in history
  const [filter, setFilter] = useState<HistoryFilter>(() => normalizeFilter(getPref<Partial<HistoryFilter> | null>('history.filter', null)))
  const [sort, setSort] = useState<Sort>(loadSort)
  const [layout, setLayout] = useState<Layout>(() => normalizeLayout(getPref<Partial<Layout> | null>('history.columns', null)))
  const [search, setSearch] = useState(filter.search)
  const [sel, setSel] = useState<Set<number>>(new Set())
  const [focus, setFocus] = useState<number | null>(null)
  const [detail, setDetail] = useState<FlowDetail | null>(null)
  const [report, setReport] = useState<Report | null>(null)
  const [menu, setMenu] = useState<MenuState | null>(null)
  const [dialog, setDialog] = useState<'filter' | 'columns' | null>(null)
  const [noteFor, setNoteFor] = useState<FlowSummary | null>(null)
  const [scrollTop, setScrollTop] = useState(0)
  const [viewH, setViewH] = useState(400)
  const bodyRef = useRef<HTMLDivElement>(null)
  const link = useInspectorLink()
  const ver = useOriginals(detail)

  // ---- persistence ----
  useEffect(() => setPref('history.filter', filter), [filter])
  useEffect(() => setPref('history.sort', sort), [sort])
  useEffect(() => setPref('history.columns', layout), [layout])

  // ---- query ----
  const query = useMemo<Filter>(
    () => ({ ...toBackend(filter), ...(sort ? { sortBy: sort.key, sortDesc: sort.desc } : {}) }),
    [filter, sort],
  )
  const queryRef = useRef(query)
  queryRef.current = query
  const rowsRef = useRef(rows)
  rowsRef.current = rows
  const totalRef = useRef(total)
  totalRef.current = total
  const gen = useRef(0) // bumped whenever the row set is replaced
  const loading = useRef(0)
  const cost = useRef(0) // duration of the last query, ms

  const load = useCallback(async (extent = PAGE) => {
    const g = ++gen.current
    const t0 = performance.now()
    loading.current++
    try {
      const page = await api.history({ ...queryRef.current, limit: extent })
      if (g !== gen.current) return
      setRows(page.flows)
      setTotal(page.total)
      setAll(page.all)
    } catch (e) {
      if (g === gen.current) toast(errMsg(e), 'error')
    } finally {
      loading.current--
      cost.current = performance.now() - t0
    }
  }, [toast])

  useEffect(() => {
    load()
    bodyRef.current?.scrollTo({ top: 0 })
  }, [query, load])

  // The toolbar search box edits the same search term as the Filter dialog.
  useEffect(() => setSearch(filter.search), [filter.search])
  useEffect(() => {
    const t = setTimeout(() => setFilter((f) => (f.search === search ? f : { ...f, search })), 250)
    return () => clearTimeout(t)
  }, [search])

  // ---- live updates ----
  // With no filter and capture order, new flows are simply prepended. In any
  // other view the database is asked again, at a rate that adapts to how long
  // the query takes, so a heavy regex filter cannot make the UI sluggish.
  const live = useRef<{ timer?: number; running: boolean; again: boolean }>({ running: false, again: false })
  const refreshLive = useCallback(async () => {
    const q = queryRef.current
    if (q.sortBy) {
      await load(Math.min(REFRESH_MAX, Math.max(PAGE, rowsRef.current.length)))
      return
    }
    const g = gen.current
    const t0 = performance.now()
    try {
      const page = await api.history({ ...q, afterId: rowsRef.current[0]?.id ?? 0, limit: PAGE })
      if (g !== gen.current) return
      if (page.flows.length >= PAGE) { await load(); return }
      if (page.flows.length) setRows((r) => [...page.flows, ...r].slice(0, MAX_ROWS))
      setTotal(page.total)
      setAll(page.all)
    } catch { /* next refresh will retry */ } finally {
      cost.current = performance.now() - t0
    }
  }, [load])
  const scheduleLive = useCallback(() => {
    const l = live.current
    if (l.running) { l.again = true; return }
    if (l.timer !== undefined) return
    l.timer = window.setTimeout(async () => {
      l.timer = undefined
      l.running = true
      try { await refreshLive() } finally {
        l.running = false
        if (l.again) { l.again = false; scheduleLive() }
      }
    }, Math.min(5000, Math.max(500, cost.current * 5)))
  }, [refreshLive])

  useEffect(() => {
    const offFlows = onEvent<FlowSummary[]>('flows', (batch) => {
      if (!batch?.length) return
      if (Object.keys(queryRef.current).length === 0 && loading.current === 0) {
        setRows((r) => [...batch.slice().reverse(), ...r].slice(0, MAX_ROWS))
        setTotal((t) => t + batch.length)
        setAll((t) => t + batch.length)
      } else {
        scheduleLive()
      }
    })
    const offClear = onEvent('history:clear', () => {
      gen.current++
      setRows([]); setTotal(0); setAll(0); setDetail(null); setSel(new Set()); setFocus(null)
    })
    // Scope changed: the in-scope filter now selects different rows.
    const offScope = onEvent('scope', () => { if (queryRef.current.scopeOnly) load(Math.min(REFRESH_MAX, Math.max(PAGE, rowsRef.current.length))) })
    const offRefresh = onEvent('history:refresh', () => { load(Math.min(REFRESH_MAX, Math.max(PAGE, rowsRef.current.length))) })
    return () => { offFlows(); offClear(); offRefresh(); offScope(); window.clearTimeout(live.current.timer); live.current.timer = undefined }
  }, [scheduleLive, load])

  const loadingMore = useRef(false)
  const loadMore = useCallback(async () => {
    const cur = rowsRef.current
    if (loadingMore.current || !cur.length || cur.length >= totalRef.current || cur.length >= MAX_ROWS) return
    loadingMore.current = true
    const g = gen.current
    try {
      const page = await api.history({ ...queryRef.current, limit: PAGE, offset: cur.length })
      if (g !== gen.current) return
      setRows((r) => {
        const seen = new Set(r.map((x) => x.id))
        return [...r, ...page.flows.filter((f) => !seen.has(f.id))]
      })
    } catch (e) {
      toast(errMsg(e), 'error')
    } finally {
      loadingMore.current = false
    }
  }, [toast])

  // ---- table geometry ----
  useEffect(() => {
    const el = bodyRef.current
    if (!el) return
    const ro = new ResizeObserver(() => setViewH(el.clientHeight))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const cols = useMemo(() => visibleCols(layout), [layout])
  const styles = useMemo(() => {
    const m = new Map<string, React.CSSProperties>()
    for (const c of cols) {
      const w = colWidth(layout, c)
      m.set(c.id, { flex: `${c.grow ? 1 : 0} 0 ${w}px`, width: w })
    }
    return m
  }, [cols, layout])
  const tableWidth = useMemo(() => cols.reduce((n, c) => n + colWidth(layout, c), 0), [cols, layout])

  const onScroll = (e: React.UIEvent<HTMLDivElement>) => {
    const el = e.currentTarget
    setScrollTop(el.scrollTop)
    if (el.scrollTop + el.clientHeight > el.scrollHeight - ROW_H * 30) loadMore()
  }

  // ---- sorting: descending -> ascending -> capture order ----
  const resizedAt = useRef(0)
  const cycleSort = (key: string) => {
    if (Date.now() - resizedAt.current < 300) return
    setSort((s) => (!s || s.key !== key ? { key, desc: true } : s.desc ? { key, desc: false } : null))
  }

  const startResize = (c: Col) => (e: React.MouseEvent) => {
    e.preventDefault()
    e.stopPropagation()
    const startX = e.clientX
    const startW = colWidth(layout, c)
    document.body.classList.add('resizing-h')
    const onMove = (ev: MouseEvent) => {
      const w = Math.max(MIN_COL_WIDTH, Math.round(startW + ev.clientX - startX))
      setLayout((l) => ({ ...l, widths: { ...l.widths, [c.id]: w } }))
    }
    const onUp = () => {
      resizedAt.current = Date.now()
      document.body.classList.remove('resizing-h')
      window.removeEventListener('mousemove', onMove)
      window.removeEventListener('mouseup', onUp)
    }
    window.addEventListener('mousemove', onMove)
    window.addEventListener('mouseup', onUp)
  }

  // ---- selection / detail ----
  useEffect(() => {
    setReport(null)
    if (focus === null) { setDetail(null); return }
    let cancelled = false
    api.flow(focus).then((d) => !cancelled && setDetail(d)).catch((e) => toast(errMsg(e), 'error'))
    return () => { cancelled = true }
  }, [focus, toast])

  const selectRow = (id: number, e?: React.MouseEvent) => {
    if (e?.ctrlKey || e?.metaKey) {
      setSel((s) => { const n = new Set(s); if (n.has(id)) n.delete(id); else n.add(id); return n })
    } else if (e?.shiftKey && focus !== null) {
      const a = rows.findIndex((r) => r.id === focus), b = rows.findIndex((r) => r.id === id)
      const [lo, hi] = a < b ? [a, b] : [b, a]
      setSel(new Set(rows.slice(Math.max(0, lo), hi + 1).map((r) => r.id)))
    } else {
      setSel(new Set([id]))
    }
    setFocus(id)
  }

  const scrollIntoView = (idx: number) => {
    const el = bodyRef.current
    if (!el) return
    const top = idx * ROW_H
    const room = el.clientHeight - HEAD_H
    if (top < el.scrollTop) el.scrollTop = top
    else if (top + ROW_H > el.scrollTop + room) el.scrollTop = top + ROW_H - room
  }

  const selectedIds = useCallback(() => (sel.size ? [...sel] : focus !== null ? [focus] : []), [sel, focus])

  const del = useCallback(async (ids: number[]) => {
    if (!ids.length) return
    try {
      await api.deleteFlows(ids)
      const s = new Set(ids)
      const gone = rowsRef.current.filter((x) => s.has(x.id)).length
      setRows((r) => r.filter((x) => !s.has(x.id)))
      setTotal((t) => Math.max(0, t - gone))
      setAll((t) => Math.max(0, t - ids.length))
      setSel(new Set())
      if (focus !== null && s.has(focus)) setFocus(null)
    } catch (e) {
      toast(errMsg(e), 'error')
    }
  }, [focus, toast])

  const annotate = useCallback(async (ids: number[], patch: { highlight?: string; notes?: string }) => {
    const s = new Set(ids)
    for (const r of rowsRef.current.filter((x) => s.has(x.id))) {
      await api.annotate(r.id, patch.highlight ?? r.highlight, patch.notes ?? r.notes).catch((e) => toast(errMsg(e), 'error'))
    }
    setRows((rs) => rs.map((r) => (s.has(r.id) ? { ...r, ...patch } : r)))
  }, [toast])

  const onKeyDown = (e: React.KeyboardEvent) => {
    if (!rows.length) return
    const idx = focus === null ? -1 : rows.findIndex((r) => r.id === focus)
    const page = Math.max(1, Math.floor((viewH - HEAD_H) / ROW_H) - 1)
    const step = { ArrowDown: 1, ArrowUp: -1, PageDown: page, PageUp: -page, Home: -rows.length, End: rows.length }[e.key]
    if (step !== undefined) {
      e.preventDefault()
      const n = Math.max(0, Math.min(rows.length - 1, idx + step))
      selectRow(rows[n].id)
      scrollIntoView(n)
    } else if (e.key === 'Delete') {
      del(selectedIds())
    } else if (e.key.toLowerCase() === 'r' && e.ctrlKey && focus !== null) {
      e.preventDefault()
      sendFlowToRepeater(focus)
    }
  }

  const copy = (text: string, what: string) =>
    api.clipboard(text).then(() => toast(`Copied ${what}`, 'ok')).catch((e) => toast(errMsg(e), 'error'))

  const openMenu = (e: React.MouseEvent, row: FlowSummary) => {
    e.preventDefault()
    if (!sel.has(row.id)) selectRow(row.id)
    const ids = sel.has(row.id) ? selectedIds() : [row.id]
    setMenu({
      x: e.clientX, y: e.clientY,
      items: [
        { label: 'Send to Repeater', hint: 'Ctrl+R', onClick: () => ids.forEach((id) => sendFlowToRepeater(id)) },
        { label: 'Copy URL', onClick: () => copy(row.url, 'URL') },
        { label: 'Copy as curl', onClick: () => api.flow(row.id).then((d) => copy(toCurl(d), 'curl command')) },
        { label: 'Copy request', onClick: () => api.flow(row.id).then((d) => copy(d.request.raw, 'request')) },
        { label: 'Analyze response', onClick: () => { setFocus(row.id); api.analyze(row.id).then(setReport).catch((err) => toast(errMsg(err), 'error')) } },
        { separator: true },
        { label: row.notes ? 'Edit note…' : 'Add note…', onClick: () => setNoteFor(row) },
        ...HIGHLIGHTS.map((h) => ({ label: h ? h[0].toUpperCase() + h.slice(1) : 'No highlight', swatch: h, onClick: () => annotate(ids, { highlight: h }) })),
        { separator: true },
        { label: 'Add host to scope', onClick: () => api.includeInScope({ type: 'host', pattern: row.host }).then((c) => toast(c.message, 'ok')).catch((err) => toast(errMsg(err), 'error')) },
        { label: 'Add URL to scope', onClick: () => api.includeInScope({ type: 'exact', pattern: row.url.split('?')[0] }).then((c) => toast(c.message, 'ok')).catch((err) => toast(errMsg(err), 'error')) },
        { label: 'Show only this host', onClick: () => setFilter((f) => ({ ...f, host: row.host })) },
        { label: ids.length > 1 ? `Delete ${ids.length} items` : 'Delete item', hint: 'Del', danger: true, onClick: () => del(ids) },
      ],
    })
  }

  const first = Math.max(0, Math.floor(scrollTop / ROW_H) - 10)
  const last = Math.min(rows.length, Math.ceil((scrollTop + viewH) / ROW_H) + 10)
  const visible = rows.slice(first, last)
  const filterParts = useMemo(() => describeFilter(filter), [filter])
  const filtered = !isShowAll(filter)
  const resetFilter = () => setFilter((f) => showAll(f))

  return (
    <div className="history-view">
      <div className="toolbar">
        <button className={`icon-btn ${filtered ? 'on' : ''}`} onClick={() => setDialog('filter')} title="Filter the history view">
          <FilterIcon /> Filter{filtered && <span className="count">{filterParts.length}</span>}
        </button>
        <input className="search" placeholder="Search requests & responses…" value={search} onChange={(e) => setSearch(e.target.value)} spellCheck={false} />
        <select value={filter.method} onChange={(e) => setFilter((f) => ({ ...f, method: e.target.value }))} title="HTTP method">
          <option value="">Any method</option>
          {['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS', 'HEAD'].map((m) => <option key={m}>{m}</option>)}
        </select>
        <select value={filter.source} onChange={(e) => setFilter((f) => ({ ...f, source: e.target.value }))} title="Where the request came from">
          <option value="">All sources</option>
          <option value="proxy">Proxy</option>
          <option value="repeater">Repeater</option>
          <option value="mcp">MCP agent</option>
        </select>
        <span className="spacer" />
        <span className="muted small counts" title={rows.length < total ? `${fmt(rows.length)} loaded; scroll for more` : undefined}>
          {filtered ? <><b>{fmt(total)}</b> of {fmt(all)} requests</> : <>{fmt(all)} requests</>}
        </span>
        <button className="icon-btn" onClick={() => setDialog('columns')} title="Choose and arrange table columns"><ColumnsIcon /> Columns</button>
        <button className="icon-btn" onClick={() => api.clearHistory().catch((e) => toast(errMsg(e), 'error'))} title="Delete all captured traffic"><TrashIcon /> Clear history…</button>
      </div>

      {filtered && (
        <div className="filter-strip" onClick={() => setDialog('filter')} title="Click to edit the filter">
          <FilterIcon />
          <b>Filter active</b>
          <span className="fs-text">{filterParts.join(' · ')}</span>
          <span className="fs-count">Showing {fmt(total)} of {fmt(all)}</span>
          <button className="link" onClick={(e) => { e.stopPropagation(); resetFilter() }}>Show all</button>
        </div>
      )}

      <Split dir="v" initial={0.48} storageKey="history" min={90}>
        <div className="table" tabIndex={0} onKeyDown={onKeyDown}>
          <div className="tscroll" ref={bodyRef} onScroll={onScroll}>
            <div className="tinner" style={{ minWidth: tableWidth }}>
              <div className="thead">
                {cols.map((c) => (
                  <div
                    key={c.id}
                    className={`th ${c.align === 'right' ? 'right' : ''} ${sort?.key === c.id ? 'sorted' : ''}`}
                    style={styles.get(c.id)}
                    onClick={() => cycleSort(c.id)}
                    title={`${c.label} — click to sort`}
                  >
                    <span className="th-label">{c.head}</span>
                    {sort?.key === c.id && (sort.desc ? <SortDown /> : <SortUp />)}
                    <span
                      className="col-resize"
                      onMouseDown={startResize(c)}
                      onClick={(e) => e.stopPropagation()}
                      onDoubleClick={(e) => {
                        e.stopPropagation()
                        setLayout((l) => { const widths = { ...l.widths }; delete widths[c.id]; return { ...l, widths } })
                      }}
                      title="Drag to resize, double-click to reset"
                    />
                  </div>
                ))}
              </div>
              {rows.length === 0 ? (
                <div className="empty table-empty">
                  {filtered
                    ? <>No requests match the filter. <button className="link" onClick={resetFilter}>Show all</button></>
                    : 'No traffic yet. Send requests through the proxy to populate history.'}
                </div>
              ) : (
                <div className="trows" style={{ height: rows.length * ROW_H }}>
                  {visible.map((r, i) => (
                    <div
                      key={r.id}
                      className={`tr ${sel.has(r.id) ? 'sel' : ''} ${r.id === focus ? 'focus' : ''} ${r.highlight ? 'hl-' + r.highlight : ''}`}
                      style={{ top: (first + i) * ROW_H }}
                      onMouseDown={(e) => e.button === 0 && selectRow(r.id, e)}
                      onContextMenu={(e) => openMenu(e, r)}
                      onDoubleClick={() => sendFlowToRepeater(r.id, true)}
                      title={r.notes || r.error || undefined}
                    >
                      {cols.map((c) => (
                        <div key={c.id} className={`td ${c.cls ?? ''} ${c.align === 'right' ? 'right' : ''} ${c.cellClass?.(r) ?? ''}`} style={styles.get(c.id)}>
                          {c.cell(r)}
                        </div>
                      ))}
                    </div>
                  ))}
                </div>
              )}
            </div>
          </div>
        </div>

        <div className="detail">
          {detail ? (
            <WithInspector id="history" inspector={(close) => (
              <Inspector
                link={link}
                messageKey={ver.key}
                onClose={close}
                readOnlyHint="Captured traffic is shown read-only and is never modified. Send it to Repeater to edit a copy."
                request={{ raw: viewRaw(ver.request), meta: ver.request, scheme: detail.scheme === 'https' ? 'https' : 'http' }}
                response={ver.response ? { raw: viewRaw(ver.response), meta: ver.response } : null}
                  protocols={protocolsOfFlow(detail)}
              />
            )}>
              <Split dir="h" initial={0.5} storageKey="history-detail" stackBelow={700}>
                <MessageViewer
                  title={<>Request #{detail.id}<ProtoChip client={detail.clientProto} upstream={detail.upstreamProto} kind={detail.source === 'proxy' ? 'proxy' : 'repeater'} /></>}
                  msg={ver.request}
                  prefKey="history-req"
                  onSelectRaw={link.selectRequest}
                  locate={link.locate.request}
                  actions={<>{ver.toggle('request')}<button className="small" onClick={() => sendFlowToRepeater(detail.id, true)}>Repeater</button></>}
                />
                <div className="resp-col">
                  <MessageViewer
                    title={<>{`Response ${detail.status ? detail.status : ''} · ${fmtTime(detail.time)} · ${detail.durationMs} ms`}{serverProtoChip(detail)}</>}
                    msg={ver.response}
                    prefKey="history-resp"
                    onSelectRaw={link.selectResponse}
                    locate={link.locate.response}
                    emptyText={detail.error ? `No response: ${detail.error}` : 'No response'}
                    actions={<>
                      {ver.toggle('response')}
                      {detail.response && (
                        <button className="small" onClick={() => api.analyze(detail.id).then(setReport).catch((e) => toast(errMsg(e), 'error'))}>Analyze</button>
                      )}
                    </>}
                  />
                  {report && <ReportPanel report={report} onClose={() => setReport(null)} />}
                </div>
              </Split>
            </WithInspector>
          ) : (
            <div className="empty">Select an item to view the request and response.</div>
          )}
        </div>
      </Split>

      <ContextMenu menu={active ? menu : null} onClose={() => setMenu(null)} />
      {active && dialog === 'filter' && (
        <FilterDialog applied={filter} matching={total} total={all} onApply={setFilter} onClose={() => setDialog(null)} />
      )}
      {active && dialog === 'columns' && (
        <ColumnsDialog layout={layout} onChange={setLayout} onClose={() => setDialog(null)} />
      )}
      {active && noteFor && (
        <NoteDialog
          row={noteFor}
          onSave={(notes) => { annotate([noteFor.id], { notes }); setNoteFor(null) }}
          onClose={() => setNoteFor(null)}
        />
      )}
    </div>
  )
}

function NoteDialog({ row, onSave, onClose }: { row: FlowSummary; onSave: (notes: string) => void; onClose: () => void }) {
  const [text, setText] = useState(row.notes)
  return (
    <Dialog
      title={`Note for request #${row.id}`}
      width={420}
      onClose={onClose}
      footer={
        <div className="dlg-buttons">
          {row.notes && <button className="danger" onClick={() => onSave('')}>Remove note</button>}
          <span className="spacer" />
          <button onClick={onClose}>Cancel</button>
          <button className="primary" onClick={() => onSave(text.trim())}>Save</button>
        </div>
      }
    >
      <textarea
        className="note-input"
        autoFocus
        rows={4}
        value={text}
        placeholder="What is interesting about this request?"
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) onSave(text.trim()) }}
      />
    </Dialog>
  )
}

function ReportPanel({ report, onClose }: { report: Report; onClose: () => void }) {
  const order = { high: 0, medium: 1, low: 2, info: 3 }
  const findings = report.findings.slice().sort((a, b) => order[a.severity] - order[b.severity])
  return (
    <div className="report">
      <div className="pane-header">
        <span className="pane-title">Passive analysis</span>
        <span className="muted small">{findings.length} findings</span>
        <span className="spacer" />
        <button className="link" onClick={onClose}>Close</button>
      </div>
      <div className="report-body">
        {report.technologies.length > 0 && (
          <div className="techs">{report.technologies.map((t) => <span key={t} className="chip">{t}</span>)}</div>
        )}
        {findings.length === 0 && <div className="muted">No findings.</div>}
        {findings.map((f, i) => (
          <div key={i} className="finding">
            <span className={`sev sev-${f.severity}`}>{f.severity}</span>
            <div>
              <div className="ft">{f.title}</div>
              {f.detail && <div className="fd">{f.detail}</div>}
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}

import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { api, errMsg, onEvent } from '../../lib/api'
import { useApp } from '../../lib/store'
import { getPref, setPref } from '../../lib/prefs'
import type { Endpoint, FlowDetail, FlowSummary } from '../../lib/types'
import {
  NO_FILTER, buildTree, endpointURL, fetchSiteMap, endpointsUnder, epScope, filterActive, filterEndpoints, flatten, nodeURL, ruleFor,
  type SiteFilter, type TreeNode,
} from '../../lib/sitemap'
import { fmtDateTime } from '../../lib/columns'
import { fmtBytes, statusClass, toCurl } from '../../lib/http'
import { Split } from '../../components/Split'
import { MessageViewer, useOriginals, viewRaw } from '../../components/MessageViewer'
import { Inspector, WithInspector, protocolsOfFlow, useInspectorLink } from '../../components/Inspector'
import { ProtoChip, serverProtoChip } from '../../components/ProtoChip'
import { VTable, type VCol } from '../../components/VTable'
import { ContextMenu, type MenuItem, type MenuState } from '../../components/ContextMenu'
import { Dialog } from '../../components/Dialog'
import { ChevronIcon, FolderIcon, GlobeIcon, ScopeMark, TrashIcon } from '../../components/Icons'

const ROW_H = 22
const fmtMs = (ms: number) => (ms ? fmtDateTime(new Date(ms).toISOString()) : '')
const fmt = (n: number) => n.toLocaleString()

interface Props {
  active: boolean
  scopeDefined: boolean
  onShowScope: () => void
}

export function SiteMapPanel({ active, scopeDefined, onShowScope }: Props) {
  const { toast, sendFlowToRepeater } = useApp()
  const [eps, setEps] = useState<Map<number, Endpoint>>(new Map())
  const [loaded, setLoaded] = useState(false)
  const [progress, setProgress] = useState(0)
  const [filter, setFilter] = useState<SiteFilter>(() => ({ ...NO_FILTER, ...getPref<Partial<SiteFilter>>('target.filter', {}), search: '' }))
  const [search, setSearch] = useState('')
  const [expanded, setExpanded] = useState<Set<string>>(new Set())
  const [selKey, setSelKey] = useState<string | null>(null)
  const [contentsSel, setContentsSel] = useState<number | null>(null)
  const [flows, setFlows] = useState<FlowSummary[]>([])
  const [detailId, setDetailId] = useState<number | null>(null)
  const [detail, setDetail] = useState<FlowDetail | null | 'missing'>(null)
  const [menu, setMenu] = useState<MenuState | null>(null)
  const [confirm, setConfirm] = useState<{ node: TreeNode; ids: number[] } | null>(null)
  const [scrollTop, setScrollTop] = useState(0)
  const [viewH, setViewH] = useState(400)
  const treeRef = useRef<HTMLDivElement>(null)
  const link = useInspectorLink()
  const ver = useOriginals(detail === 'missing' ? null : detail)
  const cursor = useRef(0)
  const buildCost = useRef(0) // ms taken by the last tree rebuild

  useEffect(() => { const { search: _s, ...rest } = filter; setPref('target.filter', rest) }, [filter])
  useEffect(() => {
    const t = setTimeout(() => setFilter((f) => (f.search === search ? f : { ...f, search })), 200)
    return () => clearTimeout(t)
  }, [search])

  // ---- loading: full on start / scope change, incremental as traffic arrives ----
  const gen = useRef(0)
  const loadAll = useCallback(async () => {
    const g = ++gen.current
    try {
      const sm = await fetchSiteMap(0, api.siteMap, (n) => g === gen.current && setProgress(n))
      if (g !== gen.current) return
      cursor.current = sm.cursor
      setEps(new Map(sm.endpoints.map((e) => [e.id, e])))
      setLoaded(true)
    } catch (e) {
      toast(errMsg(e), 'error')
    }
  }, [toast])

  const inc = useRef<{ timer?: number; running: boolean; again: boolean; cost: number }>({ running: false, again: false, cost: 0 })
  const loadNew = useCallback(async () => {
    const g = gen.current
    const t0 = performance.now()
    try {
      const sm = await fetchSiteMap(cursor.current, api.siteMap)
      if (g !== gen.current || !sm.endpoints.length) return
      cursor.current = Math.max(cursor.current, sm.cursor)
      setEps((prev) => {
        const next = new Map(prev)
        for (const e of sm.endpoints) next.set(e.id, e)
        return next
      })
    } catch { /* retried on the next batch */ } finally {
      inc.current.cost = performance.now() - t0
    }
  }, [])
  const schedule = useCallback(() => {
    const s = inc.current
    if (s.running) { s.again = true; return }
    if (s.timer !== undefined) return
    s.timer = window.setTimeout(async () => {
      s.timer = undefined
      s.running = true
      try { await loadNew() } finally {
        s.running = false
        if (s.again) { s.again = false; schedule() }
      }
    // Space live updates so that fetching and rebuilding the tree never
    // takes more than a small share of the UI thread, however busy the proxy.
    }, Math.min(5000, Math.max(400, s.cost * 4, buildCost.current * 8)))
  }, [loadNew])

  useEffect(() => {
    loadAll()
    const offs = [
      onEvent('flows', schedule),
      onEvent('scope', loadAll), // scope flags change for every entry
      onEvent('sitemap:reload', loadAll),
      onEvent('history:refresh', loadAll),
    ]
    return () => { offs.forEach((f) => f()); window.clearTimeout(inc.current.timer); inc.current.timer = undefined }
  }, [loadAll, schedule])

  // ---- tree ----
  const all = useMemo(() => [...eps.values()], [eps])
  const shown = useMemo(() => filterEndpoints(all, filter), [all, filter])
  const roots = useMemo(() => {
    const t0 = performance.now()
    const r = buildTree(shown)
    buildCost.current = performance.now() - t0
    return r
  }, [shown])
  const index = useMemo(() => {
    const m = new Map<string, TreeNode>()
    const walk = (n: TreeNode) => { m.set(n.key, n); n.children.forEach(walk) }
    roots.forEach(walk)
    return m
  }, [roots])
  const filtering = filterActive(filter)
  // While filtering, show every match with its folders open.
  const isOpen = useCallback((n: TreeNode) => (filtering && (filter.search.trim() !== '' || filter.host.trim() !== '')) || expanded.has(n.key), [expanded, filtering, filter.search, filter.host])
  const rows = useMemo(() => flatten(roots, isOpen), [roots, isOpen])
  const sel = selKey ? index.get(selKey) ?? null : null
  const hostCount = useMemo(() => new Set(shown.map((e) => e.host)).size, [shown])

  useEffect(() => {
    const el = treeRef.current
    if (!el) return
    const ro = new ResizeObserver(() => setViewH(el.clientHeight))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const toggle = (n: TreeNode, open?: boolean) => setExpanded((s) => {
    const next = new Set(s)
    if (open ?? !next.has(n.key)) next.add(n.key)
    else next.delete(n.key)
    return next
  })
  const setOpenDeep = (n: TreeNode, open: boolean) => setExpanded((s) => {
    const next = new Set(s)
    const walk = (x: TreeNode) => {
      if (x.kind === 'endpoint') return
      if (open) next.add(x.key)
      else next.delete(x.key)
      x.children.forEach(walk)
    }
    walk(n)
    return next
  })

  // Select a node, opening its folders, and scroll to it once the tree has re-rendered.
  const pendingReveal = useRef<string | null>(null)
  const reveal = (key: string) => {
    const n = index.get(key)
    if (!n) return
    setExpanded((s) => {
      const next = new Set(s)
      for (let p = n.parent; p; p = p.parent) next.add(p.key)
      return next
    })
    select(n)
    pendingReveal.current = key
  }
  useEffect(() => {
    const k = pendingReveal.current
    if (!k) return
    const i = rows.findIndex((r) => r.key === k)
    if (i >= 0) {
      pendingReveal.current = null
      scrollRowIntoView(i)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [rows])

  const scrollRowIntoView = (i: number) => {
    const el = treeRef.current
    if (!el) return
    const top = i * ROW_H
    if (top < el.scrollTop) el.scrollTop = top
    else if (top + ROW_H > el.scrollTop + el.clientHeight) el.scrollTop = top + ROW_H - el.clientHeight
  }

  // ---- selection, contents and details ----
  const select = (n: TreeNode) => {
    setSelKey(n.key)
    if (n.ep) {
      setContentsSel(n.ep.lastFlowId)
      setDetailId(n.ep.lastFlowId)
    } else {
      setContentsSel(null)
      setDetailId(null)
    }
  }

  const selEp = sel?.ep
  const selEpLast = selEp?.lastFlowId
  useEffect(() => {
    if (!selEp) { setFlows([]); return }
    let stale = false
    api.endpointFlows(selEp.id).then((f) => !stale && setFlows(f)).catch((e) => toast(errMsg(e), 'error'))
    return () => { stale = true }
    // Refetch when the endpoint receives new requests.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selEp?.id, selEpLast, toast])

  useEffect(() => {
    if (detailId === null) { setDetail(null); return }
    let stale = false
    api.flow(detailId).then((d) => !stale && setDetail(d)).catch(() => !stale && setDetail('missing'))
    return () => { stale = true }
  }, [detailId])

  const under = useMemo(() => (sel && !sel.ep ? endpointsUnder(sel) : []), [sel])

  // ---- actions ----
  const copy = (text: string, what: string) => api.clipboard(text).then(() => toast(`Copied ${what}`, 'ok')).catch((e) => toast(errMsg(e), 'error'))

  const addToScope = async (n: TreeNode, subdomains = false) => {
    try {
      const ch = await api.includeInScope(ruleFor(n, subdomains))
      toast(ch.message, 'ok')
    } catch (e) { toast(errMsg(e), 'error') }
  }
  const removeFromScope = async (n: TreeNode) => {
    try {
      const ch = await api.excludeFromScope(ruleFor(n), nodeURL(n))
      toast(ch.message, 'ok')
    } catch (e) { toast(errMsg(e), 'error') }
  }

  const removeEndpoints = async (ids: number[]) => {
    try {
      await api.deleteEndpoints(ids)
      const gone = new Set(ids)
      setEps((prev) => {
        const next = new Map(prev)
        gone.forEach((id) => next.delete(id))
        return next
      })
      if (selEp && gone.has(selEp.id)) { setSelKey(null); setDetailId(null) }
      toast(`Removed ${fmt(ids.length)} ${ids.length === 1 ? 'entry' : 'entries'} from the Site Map (HTTP History is unchanged)`, 'ok')
    } catch (e) { toast(errMsg(e), 'error') }
  }
  const askRemove = (n: TreeNode) => {
    const ids = endpointsUnder(n).map((e) => e.id)
    if (ids.length === 1) removeEndpoints(ids)
    else setConfirm({ node: n, ids })
  }

  const openDetails = (flowId: number) => { setContentsSel(flowId); setDetailId(flowId) }

  const nodeMenu = (n: TreeNode): MenuItem[] => {
    const items: MenuItem[] = []
    if (n.ep) {
      const ep = n.ep
      items.push(
        { label: 'Send to Repeater', hint: 'Ctrl+R', onClick: () => sendFlowToRepeater(ep.lastFlowId) },
        { label: 'Open request details', hint: 'Enter', onClick: () => { select(n); openDetails(ep.lastFlowId) } },
        { label: 'Copy as curl', onClick: () => api.flow(ep.lastFlowId).then((d) => copy(toCurl(d), 'curl command')).catch((e) => toast(errMsg(e), 'error')) },
        { separator: true },
      )
    }
    const inScope = n.scope === 'in'
    if (n.kind === 'origin') {
      items.push(
        { label: 'Add host to scope', hint: inScope ? 'in scope' : undefined, onClick: () => addToScope(n) },
        { label: `Add *.${n.host} to scope`, onClick: () => addToScope(n, true) },
      )
    } else {
      items.push({ label: n.kind === 'dir' ? 'Add folder to scope' : 'Add URL to scope', onClick: () => addToScope(n) })
    }
    items.push(
      { label: 'Remove from scope', onClick: () => removeFromScope(n) },
      { separator: true },
      { label: 'Copy URL', onClick: () => copy(nodeURL(n), 'URL') },
      { label: 'Copy hostname', onClick: () => copy(n.host, 'hostname') },
    )
    if (n.kind !== 'endpoint') {
      items.push(
        { separator: true },
        { label: 'Expand all beneath', onClick: () => setOpenDeep(n, true) },
        { label: 'Collapse all beneath', onClick: () => setOpenDeep(n, false) },
      )
    }
    items.push(
      { separator: true },
      { label: n.count > 1 ? `Remove from Site Map (${fmt(n.count)} entries)` : 'Remove from Site Map', hint: 'Del', danger: true, onClick: () => askRemove(n) },
    )
    return items
  }

  const openNodeMenu = (e: React.MouseEvent, n: TreeNode) => {
    e.preventDefault()
    select(n)
    setMenu({ x: e.clientX, y: e.clientY, items: nodeMenu(n) })
  }

  const onTreeKey = (e: React.KeyboardEvent) => {
    if (!rows.length) return
    const i = sel ? rows.findIndex((r) => r.key === sel.key) : -1
    const go = (n: number) => {
      const k = Math.max(0, Math.min(rows.length - 1, n))
      select(rows[k])
      scrollRowIntoView(k)
    }
    const page = Math.max(1, Math.floor(viewH / ROW_H) - 1)
    switch (e.key) {
      case 'ArrowDown': e.preventDefault(); go(i + 1); break
      case 'ArrowUp': e.preventDefault(); go(i - 1); break
      case 'PageDown': e.preventDefault(); go(i + page); break
      case 'PageUp': e.preventDefault(); go(i - page); break
      case 'Home': e.preventDefault(); go(0); break
      case 'End': e.preventDefault(); go(rows.length - 1); break
      case 'ArrowRight':
        e.preventDefault()
        if (sel && sel.kind !== 'endpoint') { if (!isOpen(sel)) toggle(sel, true); else go(i + 1) }
        break
      case 'ArrowLeft':
        e.preventDefault()
        if (sel && sel.kind !== 'endpoint' && isOpen(sel) && !filtering) toggle(sel, false)
        else if (sel?.parent) { const p = rows.findIndex((r) => r.key === sel.parent!.key); if (p >= 0) go(p) }
        break
      case 'Enter':
        if (sel?.ep) openDetails(sel.ep.lastFlowId)
        else if (sel) toggle(sel)
        break
      case 'Delete':
        if (sel) askRemove(sel)
        break
      default:
        if (e.key.toLowerCase() === 'r' && e.ctrlKey && sel?.ep) { e.preventDefault(); sendFlowToRepeater(sel.ep.lastFlowId) }
    }
  }

  // ---- contents tables ----
  const epCols = useMemo<VCol<Endpoint>[]>(() => [
    { id: 'scope', head: '', title: 'Scope', width: 26, cell: (e) => <ScopeMark state={epScope(e)} />, sort: (e) => (e.inScope ? 2 : e.excluded ? 0 : 1) },
    { id: 'method', head: 'Method', width: 66, cls: 'c-mono c-bold', cell: (e) => e.method, cellClass: (e) => 'm-' + e.method, sort: (e) => e.method },
    { id: 'path', head: 'Path', width: 260, grow: true, cls: 'c-mono', cell: (e) => <>{e.path}{e.params && <span className="tag param" title="Seen with parameters">params</span>}</>, sort: (e) => e.path },
    { id: 'status', head: 'Status', width: 60, cls: 'c-mono c-bold', cell: (e) => e.status || '—', cellClass: (e) => statusClass(e.status), sort: (e) => e.status },
    { id: 'hits', head: 'Requests', width: 72, align: 'right', cls: 'c-dim', cell: (e) => fmt(e.hits), sort: (e) => e.hits },
    { id: 'len', head: 'Length', width: 74, align: 'right', cls: 'c-dim', cell: (e) => (e.status ? fmtBytes(e.respLen) : ''), sort: (e) => e.respLen },
    { id: 'mime', head: 'MIME type', width: 92, cls: 'c-dim', cell: (e) => e.mime.replace(/^(application|text)\//, ''), sort: (e) => e.mime },
    { id: 'title', head: 'Title', width: 160, cell: (e) => e.title, sort: (e) => e.title },
    { id: 'host', head: 'Host', width: 150, cls: 'c-dim', cell: (e) => e.host + (e.port === (e.scheme === 'https' ? 443 : 80) ? '' : ':' + e.port), sort: (e) => e.host },
    { id: 'last', head: 'Last seen', width: 112, cls: 'c-mono c-dim', cell: (e) => fmtMs(e.lastSeen), sort: (e) => e.lastSeen },
  ], [])
  const flowCols = useMemo<VCol<FlowSummary>[]>(() => [
    { id: 'id', head: '#', width: 64, align: 'right', cls: 'c-id', cell: (f) => f.id, sort: (f) => f.id },
    { id: 'path', head: 'Request', width: 280, grow: true, cls: 'c-mono', cell: (f) => <>{f.path}{f.edited && <span className="tag">edited</span>}{f.notes && <span className="tag note">note</span>}</>, sort: (f) => f.path },
    { id: 'status', head: 'Status', width: 60, cls: 'c-mono c-bold', cell: (f) => f.status || (f.error ? 'ERR' : '—'), cellClass: (f) => statusClass(f.status), sort: (f) => f.status },
    { id: 'len', head: 'Length', width: 74, align: 'right', cls: 'c-dim', cell: (f) => (f.status ? fmtBytes(f.respLen) : ''), sort: (f) => f.respLen },
    { id: 'mime', head: 'MIME type', width: 92, cls: 'c-dim', cell: (f) => f.mime.replace(/^(application|text)\//, ''), sort: (f) => f.mime },
    { id: 'ms', head: 'ms', width: 54, align: 'right', cls: 'c-mono c-dim', cell: (f) => f.durationMs, sort: (f) => f.durationMs },
    { id: 'time', head: 'Time', width: 112, cls: 'c-mono c-dim', cell: (f) => fmtDateTime(f.time), sort: (f) => f.time },
  ], [])

  const epRowMenu = (e: React.MouseEvent, ep: Endpoint) => {
    const n = index.get('e:' + ep.id)
    if (n) setMenu({ x: e.clientX, y: e.clientY, items: nodeMenu(n) })
  }
  const flowRowMenu = (e: React.MouseEvent, f: FlowSummary) => setMenu({
    x: e.clientX, y: e.clientY,
    items: [
      { label: 'Send to Repeater', hint: 'Dbl-click', onClick: () => sendFlowToRepeater(f.id) },
      { label: 'Copy URL', onClick: () => copy(f.url, 'URL') },
      { label: 'Copy as curl', onClick: () => api.flow(f.id).then((d) => copy(toCurl(d), 'curl command')).catch((err) => toast(errMsg(err), 'error')) },
    ],
  })

  // ---- render ----
  const first = Math.max(0, Math.floor(scrollTop / ROW_H) - 10)
  const last = Math.min(rows.length, Math.ceil((scrollTop + viewH) / ROW_H) + 10)

  const contentsTitle = !sel ? 'Contents'
    : sel.ep ? `${sel.ep.method} ${endpointURL(sel.ep)} — ${fmt(sel.ep.hits)} captured request${sel.ep.hits === 1 ? '' : 's'}${flows.length >= 500 && sel.ep.hits > flows.length ? `, latest ${fmt(flows.length)} listed` : ''}`
    : `${nodeURL(sel)} — ${fmt(under.length)} endpoint${under.length === 1 ? '' : 's'}`

  return (
    <div className="sitemap">
      <div className="toolbar">
        <input className="search" placeholder="Search hosts, paths, titles…" value={search} onChange={(e) => setSearch(e.target.value)} spellCheck={false} />
        <input className="w140" placeholder="Host" value={filter.host} onChange={(e) => setFilter((f) => ({ ...f, host: e.target.value }))} spellCheck={false} />
        <select value={filter.method} onChange={(e) => setFilter((f) => ({ ...f, method: e.target.value }))} title="HTTP method">
          <option value="">Any method</option>
          {['GET', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS', 'HEAD'].map((m) => <option key={m}>{m}</option>)}
        </select>
        <select value={filter.status} onChange={(e) => setFilter((f) => ({ ...f, status: e.target.value }))} title="Latest status code">
          <option value="">Any status</option>
          <option value="2">2xx</option><option value="3">3xx</option><option value="4">4xx</option><option value="5">5xx</option>
          <option value="0">No response</option>
        </select>
        <select value={filter.scope} onChange={(e) => setFilter((f) => ({ ...f, scope: e.target.value }))} title="Scope status">
          <option value="">In and out of scope</option>
          <option value="in">In scope only</option>
          <option value="out">Out of scope only</option>
        </select>
        {filtering && <button className="link" onClick={() => { setFilter(NO_FILTER); setSearch('') }}>Clear filters</button>}
        <span className="spacer" />
        {!scopeDefined && <button className="link small" onClick={onShowScope} title="Nothing is in scope yet">No scope defined</button>}
        <span className="muted small counts">
          {filtering ? <><b>{fmt(shown.length)}</b> of {fmt(all.length)} endpoints</> : <>{fmt(all.length)} endpoints</>} · {fmt(hostCount)} host{hostCount === 1 ? '' : 's'}
        </span>
        <button className="icon-btn" onClick={() => api.clearSiteMap().catch((e) => toast(errMsg(e), 'error'))} title="Remove every Site Map entry (HTTP History is kept)"><TrashIcon /> Clear site map…</button>
      </div>

      <Split dir="h" initial={0.3} storageKey="target-tree" min={180} stackBelow={760}>
        <div className="tree" tabIndex={0} onKeyDown={onTreeKey}>
          <div className="tree-scroll" ref={treeRef} onScroll={(e) => setScrollTop(e.currentTarget.scrollTop)}>
            {rows.length === 0 ? (
              <div className="empty">
                {!loaded ? `Loading… ${progress ? fmt(progress) + ' entries' : ''}` : all.length === 0
                  ? 'The Site Map fills in as traffic passes through the proxy. Browse the target with the proxy enabled.'
                  : <>No entries match the filter. <button className="link" onClick={() => { setFilter(NO_FILTER); setSearch('') }}>Clear filters</button></>}
              </div>
            ) : (
              <div style={{ height: rows.length * ROW_H, position: 'relative' }}>
                {rows.slice(first, last).map((n, i) => {
                  const open = n.kind !== 'endpoint' && isOpen(n)
                  return (
                    <div
                      key={n.key}
                      className={`tnode k-${n.kind} sc-${n.scope} ${scopeDefined ? 'scoped' : ''} ${n.key === selKey ? 'sel' : ''}`}
                      style={{ top: (first + i) * ROW_H, paddingLeft: 6 + n.depth * 14 }}
                      onMouseDown={(e) => e.button === 0 && select(n)}
                      onDoubleClick={() => (n.ep ? sendFlowToRepeater(n.ep.lastFlowId, true) : toggle(n))}
                      onContextMenu={(e) => openNodeMenu(e, n)}
                      title={n.ep ? `${n.ep.method} ${endpointURL(n.ep)}` : nodeURL(n)}
                    >
                      <span className="twisty" onMouseDown={(e) => { e.stopPropagation(); if (n.kind !== 'endpoint') toggle(n) }}>
                        {n.kind !== 'endpoint' && <ChevronIcon open={open} />}
                      </span>
                      <ScopeMark state={n.scope} />
                      {n.kind === 'origin' && <span className={`ticon ${n.origin.startsWith('https') ? 'tls' : ''}`}><GlobeIcon /></span>}
                      {n.kind === 'dir' && <span className="ticon"><FolderIcon /></span>}
                      {n.ep && <span className={`tmethod m-${n.ep.method}`}>{n.ep.method}</span>}
                      <span className="tlabel">{n.label}</span>
                      {n.ep ? (
                        <span className={`tmeta mono ${statusClass(n.status)}`}>{n.status || '—'}</span>
                      ) : (
                        <span className="tmeta">{fmt(n.count)}</span>
                      )}
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        </div>

        <Split dir="v" initial={0.42} storageKey="target-right" min={80}>
          <div className="contents">
            <div className="pane-header"><span className="pane-title" title={contentsTitle}>{contentsTitle}</span></div>
            <div className="pane-body">
              {!sel ? (
                <div className="empty">Select a host, folder or endpoint.</div>
              ) : sel.ep ? (
                <VTable
                  cols={flowCols}
                  rows={flows}
                  rowKey={(f) => f.id}
                  selected={contentsSel}
                  onSelect={(f) => openDetails(f.id)}
                  onActivate={(f) => sendFlowToRepeater(f.id, true)}
                  onContextMenu={flowRowMenu}
                  rowClass={(f) => (f.highlight ? 'hl-' + f.highlight : '')}
                  empty="The requests for this endpoint were deleted from HTTP History."
                />
              ) : (
                <VTable
                  cols={epCols}
                  rows={under}
                  rowKey={(e) => e.id}
                  selected={contentsSel !== null ? under.find((e) => e.lastFlowId === contentsSel)?.id ?? null : null}
                  onSelect={(e) => openDetails(e.lastFlowId)}
                  onActivate={(e) => reveal('e:' + e.id)}
                  onContextMenu={epRowMenu}
                  rowClass={(e) => (scopeDefined && !e.inScope ? 'dim' : '')}
                />
              )}
            </div>
          </div>
          <div className="detail">
            {detail === 'missing' ? (
              <div className="empty">This request was deleted from HTTP History.</div>
            ) : detail ? (
              <WithInspector id="target" inspector={(close) => (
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
                <Split dir="h" initial={0.5} storageKey="target-detail" stackBelow={700}>
                  <MessageViewer
                    title={<>{`Request #${detail.id} · ${detail.method} ${detail.url}`}<ProtoChip client={detail.clientProto} upstream={detail.upstreamProto} kind={detail.source === 'proxy' ? 'proxy' : 'repeater'} /></>}
                    msg={ver.request}
                    prefKey="target-req"
                    onSelectRaw={link.selectRequest}
                    locate={link.locate.request}
                    actions={<>{ver.toggle('request')}<button className="small" onClick={() => sendFlowToRepeater(detail.id, true)}>Repeater</button></>}
                  />
                  <MessageViewer
                    title={<>{`Response ${detail.status || ''} · ${detail.durationMs} ms`}{serverProtoChip(detail)}</>}
                    msg={ver.response}
                    prefKey="target-resp"
                    onSelectRaw={link.selectResponse}
                    locate={link.locate.response}
                    emptyText={detail.error ? `No response: ${detail.error}` : 'No response'}
                    actions={ver.toggle('response')}
                  />
                </Split>
              </WithInspector>
            ) : (
              <div className="empty">Select an endpoint or a request to see the request and response.</div>
            )}
          </div>
        </Split>
      </Split>

      <ContextMenu menu={active ? menu : null} onClose={() => setMenu(null)} />
      {active && confirm && (
        <Dialog
          title="Remove from Site Map"
          width={440}
          onClose={() => setConfirm(null)}
          footer={
            <div className="dlg-buttons">
              <span className="spacer" />
              <button onClick={() => setConfirm(null)}>Cancel</button>
              <button className="primary" autoFocus onClick={() => { removeEndpoints(confirm.ids); setConfirm(null) }}>Remove {fmt(confirm.ids.length)} entries</button>
            </div>
          }
        >
          <p className="dlg-text">
            Remove the {fmt(confirm.ids.length)} entries under <code>{nodeURL(confirm.node)}</code> from the Site Map?
            {filtering && <> Only entries shown by the current filter are removed.</>}
          </p>
          <p className="dlg-text muted">Their requests stay in HTTP History, and entries reappear if their URLs are visited again.</p>
        </Dialog>
      )}
    </div>
  )
}

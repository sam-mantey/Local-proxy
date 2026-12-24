import type { FlowSummary } from './types'
import { fmtBytes, statusClass } from './http'

/** A History table column. */
export interface Col {
  id: string
  label: string // full name, used in the column manager
  head: string // header text
  width: number // default width in px
  grow?: boolean // takes up spare horizontal space
  align?: 'right'
  cls?: string
  cell: (r: FlowSummary) => React.ReactNode
  cellClass?: (r: FlowSummary) => string
}

const pad = (n: number) => String(n).padStart(2, '0')

export function fmtDateTime(iso: string): string {
  const d = new Date(iso)
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`
}

const hostCell = (r: FlowSummary) => (
  <>
    {r.scheme === 'https' && <span className="lock" title="HTTPS">🔒</span>}
    {r.host}
    {(r.scheme === 'https' ? r.port !== 443 : r.port !== 80) ? `:${r.port}` : ''}
  </>
)

const tags = (r: FlowSummary) => (
  <>
    {r.edited && <span className="tag">edited</span>}
    {r.notes && <span className="tag note">note</span>}
  </>
)

export const COLUMNS: Col[] = [
  { id: 'id', label: 'Request ID', head: '#', width: 58, align: 'right', cls: 'c-id', cell: (r) => r.id },
  { id: 'host', label: 'Host', head: 'Host', width: 190, cell: hostCell },
  { id: 'method', label: 'Method', head: 'Method', width: 68, cls: 'c-mono c-bold', cell: (r) => r.method, cellClass: (r) => 'm-' + r.method },
  { id: 'url', label: 'URL', head: 'URL', width: 380, grow: true, cls: 'c-mono', cell: (r) => <>{r.url}{tags(r)}</> },
  { id: 'path', label: 'Path', head: 'Path', width: 260, grow: true, cls: 'c-mono', cell: (r) => <>{r.path}{tags(r)}</> },
  { id: 'status', label: 'Status Code', head: 'Status', width: 62, cls: 'c-mono c-bold', cell: (r) => r.status || (r.error ? 'ERR' : '—'), cellClass: (r) => statusClass(r.status) },
  { id: 'length', label: 'Length', head: 'Length', width: 78, align: 'right', cls: 'c-dim', cell: (r) => (r.status ? fmtBytes(r.respLen) : '') },
  { id: 'mime', label: 'MIME Type', head: 'MIME type', width: 92, cls: 'c-dim', cell: (r) => r.mime.replace(/^(application|text)\//, '') },
  { id: 'ext', label: 'File Extension', head: 'Ext', width: 52, cls: 'c-dim', cell: (r) => r.ext },
  { id: 'title', label: 'Page Title', head: 'Title', width: 180, cell: (r) => r.title },
  { id: 'ip', label: 'IP Address', head: 'IP', width: 112, cls: 'c-mono c-dim', cell: (r) => r.ip },
  { id: 'port', label: 'Port', head: 'Port', width: 54, align: 'right', cls: 'c-mono c-dim', cell: (r) => r.port },
  { id: 'time', label: 'Time', head: 'Time', width: 126, cls: 'c-mono c-dim', cell: (r) => fmtDateTime(r.time) },
  { id: 'notes', label: 'Notes', head: 'Notes', width: 180, cell: (r) => r.notes },
  { id: 'duration', label: 'Duration (ms)', head: 'ms', width: 54, align: 'right', cls: 'c-mono c-dim', cell: (r) => r.durationMs },
  { id: 'source', label: 'Source', head: 'Source', width: 70, cell: (r) => r.source, cellClass: (r) => 'src-' + r.source },
  { id: 'proto', label: 'HTTP Version (client side)', head: 'Protocol', width: 74, cls: 'c-mono c-dim',
    cell: (r) => <span title={protoTitle(r)}>{r.clientProto || '—'}{r.upstreamProto && r.clientProto && r.upstreamProto !== r.clientProto ? ' ⇄' : ''}</span> },
  { id: 'upstream', label: 'HTTP Version (upstream)', head: 'Upstream', width: 74, cls: 'c-mono c-dim', cell: (r) => r.upstreamProto || '—' },
]

function protoTitle(r: FlowSummary): string {
  if (!r.clientProto) return 'HTTP version not recorded for this flow'
  const side = r.source === 'proxy' ? 'Client → LightProxy' : 'Written as'
  const up = r.upstreamProto ? `\nLightProxy → server: ${r.upstreamProto}` : ''
  return `${side}: ${r.clientProto}${up}${r.upstreamProto && r.upstreamProto !== r.clientProto ? ' (translated)' : ''}`
}

const BY_ID = new Map(COLUMNS.map((c) => [c.id, c]))
export const colById = (id: string) => BY_ID.get(id)

/** Persisted table layout: every column in display order, plus which are hidden. */
export interface Layout {
  order: string[]
  hidden: string[]
  widths: Record<string, number>
}

export const DEFAULT_LAYOUT: Layout = {
  order: ['id', 'host', 'method', 'path', 'status', 'length', 'mime', 'ext', 'title', 'proto', 'ip', 'time', 'duration', 'source', 'url', 'port', 'notes', 'upstream'],
  hidden: ['url', 'port', 'notes', 'upstream'],
  widths: {},
}

/** Columns added in a later version that saved layouts show right away (id → column it follows). */
const SHOWN_WHEN_ADDED: Record<string, string> = { proto: 'title' }

/** Repair a saved layout: drop unknown columns, append ones added since it was saved. */
export function normalizeLayout(saved: Partial<Layout> | null | undefined): Layout {
  const order = (saved?.order ?? []).filter((id, i, a) => BY_ID.has(id) && a.indexOf(id) === i)
  if (order.length === 0) return DEFAULT_LAYOUT
  const hidden = (saved?.hidden ?? []).filter((id) => BY_ID.has(id))
  for (const id of DEFAULT_LAYOUT.order) {
    if (!order.includes(id)) {
      // New columns join saved layouts hidden, except the ones listed in
      // SHOWN_WHEN_ADDED, which are shown before the column they follow by default.
      const after = SHOWN_WHEN_ADDED[id]
      if (after !== undefined && order.includes(after)) order.splice(order.indexOf(after) + 1, 0, id)
      else {
        order.push(id)
        if (after === undefined) hidden.push(id)
      }
    }
  }
  const widths: Record<string, number> = {}
  for (const [id, w] of Object.entries(saved?.widths ?? {})) if (BY_ID.has(id) && w >= 30 && w <= 2000) widths[id] = Math.round(w)
  return { order, hidden, widths }
}

export const MIN_COL_WIDTH = 36
export const colWidth = (l: Layout, c: Col) => l.widths[c.id] ?? c.width
export const visibleCols = (l: Layout) => l.order.filter((id) => !l.hidden.includes(id)).map((id) => BY_ID.get(id)!)

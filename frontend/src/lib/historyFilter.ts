import type { Filter } from './types'

export const MIME_CATS: { id: string; label: string; hint?: string }[] = [
  { id: 'html', label: 'HTML' },
  { id: 'script', label: 'Script', hint: 'JavaScript and JSON' },
  { id: 'xml', label: 'XML' },
  { id: 'css', label: 'CSS' },
  { id: 'image', label: 'Images' },
  { id: 'flash', label: 'Flash' },
  { id: 'text', label: 'Other text' },
  { id: 'binary', label: 'Other binary' },
]

export const STATUS_CLASSES: { id: string; label: string; desc: string }[] = [
  { id: '2', label: '2xx', desc: 'Success' },
  { id: '3', label: '3xx', desc: 'Redirection' },
  { id: '4', label: '4xx', desc: 'Client errors' },
  { id: '5', label: '5xx', desc: 'Server errors' },
]

/** The History filter as edited in the Filter dialog and the toolbar. */
export interface HistoryFilter {
  inScope: boolean
  hideNoResponse: boolean
  paramsOnly: boolean
  mime: Record<string, boolean> // category id -> shown
  status: Record<string, boolean> // class id -> shown
  search: string
  regex: boolean
  caseSensitive: boolean
  negative: boolean
  showExtOn: boolean
  showExt: string
  hideExtOn: boolean
  hideExt: string
  notesOnly: boolean
  highlightedOnly: boolean
  listenerPort: string
  // Quick filters set from the toolbar / context menu.
  host: string
  method: string
  source: string
}

const all = (ids: { id: string }[], v: boolean) => Object.fromEntries(ids.map((x) => [x.id, v]))

/** Shows every captured item. */
export const SHOW_ALL: HistoryFilter = {
  inScope: false, hideNoResponse: false, paramsOnly: false,
  mime: all(MIME_CATS, true), status: all(STATUS_CLASSES, true),
  search: '', regex: false, caseSensitive: false, negative: false,
  showExtOn: false, showExt: 'asp,aspx,jsp,php',
  hideExtOn: false, hideExt: 'js,css,png,jpg,jpeg,gif,svg,ico,woff,woff2',
  notesOnly: false, highlightedOnly: false, listenerPort: '',
  host: '', method: '', source: '',
}

/** "Show All" in the dialog: every option that restricts the view is turned off. */
export function showAll(f: HistoryFilter): HistoryFilter {
  return { ...SHOW_ALL, showExt: f.showExt, hideExt: f.hideExt }
}

/** "Hide All" in the dialog: every MIME type and status class unticked, and items without responses hidden. */
export function hideAll(f: HistoryFilter): HistoryFilter {
  return { ...f, hideNoResponse: true, mime: all(MIME_CATS, false), status: all(STATUS_CLASSES, false) }
}

/** Merge a saved (possibly older or partial) filter over the defaults. */
export function normalizeFilter(saved: Partial<HistoryFilter> | null | undefined): HistoryFilter {
  const s = saved ?? {}
  return { ...SHOW_ALL, ...s, mime: { ...SHOW_ALL.mime, ...(s.mime ?? {}) }, status: { ...SHOW_ALL.status, ...(s.status ?? {}) } }
}

export const parseExts = (s: string) => s.split(/[\s,;]+/).map((x) => x.trim().replace(/^\./, '').toLowerCase()).filter(Boolean)

export function sameFilter(a: HistoryFilter, b: HistoryFilter): boolean {
  return JSON.stringify(toBackend(a)) === JSON.stringify(toBackend(b)) &&
    a.showExt === b.showExt && a.hideExt === b.hideExt && a.regex === b.regex &&
    a.caseSensitive === b.caseSensitive && a.negative === b.negative
}

/** Translate to the backend query. Only restrictive options are sent. */
export function toBackend(f: HistoryFilter): Filter {
  const out: Filter = {}
  if (f.inScope) out.scopeOnly = true
  if (f.hideNoResponse) out.hideNoResponse = true
  if (f.paramsOnly) out.paramsOnly = true
  const hm = MIME_CATS.filter((c) => !f.mime[c.id]).map((c) => c.id)
  if (hm.length) out.hideMime = hm
  const hs = STATUS_CLASSES.filter((c) => !f.status[c.id]).map((c) => Number(c.id))
  if (hs.length) out.hideStatus = hs
  if (f.regex ? f.search !== '' : f.search.trim() !== '') {
    out.query = f.search
    if (f.regex) out.regex = true
    if (f.caseSensitive) out.caseSensitive = true
    if (f.negative) out.negative = true
  }
  if (f.showExtOn && parseExts(f.showExt).length) out.showExt = parseExts(f.showExt)
  if (f.hideExtOn && parseExts(f.hideExt).length) out.hideExt = parseExts(f.hideExt)
  if (f.notesOnly) out.notesOnly = true
  if (f.highlightedOnly) out.highlightedOnly = true
  const port = parseInt(f.listenerPort, 10)
  if (port > 0) out.listenerPort = port
  if (f.host.trim()) out.host = f.host.trim()
  if (f.method) out.method = f.method
  if (f.source) out.source = f.source
  return out
}

/** True when the filter hides nothing. */
export const isShowAll = (f: HistoryFilter) => Object.keys(toBackend(f)).length === 0

/** Short human-readable description of each active restriction. */
export function describeFilter(f: HistoryFilter): string[] {
  const b = toBackend(f)
  const parts: string[] = []
  if (b.scopeOnly) parts.push('in-scope only')
  if (b.hideNoResponse) parts.push('with responses only')
  if (b.paramsOnly) parts.push('parameterized only')
  if (b.hideMime) {
    const shown = MIME_CATS.filter((c) => f.mime[c.id])
    if (shown.length === 0) parts.push('all MIME types hidden')
    else if (shown.length <= 3) parts.push('MIME: only ' + shown.map((c) => c.label).join(', '))
    else parts.push('hiding ' + MIME_CATS.filter((c) => !f.mime[c.id]).map((c) => c.label).join(', '))
  }
  if (b.hideStatus) {
    const hidden = STATUS_CLASSES.filter((c) => !f.status[c.id])
    parts.push(hidden.length === STATUS_CLASSES.length ? 'all status codes hidden' : 'hiding ' + hidden.map((c) => c.label).join(', '))
  }
  if (b.query !== undefined) {
    const q = b.query.length > 28 ? b.query.slice(0, 28) + '…' : b.query
    parts.push(`${b.negative ? 'not matching' : 'matching'} ${b.regex ? `/${q}/` : `“${q}”`}${b.caseSensitive ? ' (case-sensitive)' : ''}`)
  }
  if (b.showExt) parts.push('only .' + b.showExt.join(', .'))
  if (b.hideExt) parts.push(b.hideExt.length > 4 ? `hiding ${b.hideExt.length} extensions` : 'hiding .' + b.hideExt.join(', .'))
  if (b.notesOnly) parts.push('with notes')
  if (b.highlightedOnly) parts.push('highlighted')
  if (b.listenerPort) parts.push('listener :' + b.listenerPort)
  if (b.host) parts.push('host ' + b.host)
  if (b.method) parts.push(b.method)
  if (b.source) parts.push('source ' + b.source)
  return parts
}

// Builds the Site Map tree from the flat list of endpoints the backend keeps:
// origin (scheme://host[:port]) → directories → endpoints (method + path).
import type { Endpoint, ScopeRule, SiteMapWire } from './types'

export type ScopeState = 'in' | 'out' | 'excluded' | 'mixed'
export type NodeKind = 'origin' | 'dir' | 'endpoint'

export interface TreeNode {
  key: string
  kind: NodeKind
  label: string
  origin: string // scheme://host[:port]
  host: string
  path: string // directory path ('' for the origin) or endpoint path
  ep?: Endpoint
  children: TreeNode[]
  parent: TreeNode | null
  depth: number
  count: number // endpoints beneath (1 for an endpoint)
  hits: number
  scope: ScopeState
  status: number // endpoints: latest status; others: 0
}

const defaultPort = (scheme: string) => (scheme === 'https' ? 443 : 80)

export function originOf(e: { scheme: string; host: string; port: number }): string {
  const h = e.host.includes(':') ? `[${e.host}]` : e.host
  return `${e.scheme}://${h}${e.port === defaultPort(e.scheme) ? '' : ':' + e.port}`
}

export const endpointURL = (e: Endpoint) => originOf(e) + e.path

export const epScope = (e: Endpoint): ScopeState => (e.inScope ? 'in' : e.excluded ? 'excluded' : 'out')

function mergeScope(a: ScopeState | null, b: ScopeState): ScopeState {
  if (a === null || a === b) return b
  if (a === 'in' || b === 'in' || a === 'mixed' || b === 'mixed') return 'mixed'
  return 'out' // a mix of excluded and simply not included
}

const collator = new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' })
const METHOD_ORDER: Record<string, number> = { GET: 0, POST: 1, PUT: 2, PATCH: 3, DELETE: 4, OPTIONS: 5, HEAD: 6 }

// Natural-order sort key: case-insensitive, digit runs compared by value.
// Plain string comparison of these keys is far cheaper than Intl.Collator
// when sorting folders with thousands of entries.
const DIGITS = /\d/
const naturalKey = (s: string) => {
  const l = s.toLowerCase()
  return DIGITS.test(l) ? l.replace(/\d+/g, (d) => d.replace(/^0+(?=\d)/, '').padStart(16, '0')) : l
}

function sortChildren(n: TreeNode) {
  if (n.children.length > 1) {
    const keyed = n.children.map((c) => ({
      c,
      rank: c.kind === 'dir' ? 0 : c.path === n.path ? 1 : 2, // folders, then the folder's own resource, then the rest
      key: naturalKey(c.label),
      m: METHOD_ORDER[c.ep?.method ?? ''] ?? 9,
    }))
    keyed.sort((a, b) => a.rank - b.rank || (a.key < b.key ? -1 : a.key > b.key ? 1 : 0) || a.m - b.m)
    n.children = keyed.map((k) => k.c)
  }
  for (const c of n.children) sortChildren(c)
}

function finish(n: TreeNode, depth: number): void {
  n.depth = depth
  if (n.kind === 'endpoint') return
  let count = 0, hits = 0
  let scope: ScopeState | null = null
  for (const c of n.children) {
    c.parent = n
    finish(c, depth + 1)
    count += c.count
    hits += c.hits
    scope = mergeScope(scope, c.scope)
  }
  n.count = count
  n.hits = hits
  n.scope = scope ?? 'out'
}

/** Build the tree. Endpoints are grouped by origin, then by path segment. */
export function buildTree(endpoints: Endpoint[]): TreeNode[] {
  const origins = new Map<string, { node: TreeNode; eps: Endpoint[] }>()
  for (const e of endpoints) {
    const o = originOf(e)
    let g = origins.get(o)
    if (!g) {
      g = { node: { key: 'o:' + o, kind: 'origin', label: o, origin: o, host: e.host, path: '', children: [], parent: null, depth: 0, count: 0, hits: 0, scope: 'out', status: 0 }, eps: [] }
      origins.set(o, g)
    }
    g.eps.push(e)
  }
  const roots: TreeNode[] = []
  for (const { node: root, eps } of origins.values()) {
    const dirs = new Map<string, TreeNode>() // dir path ("/a/b") -> node
    // Find or create the directory for segs[0..n), walking down from the origin.
    const dirFor = (segs: string[], n: number): TreeNode => {
      let node = root
      let p = ''
      for (let i = 0; i < n; i++) {
        p += '/' + segs[i]
        let d = dirs.get(p)
        if (!d) {
          d = { key: 'd:' + root.origin + p, kind: 'dir', label: '/' + segs[i], origin: root.origin, host: root.host, path: p, children: [], parent: node, depth: 0, count: 0, hits: 0, scope: 'out', status: 0 }
          dirs.set(p, d)
          node.children.push(d)
        }
        node = d
      }
      return node
    }
    // "/a/b" -> ["a","b"], "/" -> [""], "/a/" -> ["a",""]
    const segsOf = eps.map((e) => e.path.split('/').slice(1))
    // Pass 1: every endpoint's parent directories.
    for (const segs of segsOf) dirFor(segs, segs.length - 1)
    // Pass 2: place endpoints. A resource whose path is also a directory
    // (GET /api/users next to GET /api/users/12) goes inside that directory.
    eps.forEach((e, i) => {
      const segs = segsOf[i]
      const last = segs[segs.length - 1]
      let parent = dirFor(segs, segs.length - 1)
      let label = '/' + last
      if (last === '') {
        label = segs.length > 1 ? '/' + segs[segs.length - 2] + '/' : '/'
      } else {
        const own = dirs.get(e.path)
        if (own) parent = own
      }
      parent.children.push({
        key: 'e:' + e.id, kind: 'endpoint', label, origin: root.origin, host: root.host, path: e.path, ep: e,
        children: [], parent, depth: 0, count: 1, hits: e.hits, scope: epScope(e), status: e.status,
      })
    })
    sortChildren(root)
    finish(root, 0)
    roots.push(root)
  }
  roots.sort((a, b) => collator.compare(a.host, b.host) || collator.compare(a.origin, b.origin))
  return roots
}

/** Visible rows: a depth-first walk that only descends into expanded nodes. */
export function flatten(roots: TreeNode[], isOpen: (n: TreeNode) => boolean): TreeNode[] {
  const out: TreeNode[] = []
  const walk = (n: TreeNode) => {
    out.push(n)
    if (n.kind !== 'endpoint' && isOpen(n)) for (const c of n.children) walk(c)
  }
  for (const r of roots) walk(r)
  return out
}

/** All endpoints at or below a node. */
export function endpointsUnder(n: TreeNode): Endpoint[] {
  if (n.ep) return [n.ep]
  const out: Endpoint[] = []
  const walk = (x: TreeNode) => {
    if (x.ep) out.push(x.ep)
    for (const c of x.children) walk(c)
  }
  walk(n)
  return out
}

/** URL a node stands for (used for copying and scope checks). */
export function nodeURL(n: TreeNode): string {
  if (n.kind === 'origin') return n.origin + '/'
  return n.origin + n.path
}

/** The scope rule "Add to scope" creates for a node. */
export function ruleFor(n: TreeNode, subdomains = false): Pick<ScopeRule, 'type' | 'pattern'> {
  switch (n.kind) {
    case 'origin':
      return { type: 'host', pattern: (subdomains ? '*.' : '') + n.host }
    case 'dir':
      return { type: 'prefix', pattern: n.origin + n.path }
    default:
      return { type: 'exact', pattern: n.origin + n.path }
  }
}

export interface SiteFilter {
  search: string
  host: string
  method: string
  status: string // '', '2', '3', '4', '5', '0' (no response)
  scope: string // '', 'in', 'out'
}

export const NO_FILTER: SiteFilter = { search: '', host: '', method: '', status: '', scope: '' }

export const filterActive = (f: SiteFilter) => !!(f.search.trim() || f.host.trim() || f.method || f.status || f.scope)

export function filterEndpoints(eps: Endpoint[], f: SiteFilter): Endpoint[] {
  if (!filterActive(f)) return eps
  const q = f.search.trim().toLowerCase()
  const host = f.host.trim().toLowerCase()
  const st = f.status === '' ? -1 : Number(f.status)
  return eps.filter((e) => {
    if (host && !e.host.includes(host)) return false
    if (f.method && e.method !== f.method) return false
    if (st === 0 && e.status !== 0) return false
    if (st > 0 && Math.floor(e.status / 100) !== st) return false
    if (f.scope === 'in' && !e.inScope) return false
    if (f.scope === 'out' && e.inScope) return false
    if (q && !(`${e.method} ${endpointURL(e)} ${e.title}`.toLowerCase().includes(q))) return false
    return true
  })
}

/** Expand a compact backend page into Endpoint objects. */
export function decodeSiteMap(p: SiteMapWire): Endpoint[] {
  return p.rows.map(([id, o, method, path, hits, firstSeen, lastSeen, lastFlowId, status, mime, title, respLen, flags]) => {
    const [scheme, host, port] = p.origins[o]
    return {
      id, scheme, host, port, method, path, hits, firstSeen, lastSeen, lastFlowId, status, mime, title, respLen,
      params: (flags & 1) !== 0, inScope: (flags & 2) !== 0, excluded: (flags & 4) !== 0,
    }
  })
}

/**
 * Fetch every page after a cursor. Each reply is kept small because the
 * desktop bridge evaluates replies as one script and chokes on huge ones.
 */
export async function fetchSiteMap(
  after: number,
  page: (after: number) => Promise<SiteMapWire>,
  onProgress?: (loaded: number) => void,
): Promise<{ endpoints: Endpoint[]; cursor: number }> {
  const endpoints: Endpoint[] = []
  let cursor = after
  for (;;) {
    const p = await page(cursor)
    for (const e of decodeSiteMap(p)) endpoints.push(e)
    cursor = Math.max(cursor, p.cursor)
    onProgress?.(endpoints.length)
    if (!p.more) return { endpoints, cursor }
  }
}

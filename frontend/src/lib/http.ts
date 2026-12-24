import type { FlowDetail } from './types'

export function fmtBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / 1024 / 1024).toFixed(1)} MB`
}

export function fmtTime(iso: string): string {
  const d = new Date(iso)
  return d.toLocaleTimeString(undefined, { hour12: false }) + '.' + String(d.getMilliseconds()).padStart(3, '0')
}

export function statusClass(s: number): string {
  if (!s) return 'st-none'
  if (s < 300) return 'st-2xx'
  if (s < 400) return 'st-3xx'
  if (s < 500) return 'st-4xx'
  return 'st-5xx'
}

/** Split a raw HTTP message into head and body at the first blank line. */
export function splitMessage(raw: string): { head: string; body: string; sep: string } {
  const m = raw.match(/\r?\n\r?\n/)
  if (!m || m.index === undefined) return { head: raw, body: '', sep: '' }
  return { head: raw.slice(0, m.index), body: raw.slice(m.index + m[0].length), sep: m[0] }
}

/** Token for syntax highlighting. */
export interface Tok { t: string; c?: string }

const METHOD_RE = /^([A-Z]+) (\S+) (HTTP\/[\d.]+)$/
const STATUS_RE = /^(HTTP\/[\d.]+) (\d{3})(.*)$/

/** Tokenise a raw HTTP message for the highlighted editor. */
export function highlightHttp(raw: string): Tok[] {
  const out: Tok[] = []
  const { head, body, sep } = splitMessage(raw)
  const lines = head.split('\n')
  lines.forEach((line, i) => {
    const nl = i < lines.length - 1 ? '\n' : ''
    const cr = line.endsWith('\r') ? '\r' : ''
    const l = cr ? line.slice(0, -1) : line
    if (i === 0) {
      let m = l.match(METHOD_RE)
      if (m) {
        out.push({ t: m[1], c: 'h-method' }, { t: ' ' }, ...highlightTarget(m[2]), { t: ' ' }, { t: m[3], c: 'h-proto' })
      } else if ((m = l.match(STATUS_RE))) {
        const code = parseInt(m[2], 10)
        out.push({ t: m[1], c: 'h-proto' }, { t: ' ' }, { t: m[2], c: 'h-status ' + statusClass(code) }, { t: m[3], c: 'h-reason' })
      } else out.push({ t: l })
    } else {
      // HTTP/2 pseudo-headers (":authority: x") start with a colon.
      const idx = l.indexOf(':', l.startsWith(':') ? 1 : 0)
      if (idx > 0) out.push({ t: l.slice(0, idx), c: 'h-hname' }, { t: ':', c: 'h-punct' }, { t: l.slice(idx + 1), c: 'h-hval' })
      else out.push({ t: l })
    }
    out.push({ t: cr + nl })
  })
  if (sep) out.push({ t: sep })
  if (body) out.push(...highlightBody(body))
  return out
}

function highlightTarget(t: string): Tok[] {
  const q = t.indexOf('?')
  if (q < 0) return [{ t, c: 'h-path' }]
  const out: Tok[] = [{ t: t.slice(0, q), c: 'h-path' }, { t: '?', c: 'h-punct' }]
  t.slice(q + 1).split('&').forEach((kv, i) => {
    if (i) out.push({ t: '&', c: 'h-punct' })
    const e = kv.indexOf('=')
    if (e < 0) out.push({ t: kv, c: 'h-pname' })
    else out.push({ t: kv.slice(0, e), c: 'h-pname' }, { t: '=', c: 'h-punct' }, { t: kv.slice(e + 1), c: 'h-pval' })
  })
  return out
}

const BODY_HL_LIMIT = 200_000
const JSON_TOKEN = /("(?:[^"\\]|\\.)*")(\s*:)?|\b(true|false|null)\b|(-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)/g

function highlightBody(body: string): Tok[] {
  if (body.length > BODY_HL_LIMIT) return [{ t: body }]
  const trimmed = body.trimStart()
  if (trimmed.startsWith('{') || trimmed.startsWith('[')) {
    const out: Tok[] = []
    let last = 0
    for (const m of body.matchAll(JSON_TOKEN)) {
      const i = m.index ?? 0
      if (i > last) out.push({ t: body.slice(last, i) })
      if (m[1]) {
        out.push({ t: m[1], c: m[2] ? 'j-key' : 'j-str' })
        if (m[2]) out.push({ t: m[2], c: 'h-punct' })
      } else if (m[3]) out.push({ t: m[3], c: 'j-lit' })
      else out.push({ t: m[4], c: 'j-num' })
      last = i + m[0].length
    }
    if (last < body.length) out.push({ t: body.slice(last) })
    return out
  }
  if (trimmed.startsWith('<')) {
    const out: Tok[] = []
    let last = 0
    for (const m of body.matchAll(/<\/?[A-Za-z!?][^>]*>/g)) {
      const i = m.index ?? 0
      if (i > last) out.push({ t: body.slice(last, i) })
      out.push({ t: m[0], c: 'x-tag' })
      last = i + m[0].length
    }
    if (last < body.length) out.push({ t: body.slice(last) })
    return out
  }
  return [{ t: body }]
}

/** Pretty-print a body if it is JSON; otherwise return it unchanged. */
export function prettyBody(body: string, contentType: string): { text: string; kind: string } {
  const t = body.trim()
  if (/json/i.test(contentType) || t.startsWith('{') || t.startsWith('[')) {
    try {
      return { text: JSON.stringify(JSON.parse(t), null, 2), kind: 'json' }
    } catch { /* not JSON */ }
  }
  if (/html/i.test(contentType)) return { text: body, kind: 'html' }
  return { text: body, kind: 'text' }
}

function shq(s: string): string {
  return `'${s.replace(/'/g, `'\\''`)}'`
}

/** Build a curl command reproducing the request. */
export function toCurl(f: FlowDetail): string {
  const { head, body } = splitMessage(f.request.raw)
  const lines = head.split(/\r?\n/)
  const [method] = lines[0].split(' ')
  const parts = ['curl', '-i', '-s', '-k']
  // Ask for the HTTP version the client used, so the replay is comparable.
  const proto = f.clientProto || protoOfRaw(f.request.raw)
  if (proto === 'HTTP/2') parts.push('--http2')
  else if (proto === 'HTTP/1.0') parts.push('--http1.0')
  if (method !== 'GET' || body) parts.push('-X', method)
  parts.push(shq(f.url))
  for (const l of lines.slice(1)) {
    const i = l.indexOf(':')
    if (i <= 0) continue // includes HTTP/2 pseudo-headers (":authority"), which curl derives from the URL
    const name = l.slice(0, i).trim()
    if (/^(host|content-length|connection)$/i.test(name)) continue
    parts.push('-H', shq(`${name}: ${l.slice(i + 1).trim()}`))
  }
  if (body) parts.push('--data-binary', shq(body))
  return parts.join(' ')
}

export interface DiffLine { type: 'same' | 'add' | 'del'; text: string; a?: number; b?: number }

/** Line-level LCS diff (bounded for responsiveness). */
export function lineDiff(a: string, b: string, cap = 4000): DiffLine[] {
  const al = a.split('\n').slice(0, cap)
  const bl = b.split('\n').slice(0, cap)
  let pre = 0
  while (pre < al.length && pre < bl.length && al[pre] === bl[pre]) pre++
  let suf = 0
  while (suf < al.length - pre && suf < bl.length - pre && al[al.length - 1 - suf] === bl[bl.length - 1 - suf]) suf++
  const x = al.slice(pre, al.length - suf)
  const y = bl.slice(pre, bl.length - suf)
  const n = x.length, m = y.length
  const out: DiffLine[] = []
  for (let i = 0; i < pre; i++) out.push({ type: 'same', text: al[i], a: i + 1, b: i + 1 })
  if (n * m > 4_000_000) {
    // Too large for LCS: show as block replace.
    x.forEach((t, i) => out.push({ type: 'del', text: t, a: pre + i + 1 }))
    y.forEach((t, j) => out.push({ type: 'add', text: t, b: pre + j + 1 }))
  } else {
    const w = m + 1
    const L = new Uint32Array((n + 1) * w)
    for (let i = n - 1; i >= 0; i--)
      for (let j = m - 1; j >= 0; j--)
        L[i * w + j] = x[i] === y[j] ? L[(i + 1) * w + j + 1] + 1 : Math.max(L[(i + 1) * w + j], L[i * w + j + 1])
    let i = 0, j = 0
    while (i < n || j < m) {
      if (i < n && j < m && x[i] === y[j]) { out.push({ type: 'same', text: x[i], a: pre + i + 1, b: pre + j + 1 }); i++; j++ }
      else if (i < n && (j === m || L[(i + 1) * w + j] >= L[i * w + j + 1])) { out.push({ type: 'del', text: x[i], a: pre + i + 1 }); i++ }
      else { out.push({ type: 'add', text: y[j], b: pre + j + 1 }); j++ }
    }
  }
  for (let k = 0; k < suf; k++) {
    const ai = al.length - suf + k, bi = bl.length - suf + k
    out.push({ type: 'same', text: al[ai], a: ai + 1, b: bi + 1 })
  }
  return out
}

/** Parse "Host" (or HTTP/2 ":authority") and scheme defaults from a raw request for Repeater targets. */
export function targetFromRaw(raw: string, tls: boolean): { host: string; port: number } | null {
  const m = raw.match(/^host:\s*(.+)$/im) ?? raw.match(/^:authority:\s*(.+)$/im)
  if (!m) return null
  const hv = m[1].trim()
  const mm = hv.match(/^\[?([^\]]+?)\]?(?::(\d+))?$/)
  if (!mm) return null
  return { host: mm[1], port: mm[2] ? parseInt(mm[2], 10) : tls ? 443 : 80 }
}

/** Canonical spelling of an HTTP version ("HTTP/2.0" → "HTTP/2"), as the backend records it. */
export function normProto(p: string | null | undefined): string {
  const t = (p ?? '').trim()
  const u = t.toUpperCase()
  if (u === 'HTTP/2.0') return 'HTTP/2'
  if (u === 'HTTP/3.0') return 'HTTP/3'
  return /^HTTP\/[\d.]+$/.test(u) ? u : t
}

/** The version in a raw message's start line ('' if there is none). */
export function protoOfRaw(raw: string | null | undefined): string {
  if (!raw) return ''
  const nl = raw.indexOf('\n')
  const line = (nl < 0 ? raw : raw.slice(0, nl)).replace(/\r$/, '')
  const m = line.match(/^(HTTP\/\S+)\s/i) ?? line.match(/\s(HTTP\/\S+)$/i)
  return m ? normProto(m[1]) : ''
}

/** The version LightProxy sends a request with: its upstream connections are HTTP/1.1, so HTTP/2 is translated. */
export function willSendAs(proto: string): string {
  return proto === 'HTTP/2' || proto === 'HTTP/3' ? 'HTTP/1.1' : proto
}

// Structured parse of a raw HTTP/1.x message for the Inspector. Every item
// records the exact offsets of its parts in the raw text, so the Inspector
// can highlight, locate and edit them without re-serialising the message.
// Parsing is tolerant: malformed input produces warnings, never exceptions.
import { jsonUnescape, urlDecode, utf8Length, xmlUnescape } from './codec.ts'
import { headBounds } from './msgview.ts'

export type Span = [number, number]

export interface HeaderItem {
  index: number
  name: string
  value: string
  nameSpan: Span
  valueSpan: Span
  /** The whole line including its line ending (used for removal). */
  line: Span
  malformed: boolean
}

export type ParamKind = 'query' | 'form' | 'multipart' | 'json' | 'xml' | 'cookie'

export interface Param {
  id: string
  kind: ParamKind
  /** Container: params in the same group share separators (query, form, cookie:<header index>, json, …). */
  group: string
  name: string // decoded
  value: string // decoded
  rawName: string
  rawValue: string
  span: Span // whole item
  nameSpan: Span | null // null when the name cannot be edited (array index, XML path)
  valueSpan: Span
  hasEq: boolean // query/form/cookie: written with '='
  decoded: boolean // value or name shown decoded (differs from raw)
  renamable: boolean
  removable: boolean
  editable: boolean
  jsonType?: 'string' | 'number' | 'boolean' | 'null' | 'object' | 'array'
  file?: { filename: string; contentType: string; size: number }
  xmlAttr?: boolean
}

export interface SetCookie {
  id: string
  header: number
  name: string
  value: string
  attrs: { name: string; value: string | null }[]
  span: Span
}

export interface StructNode {
  label: string
  value?: string
  kind: 'object' | 'array' | 'value' | 'element' | 'attr' | 'text' | 'part'
  span: Span
  children?: StructNode[]
  count?: number
}

export type BodyFormat = 'none' | 'json' | 'xml' | 'html' | 'form' | 'multipart' | 'text' | 'binary'

export interface BodyInfo {
  format: BodyFormat
  contentType: string
  mediaType: string
  charset: string
  boundary: string
  size: number // bytes as present in this message (UTF-8)
  declaredLength: number | null // Content-Length header
  transferEncoding: string
  contentEncoding: string
  error: string
  tree: StructNode | null
  lines: number
}

export interface ParsedMessage {
  kind: 'request' | 'response'
  startLine: Span
  method: { text: string; span: Span } | null
  target: { text: string; span: Span } | null
  proto: { text: string; span: Span } | null
  status: { text: string; span: Span } | null
  reason: { text: string; span: Span } | null
  /** Request target split: path and query string (query without '?'). */
  pathSpan: Span | null
  querySpan: Span | null
  headers: HeaderItem[]
  headEnd: number
  bodyStart: number
  blank: boolean
  eol: '\r\n' | '\n'
  bodyEol: '\r\n' | '\n'
  body: string
  query: Param[]
  cookies: Param[]
  setCookies: SetCookie[]
  bodyParams: Param[]
  bodyInfo: BodyInfo
  warnings: string[]
}

const ANALYSE_LIMIT = 2 << 20 // bodies larger than this are not parsed into parameters
const MAX_PARAMS = 5000

export function header(p: ParsedMessage, name: string): HeaderItem | undefined {
  const n = name.toLowerCase()
  return p.headers.find((h) => !h.malformed && h.name.toLowerCase() === n)
}

/** Parse a request or response. kind is guessed from the start line when omitted. */
export function parseMessage(raw: string, kind?: 'request' | 'response'): ParsedMessage {
  const { headEnd, bodyStart, blank } = headBounds(raw)
  const firstNL = raw.indexOf('\n')
  const slEnd = firstNL < 0 ? raw.length : raw[firstNL - 1] === '\r' ? firstNL - 1 : firstNL
  const startLine: Span = [0, Math.min(slEnd, headEnd)]
  const k = kind ?? (raw.startsWith('HTTP/') ? 'response' : 'request')
  const p: ParsedMessage = {
    kind: k, startLine, method: null, target: null, proto: null, status: null, reason: null,
    pathSpan: null, querySpan: null, headers: [], headEnd, bodyStart, blank,
    eol: firstNL > 0 && raw[firstNL - 1] === '\r' ? '\r\n' : '\n', bodyEol: '\n',
    body: raw.slice(bodyStart), query: [], cookies: [], setCookies: [], bodyParams: [],
    bodyInfo: emptyBody(), warnings: [],
  }
  if (!raw.trim()) {
    p.warnings.push('The message is empty.')
    return p
  }
  parseStartLine(raw, p)
  parseHeaders(raw, p)
  if (!blank && raw.length > startLine[1] + 1) {
    p.warnings.push('No blank line ends the headers, so the message has no body.')
  }
  p.bodyEol = p.body.includes('\r\n') ? '\r\n' : p.eol
  if (k === 'request') {
    parseQuery(raw, p)
    for (const h of p.headers) if (!h.malformed && h.name.toLowerCase() === 'cookie') parseCookieHeader(raw, h, p)
  } else {
    for (const h of p.headers) if (!h.malformed && h.name.toLowerCase() === 'set-cookie') parseSetCookie(h, p)
  }
  analyseBody(raw, p)
  return p
}

function emptyBody(): BodyInfo {
  return { format: 'none', contentType: '', mediaType: '', charset: '', boundary: '', size: 0, declaredLength: null,
    transferEncoding: '', contentEncoding: '', error: '', tree: null, lines: 0 }
}

/** Words of raw[s, e) separated by spaces, with offsets. */
function words(raw: string, s: number, e: number): { text: string; span: Span }[] {
  const out: { text: string; span: Span }[] = []
  let i = s
  while (i < e) {
    while (i < e && raw[i] === ' ') i++
    if (i >= e) break
    const ws = i
    while (i < e && raw[i] !== ' ') i++
    out.push({ text: raw.slice(ws, i), span: [ws, i] })
  }
  return out
}

function parseStartLine(raw: string, p: ParsedMessage) {
  const [s, e] = p.startLine
  const w = words(raw, s, e)
  if (p.kind === 'request') {
    if (w.length < 2) {
      p.warnings.push('The request line should be “METHOD target HTTP/1.1”.')
      if (w[0]) p.method = w[0]
      return
    }
    p.method = w[0]
    const last = w[w.length - 1]
    const hasProto = w.length >= 3 && /^HTTP\//i.test(last.text)
    if (hasProto) p.proto = last
    else p.warnings.push('The request line has no HTTP version (e.g. HTTP/1.1).')
    const tEnd = hasProto ? w[w.length - 2].span[1] : last.span[1]
    p.target = { text: raw.slice(w[1].span[0], tEnd), span: [w[1].span[0], tEnd] }
    if (p.target.text.includes(' ')) p.warnings.push('The request target contains spaces.')
    if (!/^[A-Za-z!#$%&'*+.^_`|~0-9-]+$/.test(p.method.text)) p.warnings.push(`“${p.method.text}” is not a valid method name.`)
  } else {
    if (!w[0] || !/^HTTP\//i.test(w[0].text)) p.warnings.push('The status line should start with HTTP/1.x.')
    if (w[0]) p.proto = w[0]
    if (w[1]) {
      p.status = w[1]
      if (!/^\d{3}$/.test(w[1].text)) p.warnings.push(`“${w[1].text}” is not a three-digit status code.`)
    } else p.warnings.push('The status line has no status code.')
    if (w[2]) {
      const rs = w[2].span[0]
      p.reason = { text: raw.slice(rs, e), span: [rs, e] }
    }
  }
}

function parseHeaders(raw: string, p: ParsedMessage) {
  let ls = raw.indexOf('\n') + 1
  if (ls === 0) return
  let index = 0
  while (ls < p.headEnd) {
    let nl = raw.indexOf('\n', ls)
    if (nl < 0 || nl >= p.headEnd) nl = Math.min(p.headEnd, nl < 0 ? raw.length : nl)
    const lineEnd = nl < raw.length && raw[nl] === '\n' ? nl + 1 : nl
    const contentEnd = raw[nl - 1] === '\r' && nl > ls ? nl - 1 : nl
    if ((raw[ls] === ' ' || raw[ls] === '\t') && p.headers.length) {
      // Obsolete line folding: continuation of the previous header.
      const prev = p.headers[p.headers.length - 1]
      prev.valueSpan = [prev.valueSpan[0], trimEnd(raw, ls, contentEnd)]
      prev.value = raw.slice(prev.valueSpan[0], prev.valueSpan[1])
      prev.line = [prev.line[0], lineEnd]
      p.warnings.push(`Header “${prev.name}” uses obsolete line folding.`)
    } else {
      // HTTP/2 pseudo-header names (":authority") start with a colon.
      const colon = raw.indexOf(':', raw[ls] === ':' ? ls + 1 : ls)
      if (colon < 0 || colon >= contentEnd) {
        p.headers.push({ index: index++, name: raw.slice(ls, contentEnd), value: '', nameSpan: [ls, contentEnd], valueSpan: [contentEnd, contentEnd], line: [ls, lineEnd], malformed: true })
        p.warnings.push(`Line ${index + 1} is not a header (no colon): “${raw.slice(ls, Math.min(contentEnd, ls + 40))}”.`)
      } else {
        let vs = colon + 1
        while (vs < contentEnd && (raw[vs] === ' ' || raw[vs] === '\t')) vs++
        const ve = trimEnd(raw, vs, contentEnd)
        const name = raw.slice(ls, colon)
        if (/[\s]/.test(name)) p.warnings.push(`Header name “${name}” contains whitespace.`)
        p.headers.push({ index: index++, name, value: raw.slice(vs, ve), nameSpan: [ls, colon], valueSpan: [vs, ve], line: [ls, lineEnd], malformed: false })
      }
    }
    if (lineEnd <= ls) break
    ls = lineEnd
  }
}

function trimEnd(raw: string, s: number, e: number) {
  while (e > s && (raw[e - 1] === ' ' || raw[e - 1] === '\t')) e--
  return e
}

/** Split raw[s, e) on sep into name[=value] items. */
function splitPairs(raw: string, s: number, e: number, sep: string, opts: {
  kind: ParamKind; group: string; plus: boolean; decode: boolean; trim: boolean; idBase: string
}): Param[] {
  const out: Param[] = []
  let i = s
  let n = 0
  while (i <= e) {
    let j = raw.indexOf(sep, i)
    if (j < 0 || j > e) j = e
    let a = i, b = j
    if (opts.trim) {
      while (a < b && (raw[a] === ' ' || raw[a] === '\t')) a++
      while (b > a && (raw[b - 1] === ' ' || raw[b - 1] === '\t')) b--
    }
    if (b > a) {
      const eq = raw.indexOf('=', a)
      const hasEq = eq >= 0 && eq < b
      const nameSpan: Span = [a, hasEq ? eq : b]
      const valueSpan: Span = hasEq ? [eq + 1, b] : [b, b]
      const rawName = raw.slice(nameSpan[0], nameSpan[1])
      const rawValue = raw.slice(valueSpan[0], valueSpan[1])
      const name = opts.decode ? urlDecode(rawName, opts.plus) : rawName
      const value = opts.decode ? urlDecode(rawValue, opts.plus) : rawValue
      out.push({
        id: `${opts.idBase}:${n++}`, kind: opts.kind, group: opts.group, name, value, rawName, rawValue,
        span: [a, b], nameSpan, valueSpan, hasEq, decoded: name !== rawName || value !== rawValue,
        renamable: true, removable: true, editable: true,
      })
      if (out.length >= MAX_PARAMS) break
    }
    if (j >= e) break
    i = j + sep.length
  }
  return out
}

function parseQuery(raw: string, p: ParsedMessage) {
  if (!p.target) return
  const [ts, te] = p.target.span
  const t = p.target.text
  let pathStart = ts
  const abs = /^https?:\/\/[^/?#]*/i.exec(t)
  if (abs) pathStart = ts + abs[0].length
  const hash = raw.indexOf('#', pathStart)
  const end = hash >= 0 && hash < te ? hash : te
  const q = raw.indexOf('?', pathStart)
  if (q >= 0 && q < end) {
    p.pathSpan = [pathStart, q]
    p.querySpan = [q + 1, end]
    p.query = splitPairs(raw, q + 1, end, '&', { kind: 'query', group: 'query', plus: true, decode: true, trim: false, idBase: 'q' })
  } else {
    p.pathSpan = [pathStart, end]
  }
}

function parseCookieHeader(raw: string, h: HeaderItem, p: ParsedMessage) {
  const items = splitPairs(raw, h.valueSpan[0], h.valueSpan[1], ';', {
    kind: 'cookie', group: `cookie:${h.index}`, plus: false, decode: false, trim: true, idBase: `c${h.index}`,
  })
  p.cookies.push(...items)
}

function parseSetCookie(h: HeaderItem, p: ParsedMessage) {
  const v = h.value
  const parts = v.split(';')
  const first = parts[0]
  const eq = first.indexOf('=')
  p.setCookies.push({
    id: `sc${h.index}`,
    header: h.index,
    name: (eq >= 0 ? first.slice(0, eq) : first).trim(),
    value: eq >= 0 ? first.slice(eq + 1).trim() : '',
    attrs: parts.slice(1).map((a) => {
      const i = a.indexOf('=')
      return i >= 0 ? { name: a.slice(0, i).trim(), value: a.slice(i + 1).trim() } : { name: a.trim(), value: null }
    }).filter((a) => a.name),
    span: h.valueSpan,
  })
}

function mediaParams(ct: string): Record<string, string> {
  const out: Record<string, string> = {}
  const re = /;\s*([^=;\s]+)\s*=\s*("(?:[^"\\]|\\.)*"|[^;]*)/g
  let m: RegExpExecArray | null
  while ((m = re.exec(ct))) {
    let v = m[2].trim()
    if (v.startsWith('"')) v = v.slice(1, -1).replace(/\\(.)/g, '$1')
    out[m[1].toLowerCase()] = v
  }
  return out
}

function analyseBody(raw: string, p: ParsedMessage) {
  const bi = p.bodyInfo
  const ct = header(p, 'content-type')?.value ?? ''
  bi.contentType = ct
  bi.mediaType = ct.split(';')[0].trim().toLowerCase()
  const mp = mediaParams(ct)
  bi.charset = mp.charset ?? ''
  bi.boundary = mp.boundary ?? ''
  const cl = header(p, 'content-length')
  bi.declaredLength = cl && /^\s*\d+\s*$/.test(cl.value) ? parseInt(cl.value, 10) : null
  bi.transferEncoding = header(p, 'transfer-encoding')?.value ?? ''
  bi.contentEncoding = header(p, 'content-encoding')?.value ?? ''
  const body = p.body
  bi.size = utf8Length(body)
  if (!body.length) return
  let lines = 1
  for (let i = body.indexOf('\n'); i >= 0 && lines < 1e6; i = body.indexOf('\n', i + 1)) lines++
  bi.lines = lines
  if (/[\x00-\x08\x0e-\x1a\x1c-\x1f]/.test(body.slice(0, 8192)) || body.includes('�')) {
    bi.format = 'binary'
    return
  }
  const mt = bi.mediaType
  const trimmed = body.trimStart()
  const big = body.length > ANALYSE_LIMIT
  if (big) bi.error = `The body is larger than ${ANALYSE_LIMIT >> 20} MB, so it is not broken into parameters.`
  const base = p.bodyStart
  if (mt === 'multipart/form-data' || (mt.startsWith('multipart/') && bi.boundary)) {
    bi.format = 'multipart'
    if (!big) parseMultipart(raw, p)
  } else if (mt.includes('json') || ((trimmed[0] === '{' || trimmed[0] === '[') && !mt.includes('html'))) {
    if (big) { bi.format = 'json'; return }
    const r = parseJSONBody(raw, base, raw.length)
    if (r.node) {
      bi.format = 'json'
      bi.tree = jsonTree(raw, r.node, '(root)')
      p.bodyParams = jsonParams(raw, r.node)
    } else if (mt.includes('json')) {
      bi.format = 'json'
      bi.error = r.error
    } else bi.format = 'text'
  } else if (mt === 'application/x-www-form-urlencoded' || (!mt && /^[^\s=&]+=[^\s&]*(&[^\s=&]+=?[^\s&]*)*\s*$/.test(body))) {
    bi.format = 'form'
    if (!big) {
      let e = raw.length
      while (e > base && (raw[e - 1] === '\n' || raw[e - 1] === '\r')) e--
      p.bodyParams = splitPairs(raw, base, e, '&', { kind: 'form', group: 'form', plus: true, decode: true, trim: false, idBase: 'f' })
      bi.tree = { label: '(form)', kind: 'object', span: [base, e], count: p.bodyParams.length,
        children: p.bodyParams.slice(0, 500).map((x) => ({ label: x.name, value: x.value, kind: 'value' as const, span: x.span })) }
    }
  } else if (mt.includes('html')) {
    bi.format = 'html'
  } else if (mt.includes('xml') || /^<\?xml|^<[A-Za-z_][\w:.-]*[\s>/]/.test(trimmed)) {
    if (big) { bi.format = 'xml'; return }
    const r = parseXML(raw, base, raw.length)
    if (r.root) {
      bi.format = 'xml'
      bi.tree = xmlTree(r.root)
      p.bodyParams = xmlParams(raw, r.root)
    } else if (mt.includes('xml')) {
      bi.format = 'xml'
      bi.error = r.error
    } else bi.format = 'text'
  } else {
    bi.format = 'text'
  }
}

// ---- multipart ----

function parseMultipart(raw: string, p: ParsedMessage) {
  const bi = p.bodyInfo
  if (!bi.boundary) {
    bi.error = 'Content-Type has no boundary parameter.'
    return
  }
  const delim = '--' + bi.boundary
  const base = p.bodyStart
  // Delimiters start a line (or the body).
  const at: number[] = []
  let i = raw.indexOf(delim, base)
  while (i >= 0) {
    if (i === base || raw[i - 1] === '\n') at.push(i)
    i = raw.indexOf(delim, i + delim.length)
  }
  if (!at.length) {
    bi.error = `No “${delim}” boundary line was found in the body.`
    return
  }
  const children: StructNode[] = []
  let closed = false
  for (let n = 0; n < at.length; n++) {
    const ds = at[n]
    const afterDelim = ds + delim.length
    if (raw.startsWith('--', afterDelim)) { closed = true; break }
    const lineEnd = raw.indexOf('\n', afterDelim)
    if (lineEnd < 0) break
    const partStart = lineEnd + 1
    const next = n + 1 < at.length ? at[n + 1] : -1
    if (next < 0) { bi.error = 'The final boundary line is missing.'; break }
    // Content ends before the line break that precedes the next delimiter.
    let contentEnd = next
    if (raw[contentEnd - 1] === '\n') contentEnd--
    if (raw[contentEnd - 1] === '\r') contentEnd--
    const hb = partHeadEnd(raw, partStart, contentEnd)
    if (hb < 0) { bi.error = `Part ${n + 1} has no blank line after its headers.`; continue }
    const headText = raw.slice(partStart, hb)
    let contentStart = hb
    if (raw.startsWith('\r\n', contentStart)) contentStart += 2
    else if (raw[contentStart] === '\n') contentStart += 1
    const cd = /content-disposition:([^\r\n]*)/i.exec(headText)
    const ctm = /content-type:\s*([^\r\n]*)/i.exec(headText)
    let name = '', nameSpan: Span | null = null, filename: string | null = null
    if (cd) {
      const cdStart = partStart + cd.index + 'content-disposition:'.length
      const nm = /(?:^|;)\s*name="((?:[^"\\]|\\.)*)"/i.exec(cd[1]) ?? /(?:^|;)\s*name=([^;\s]+)/i.exec(cd[1])
      if (nm) {
        name = nm[1]
        const vs = cdStart + nm.index + nm[0].length - nm[1].length - (nm[0].endsWith('"') ? 1 : 0)
        nameSpan = [vs, vs + nm[1].length]
      }
      const fm = /(?:^|;)\s*filename="((?:[^"\\]|\\.)*)"/i.exec(cd[1])
      if (fm) filename = fm[1]
    }
    const content = raw.slice(contentStart, contentEnd)
    const isFile = filename !== null
    const binary = /[\x00-\x08\x0e-\x1a\x1c-\x1f�]/.test(content.slice(0, 4096))
    const prm: Param = {
      id: `m:${n}`, kind: 'multipart', group: 'multipart', name, value: content, rawName: name, rawValue: content,
      span: [ds, next], nameSpan, valueSpan: [contentStart, contentEnd], hasEq: true, decoded: false,
      renamable: nameSpan !== null, removable: true, editable: !binary,
    }
    if (isFile) prm.file = { filename: filename!, contentType: ctm ? ctm[1].trim() : '', size: utf8Length(content) }
    p.bodyParams.push(prm)
    children.push({
      label: name || `(part ${n + 1})`, kind: 'part', span: [ds, next],
      value: isFile ? `file “${filename}”${ctm ? ', ' + ctm[1].trim() : ''}, ${utf8Length(content)} bytes` : content.length > 200 ? content.slice(0, 200) + '…' : content,
      children: headText.split(/\r?\n/).filter(Boolean).map((l, k) => ({ label: l.split(':')[0], value: l.slice(l.indexOf(':') + 1).trim(), kind: 'attr' as const, span: [partStart, hb] as Span, count: k })),
    })
  }
  if (!closed && !bi.error) bi.error = `The closing boundary “${delim}--” is missing.`
  bi.tree = { label: '(multipart)', kind: 'array', span: [base, raw.length], children, count: children.length }
}

function partHeadEnd(raw: string, from: number, limit: number): number {
  // The blank line that ends a part's headers; from may itself be the blank line.
  if (raw.startsWith('\r\n', from) || raw[from] === '\n') return from
  let i = raw.indexOf('\n', from)
  while (i >= 0 && i < limit) {
    if (raw.startsWith('\r\n', i + 1)) return i + 1
    if (raw[i + 1] === '\n') return i + 1
    i = raw.indexOf('\n', i + 1)
  }
  return -1
}

// ---- JSON ----

export interface JNode {
  type: 'object' | 'array' | 'string' | 'number' | 'boolean' | 'null'
  span: Span
  members?: { key: string; keySpan: Span; value: JNode; span: Span }[]
  items?: JNode[]
}

export function parseJSONBody(raw: string, from: number, to: number): { node: JNode | null; error: string } {
  let i = from
  let nodes = 0
  const fail = (msg: string): never => { throw new Error(`${msg} at offset ${i - from}`) }
  const ws = () => { while (i < to && ' \t\r\n'.includes(raw[i])) i++ }
  const str = (): Span => {
    const s = i
    i++
    while (i < to && raw[i] !== '"') {
      if (raw[i] === '\\') i++
      else if (raw[i] === '\n') fail('Line break inside a string')
      i++
    }
    if (i >= to) fail('Unterminated string')
    i++
    return [s, i]
  }
  const value = (depth: number): JNode => {
    if (depth > 256) fail('Nesting too deep')
    if (++nodes > 200000) fail('Too many values')
    ws()
    const s = i
    const c = raw[i]
    if (c === '{') {
      i++
      const members: NonNullable<JNode['members']> = []
      ws()
      if (raw[i] === '}') { i++; return { type: 'object', span: [s, i], members } }
      for (;;) {
        ws()
        if (raw[i] !== '"') fail('Expected a quoted key')
        const ks = str()
        ws()
        if (raw[i] !== ':') fail('Expected “:”')
        i++
        const v = value(depth + 1)
        members.push({ key: jsonUnescape(raw.slice(ks[0], ks[1])), keySpan: ks, value: v, span: [ks[0], v.span[1]] })
        ws()
        if (raw[i] === ',') { i++; continue }
        if (raw[i] === '}') { i++; break }
        fail('Expected “,” or “}”')
      }
      return { type: 'object', span: [s, i], members }
    }
    if (c === '[') {
      i++
      const items: JNode[] = []
      ws()
      if (raw[i] === ']') { i++; return { type: 'array', span: [s, i], items } }
      for (;;) {
        items.push(value(depth + 1))
        ws()
        if (raw[i] === ',') { i++; continue }
        if (raw[i] === ']') { i++; break }
        fail('Expected “,” or “]”')
      }
      return { type: 'array', span: [s, i], items }
    }
    if (c === '"') return { type: 'string', span: str() }
    const m = /^(?:true|false|null|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?)/.exec(raw.slice(i, Math.min(to, i + 400)))
    if (!m) fail('Unexpected character')
    i += m![0].length
    const t = m![0]
    return { type: t === 'true' || t === 'false' ? 'boolean' : t === 'null' ? 'null' : 'number', span: [s, i] }
  }
  try {
    const node = value(0)
    ws()
    if (i < to) fail('Unexpected data after the JSON value')
    return { node, error: '' }
  } catch (e) {
    return { node: null, error: `Invalid JSON: ${(e as Error).message}.` }
  }
}

const identRe = /^[A-Za-z_$][\w$]*$/
const childPath = (base: string, key: string) => (identRe.test(key) ? (base ? `${base}.${key}` : key) : `${base}[${JSON.stringify(key)}]`)

function jsonParams(raw: string, root: JNode): Param[] {
  const out: Param[] = []
  const walk = (n: JNode, path: string, keySpan: Span | null, removable: boolean, span: Span) => {
    if (out.length >= MAX_PARAMS) return
    const leaf = (n.type !== 'object' || !n.members!.length) && (n.type !== 'array' || !n.items!.length)
    if (leaf) {
      const rawValue = raw.slice(n.span[0], n.span[1])
      const value = n.type === 'string' ? jsonUnescape(rawValue) : rawValue
      const rawName = keySpan ? raw.slice(keySpan[0], keySpan[1]) : path
      out.push({
        id: `j:${n.span[0]}`, kind: 'json', group: 'json', name: path || '(root)', value, rawName, rawValue,
        span, nameSpan: keySpan, valueSpan: n.span, hasEq: true, decoded: n.type === 'string' && value !== rawValue.slice(1, -1),
        renamable: keySpan !== null, removable, editable: true, jsonType: n.type,
      })
      return
    }
    if (n.type === 'object') for (const m of n.members!) walk(m.value, childPath(path, m.key), m.keySpan, true, m.span)
    else n.items!.forEach((it, k) => walk(it, `${path}[${k}]`, null, true, it.span))
  }
  walk(root, '', null, false, root.span)
  return out
}

function jsonTree(raw: string, n: JNode, label: string): StructNode {
  if (n.type === 'object') {
    return { label, kind: 'object', span: n.span, count: n.members!.length,
      children: n.members!.slice(0, 1000).map((m) => jsonTree(raw, m.value, m.key)) }
  }
  if (n.type === 'array') {
    return { label, kind: 'array', span: n.span, count: n.items!.length,
      children: n.items!.slice(0, 1000).map((it, k) => jsonTree(raw, it, `[${k}]`)) }
  }
  const lit = raw.slice(n.span[0], Math.min(n.span[1], n.span[0] + 2000))
  return { label, kind: 'value', span: n.span, value: n.type === 'string' ? jsonUnescape(raw.slice(n.span[0], n.span[1])) : lit }
}

// ---- XML ----

export interface XNode {
  name: string
  span: Span
  attrs: { name: string; value: string; valueSpan: Span }[]
  children: XNode[]
  text: { value: string; span: Span; cdata: boolean } | null // only for elements with a single text child
}

export function parseXML(raw: string, from: number, to: number): { root: XNode | null; error: string } {
  let i = from
  const stack: XNode[] = []
  let root: XNode | null = null
  let texts: { value: string; span: Span; cdata: boolean }[] = []
  let count = 0
  try {
    while (i < to) {
      const lt = raw.indexOf('<', i)
      if (lt < 0 || lt >= to) {
        if (raw.slice(i, to).trim()) throw new Error('Text after the root element')
        break
      }
      if (lt > i && raw.slice(i, lt).trim()) {
        if (!stack.length) throw new Error('Text outside the root element')
        texts.push({ value: xmlUnescape(raw.slice(i, lt)), span: [i, lt], cdata: false })
      }
      if (raw.startsWith('<!--', lt)) {
        const e = raw.indexOf('-->', lt + 4)
        if (e < 0) throw new Error('Unterminated comment')
        i = e + 3
      } else if (raw.startsWith('<![CDATA[', lt)) {
        const e = raw.indexOf(']]>', lt)
        if (e < 0) throw new Error('Unterminated CDATA section')
        texts.push({ value: raw.slice(lt + 9, e), span: [lt + 9, e], cdata: true })
        i = e + 3
      } else if (raw.startsWith('<?', lt)) {
        const e = raw.indexOf('?>', lt)
        if (e < 0) throw new Error('Unterminated processing instruction')
        i = e + 2
      } else if (raw.startsWith('<!', lt)) {
        // DOCTYPE, possibly with an internal subset.
        let j = lt + 2, depth = 0
        while (j < to && !(raw[j] === '>' && depth === 0)) {
          if (raw[j] === '[') depth++
          else if (raw[j] === ']') depth--
          j++
        }
        i = j + 1
      } else if (raw[lt + 1] === '/') {
        const e = raw.indexOf('>', lt)
        if (e < 0) throw new Error('Unterminated closing tag')
        const name = raw.slice(lt + 2, e).trim()
        const top = stack.pop()
        if (!top || top.name !== name) throw new Error(`Closing tag </${name}> does not match <${top?.name ?? '?'}>`)
        const openEnd = top.span[1]
        top.span = [top.span[0], e + 1]
        if (!top.children.length && texts.length === 1) top.text = texts[0]
        else if (!top.children.length && texts.length === 0) top.text = { value: '', span: [openEnd, lt], cdata: false }
        texts = []
        i = e + 1
        if (!stack.length) root = top
      } else {
        const m = /^<([A-Za-z_][\w:.-]*)/.exec(raw.slice(lt, lt + 200))
        if (!m) throw new Error('Invalid tag')
        if (++count > 100000) throw new Error('Too many elements')
        const el: XNode = { name: m[1], span: [lt, lt], attrs: [], children: [], text: null }
        let j = lt + m[0].length
        for (;;) {
          while (j < to && /\s/.test(raw[j])) j++
          if (raw[j] === '>' || raw.startsWith('/>', j)) break
          const am = /^([A-Za-z_][\w:.-]*)\s*=\s*(["'])/.exec(raw.slice(j, j + 300))
          if (!am) throw new Error(`Invalid attribute in <${el.name}>`)
          const q = am[2]
          const vs = j + am[0].length
          const ve = raw.indexOf(q, vs)
          if (ve < 0 || ve > to) throw new Error('Unterminated attribute value')
          el.attrs.push({ name: am[1], value: xmlUnescape(raw.slice(vs, ve)), valueSpan: [vs, ve] })
          j = ve + 1
        }
        if (j >= to) throw new Error(`Unterminated tag <${el.name}>`)
        if (stack.length) {
          stack[stack.length - 1].children.push(el)
          texts = []
        } else if (root) throw new Error('More than one root element')
        if (raw.startsWith('/>', j)) {
          el.span = [lt, j + 2]
          el.text = null
          i = j + 2
          if (!stack.length) root = el
        } else {
          el.span = [lt, j + 1]
          stack.push(el)
          i = j + 1
        }
      }
    }
    if (stack.length) throw new Error(`<${stack[stack.length - 1].name}> is not closed`)
    if (!root) throw new Error('No root element')
    return { root, error: '' }
  } catch (e) {
    return { root: null, error: `Invalid XML: ${(e as Error).message}.` }
  }
}

function xmlParams(raw: string, root: XNode): Param[] {
  const out: Param[] = []
  const walk = (n: XNode, path: string) => {
    if (out.length >= MAX_PARAMS) return
    const p = path ? `${path}/${n.name}` : n.name
    for (const a of n.attrs) {
      const rawValue = raw.slice(a.valueSpan[0], a.valueSpan[1])
      out.push({
        id: `x:${a.valueSpan[0]}`, kind: 'xml', group: 'xml', name: `${p}/@${a.name}`, value: a.value, rawName: a.name,
        rawValue, span: a.valueSpan, nameSpan: null, valueSpan: a.valueSpan, hasEq: true,
        renamable: false, removable: false, editable: true, xmlAttr: true, decoded: a.value !== rawValue,
      })
    }
    if (n.text && !n.children.length) {
      out.push({
        id: `x:${n.text.span[0]}:t`, kind: 'xml', group: 'xml', name: p, value: n.text.value, rawName: n.name,
        rawValue: raw.slice(n.text.span[0], n.text.span[1]),
        span: n.span, nameSpan: null, valueSpan: n.text.span, hasEq: true, decoded: !n.text.cdata && n.text.value !== raw.slice(n.text.span[0], n.text.span[1]),
        renamable: false, removable: false, editable: n.text.span[1] >= n.text.span[0] && n.text.span[0] > n.span[0],
      })
    }
    for (const c of n.children) walk(c, p)
  }
  walk(root, '')
  return out
}

function xmlTree(n: XNode): StructNode {
  const children: StructNode[] = [
    ...n.attrs.map((a) => ({ label: '@' + a.name, value: a.value, kind: 'attr' as const, span: a.valueSpan })),
    ...n.children.slice(0, 1000).map(xmlTree),
  ]
  if (n.text && !n.children.length && n.text.value) children.push({ label: '#text', value: n.text.value, kind: 'text', span: n.text.span })
  return { label: n.name, kind: 'element', span: n.span, children, count: n.children.length }
}

// ---- items for selection sync ----

export interface Located { id: string; span: Span }

/** Every inspectable item with its span, for matching editor selections. */
export function locatable(p: ParsedMessage): Located[] {
  const out: Located[] = []
  if (p.method) out.push({ id: 'attr:method', span: p.method.span })
  if (p.target) out.push({ id: 'attr:target', span: p.target.span })
  if (p.proto) out.push({ id: 'attr:proto', span: p.proto.span })
  if (p.status) out.push({ id: 'attr:status', span: p.status.span })
  if (p.reason) out.push({ id: 'attr:reason', span: p.reason.span })
  for (const h of p.headers) out.push({ id: `h:${h.index}`, span: [h.line[0], h.valueSpan[1]] })
  for (const x of p.query) out.push({ id: x.id, span: x.span })
  for (const x of p.cookies) out.push({ id: x.id, span: x.span })
  for (const x of p.setCookies) out.push({ id: x.id, span: x.span })
  for (const x of p.bodyParams) out.push({ id: x.id, span: x.kind === 'json' || x.kind === 'xml' ? x.valueSpan : x.span })
  return out
}

/** Ids of the most specific items under a selection (or caret when s === e). */
export function itemsAt(items: Located[], s: number, e: number): string[] {
  let best: Located[] = []
  let bestLen = Infinity
  for (const it of items) {
    const [a, b] = it.span
    const hit = s === e ? a <= s && s <= b && b > a : a < e && s < b
    if (!hit) continue
    const len = b - a
    if (len < bestLen) { best = [it]; bestLen = len } else if (len === bestLen) best.push(it)
  }
  return best.map((x) => x.id)
}

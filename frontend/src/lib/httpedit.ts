// Structured edits of a raw HTTP message, applied as minimal splices: only
// the bytes of the edited item change, so header order, duplicates, line
// endings and everything else in the message are preserved.
//
// Every operation re-parses the current message and finds its target by id,
// so it never applies stale offsets. If the target no longer matches what the
// user started editing, an EditError explains why.
import { jsonEscape, urlEncodeKey, xmlEscape } from './codec.ts'
import { header, parseJSONBody, parseMessage, type JNode, type Param, type ParamKind, type ParsedMessage, type Span } from './httpparse.ts'

export class EditError extends Error {}

type Kind = 'request' | 'response'
type Edit = [Span, string]

/** Apply non-overlapping replacements (in any order). */
export function applyEdits(raw: string, edits: Edit[]): string {
  const sorted = edits.slice().sort((a, b) => b[0][0] - a[0][0])
  let out = raw
  for (const [[s, e], t] of sorted) out = out.slice(0, s) + t + out.slice(e)
  return out
}

export const splice = (raw: string, span: Span, text: string) => raw.slice(0, span[0]) + text + raw.slice(span[1])

/** Whether values of this parameter are encoded by default when edited. */
export function defaultEncode(kind: ParamKind, jsonType?: Param['jsonType']): boolean {
  switch (kind) {
    case 'query':
    case 'form':
    case 'xml':
      return true
    case 'json':
      return jsonType === undefined || jsonType === 'string'
    default:
      return false
  }
}

/** Label for the per-edit encoding checkbox. */
export function encodeLabel(kind: ParamKind): string | null {
  switch (kind) {
    case 'query':
    case 'form':
    case 'cookie':
      return 'URL-encode'
    case 'json':
      return 'JSON string'
    case 'xml':
      return 'XML-escape'
    default:
      return null
  }
}

/** The text written into the message for a value. */
export function encodeValue(kind: ParamKind, value: string, encode: boolean, xmlAttr = false): string {
  if (!encode) {
    if (kind === 'json') {
      try {
        JSON.parse(value)
      } catch {
        throw new EditError('Not a valid JSON value. Tick “JSON string” to send it as a string.')
      }
    }
    return value
  }
  switch (kind) {
    case 'query':
    case 'cookie':
      return urlEncodeKey(value, '%20')
    case 'form':
      return urlEncodeKey(value, '+')
    case 'json':
      return '"' + jsonEscape(value) + '"'
    case 'xml':
      return xmlEscape(value, xmlAttr)
    default:
      return value
  }
}

function encodeName(kind: ParamKind, name: string, encode: boolean): string {
  switch (kind) {
    case 'json':
      return '"' + jsonEscape(name) + '"'
    case 'multipart':
      // As browsers do (HTML form submission): escape quote and line breaks.
      return name.replace(/"/g, '%22').replace(/\r/g, '%0D').replace(/\n/g, '%0A')
    case 'query':
    case 'cookie':
      return encode ? urlEncodeKey(name, '%20') : name
    case 'form':
      return encode ? urlEncodeKey(name, '+') : name
    default:
      return name
  }
}

function allParams(p: ParsedMessage): Param[] {
  return [...p.query, ...p.cookies, ...p.bodyParams]
}

function findParam(p: ParsedMessage, id: string, expect?: { rawName: string; rawValue: string }): Param {
  const x = allParams(p).find((q) => q.id === id)
  if (!x || (expect && (x.rawName !== expect.rawName || x.rawValue !== expect.rawValue))) {
    throw new EditError('The message changed since this item was opened. Select it again.')
  }
  return x
}

/** Keep Content-Length correct after a body edit, if it was correct before. */
function fixLength(before: ParsedMessage, raw: string, kind: Kind): string {
  const was = before.bodyInfo.declaredLength
  if (was === null || was !== before.bodyInfo.size) return raw
  const after = parseMessage(raw, kind)
  const h = header(after, 'content-length')
  if (!h || after.bodyInfo.size === was) return raw
  return splice(raw, h.valueSpan, String(after.bodyInfo.size))
}

const isBodyKind = (k: ParamKind) => k === 'form' || k === 'multipart' || k === 'json' || k === 'xml'

export interface ParamEdit {
  name: string
  value: string
  encode: boolean
}

/** Change a parameter's name and/or value. Unchanged parts are not rewritten. */
export function setParam(raw: string, kind: Kind, id: string, edit: ParamEdit, expect?: { rawName: string; rawValue: string }): string {
  const p = parseMessage(raw, kind)
  const x = findParam(p, id, expect)
  if (!x.editable) throw new EditError('This value cannot be edited here; use the Raw editor.')
  const edits: Edit[] = []
  // A value the user did not change is never re-encoded.
  let newValue = edit.encode && edit.value === x.value ? x.rawValue : encodeValue(x.kind, edit.value, edit.encode, x.xmlAttr)
  // Text boxes only produce LF; keep CRLF where the value already used it.
  if (newValue !== x.rawValue && x.rawValue.includes('\r\n')) newValue = newValue.replace(/\r?\n/g, '\r\n')
  if (newValue !== x.rawValue) {
    if ((x.kind === 'query' || x.kind === 'form' || x.kind === 'cookie') && !x.hasEq) {
      if (newValue !== '') edits.push([x.valueSpan, '=' + newValue])
    } else edits.push([x.valueSpan, newValue])
  }
  if (x.renamable && x.nameSpan && edit.name !== x.name) {
    if (!edit.name && x.kind !== 'query' && x.kind !== 'form') throw new EditError('The name cannot be empty.')
    const n = encodeName(x.kind, edit.name, edit.encode)
    if (n !== x.rawName) edits.push([x.nameSpan, n])
  }
  if (!edits.length) return raw
  const out = applyEdits(raw, edits)
  return isBodyKind(x.kind) ? fixLength(p, out, kind) : out
}

/** Remove a parameter together with one adjacent separator. */
export function removeParam(raw: string, kind: Kind, id: string): string {
  const p = parseMessage(raw, kind)
  const x = findParam(p, id)
  if (!x.removable) throw new EditError('This item cannot be removed here; use the Raw editor.')
  let out: string
  if (x.kind === 'json') out = removeJSON(raw, p, x)
  else if (x.kind === 'multipart') out = splice(raw, x.span, '')
  else {
    const group = allParams(p).filter((q) => q.group === x.group).sort((a, b) => a.span[0] - b.span[0])
    const i = group.indexOf(x)
    if (group.length === 1) {
      if (x.kind === 'query' && p.querySpan) out = splice(raw, [p.querySpan[0] - 1, p.querySpan[1]], '')
      else if (x.kind === 'cookie') {
        const h = p.headers[parseInt(x.group.split(':')[1], 10)]
        out = splice(raw, h.line, '')
      } else out = splice(raw, x.span, '')
    } else if (i < group.length - 1) out = splice(raw, [x.span[0], group[i + 1].span[0]], '')
    else out = splice(raw, [group[i - 1].span[1], x.span[1]], '')
  }
  return isBodyKind(x.kind) ? fixLength(p, out, kind) : out
}

function removeJSON(raw: string, p: ParsedMessage, x: Param): string {
  const { node } = parseJSONBody(raw, p.bodyStart, raw.length)
  if (!node) throw new EditError('The JSON body no longer parses.')
  // Find the container holding the value that starts at x.valueSpan[0].
  const target = x.valueSpan[0]
  let found: { spans: Span[]; index: number } | null = null
  const walk = (n: JNode) => {
    if (found) return
    if (n.type === 'object') {
      n.members!.forEach((m, k) => { if (m.value.span[0] === target && !found) found = { spans: n.members!.map((q) => q.span), index: k } })
      n.members!.forEach((m) => walk(m.value))
    } else if (n.type === 'array') {
      n.items!.forEach((it, k) => { if (it.span[0] === target && !found) found = { spans: n.items!.map((q) => q.span), index: k } })
      n.items!.forEach(walk)
    }
  }
  walk(node)
  if (!found) throw new EditError('That JSON value could not be found.')
  const { spans, index } = found as { spans: Span[]; index: number }
  if (spans.length === 1) return splice(raw, spans[0], '')
  if (index < spans.length - 1) return splice(raw, [spans[index][0], spans[index + 1][0]], '')
  return splice(raw, [spans[index - 1][1], spans[index][1]], '')
}

/** Add a query, body or cookie parameter. */
export function addParam(raw: string, kind: Kind, where: 'query' | 'body' | 'cookie', edit: ParamEdit): string {
  const p = parseMessage(raw, kind)
  if (where === 'query') {
    if (!p.target || !p.pathSpan) throw new EditError('The request line has no target to add a parameter to.')
    if (!edit.name) throw new EditError('Enter a name.')
    const pair = encodeName('query', edit.name, edit.encode) + '=' + encodeValue('query', edit.value, edit.encode)
    if (p.querySpan) {
      const [qs, qe] = p.querySpan
      return splice(raw, [qe, qe], qe > qs && raw[qe - 1] !== '&' ? '&' + pair : pair)
    }
    return splice(raw, [p.pathSpan[1], p.pathSpan[1]], '?' + pair)
  }
  if (where === 'cookie') {
    if (!edit.name) throw new EditError('Enter a name.')
    const pair = encodeName('cookie', edit.name, edit.encode) + '=' + encodeValue('cookie', edit.value, edit.encode)
    const hs = p.headers.filter((h) => !h.malformed && h.name.toLowerCase() === 'cookie')
    if (hs.length) {
      const h = hs[hs.length - 1]
      const v = h.value.trimEnd()
      const sep = !v ? '' : v.endsWith(';') ? ' ' : '; '
      return splice(raw, [h.valueSpan[1], h.valueSpan[1]], sep + pair)
    }
    return addHeader(raw, kind, 'Cookie', pair)
  }
  // Body: in the body's own format.
  const fmt = p.bodyInfo.format
  if (!edit.name && fmt !== 'none' && fmt !== 'form') throw new EditError('Enter a name.')
  let out: string
  if (fmt === 'none' && !p.body.length) {
    const pair = encodeName('form', edit.name, edit.encode) + '=' + encodeValue('form', edit.value, edit.encode)
    out = raw
    if (!p.blank) out += (out.endsWith('\n') ? '' : p.eol) + p.eol
    out += pair
    if (!header(p, 'content-type')) out = addHeader(out, kind, 'Content-Type', 'application/x-www-form-urlencoded')
    const cl = header(parseMessage(out, kind), 'content-length')
    if (cl && cl.value.trim() === '0') out = splice(out, cl.valueSpan, String(pair.length))
    return out
  } else if (fmt === 'form') {
    const pair = encodeName('form', edit.name, edit.encode) + '=' + encodeValue('form', edit.value, edit.encode)
    let e = raw.length
    while (e > p.bodyStart && (raw[e - 1] === '\n' || raw[e - 1] === '\r')) e--
    out = splice(raw, [e, e], e > p.bodyStart && raw[e - 1] !== '&' ? '&' + pair : pair)
  } else if (fmt === 'json') {
    out = addJSON(raw, p, edit)
  } else if (fmt === 'multipart') {
    out = addPart(raw, p, edit)
  } else {
    throw new EditError(`Adding parameters is not supported for ${fmt === 'xml' ? 'XML' : fmt} bodies; use the Raw editor.`)
  }
  return fixLength(p, out, kind)
}

function addJSON(raw: string, p: ParsedMessage, edit: ParamEdit): string {
  const { node } = parseJSONBody(raw, p.bodyStart, raw.length)
  if (!node || node.type !== 'object') throw new EditError('New members can only be added when the JSON body is an object.')
  const value = encodeValue('json', edit.value, edit.encode)
  const key = encodeName('json', edit.name, true)
  const ms = node.members!
  if (!ms.length) return splice(raw, [node.span[0] + 1, node.span[0] + 1], `${key}:${value}`)
  // Copy the existing separators so formatted bodies stay formatted.
  const first = ms[0]
  const colon = raw.slice(first.keySpan[1], first.value.span[0])
  const comma = ms.length > 1 ? raw.slice(ms[0].span[1], ms[1].span[0]) : colon.length > 1 ? ', ' : ','
  const last = ms[ms.length - 1]
  return splice(raw, [last.span[1], last.span[1]], `${comma}${key}${colon}${value}`)
}

function addPart(raw: string, p: ParsedMessage, edit: ParamEdit): string {
  const delim = '--' + p.bodyInfo.boundary
  const close = raw.lastIndexOf(delim + '--')
  if (!p.bodyInfo.boundary || close < p.bodyStart) throw new EditError('The multipart body has no closing boundary to add a part before.')
  const eol = p.bodyEol
  const value = eol === '\r\n' ? edit.value.replace(/\r?\n/g, '\r\n') : edit.value
  const part = `${delim}${eol}Content-Disposition: form-data; name="${encodeName('multipart', edit.name, true)}"${eol}${eol}${value}${eol}`
  return splice(raw, [close, close], part)
}

const TOKEN = /^[A-Za-z0-9!#$%&'*+.^_`|~-]+$/

function checkHeader(name: string, value: string) {
  // A leading colon is allowed for HTTP/2 pseudo-headers (":authority").
  if (!TOKEN.test(name.startsWith(':') ? name.slice(1) : name)) throw new EditError('Header names cannot contain spaces, colons or other separators.')
  if (/[\r\n]/.test(value)) throw new EditError('Header values cannot contain line breaks; use the Raw editor to insert them.')
}

export function setHeader(raw: string, kind: Kind, index: number, name: string, value: string, expect?: { name: string; value: string }): string {
  const p = parseMessage(raw, kind)
  const h = p.headers[index]
  if (!h || (expect && (h.name !== expect.name || h.value !== expect.value))) {
    throw new EditError('The headers changed since this one was opened. Select it again.')
  }
  checkHeader(name, value)
  if (h.malformed) {
    const end = h.line[1] - (raw.slice(h.line[0], h.line[1]).endsWith('\r\n') ? 2 : raw[h.line[1] - 1] === '\n' ? 1 : 0)
    return splice(raw, [h.line[0], end], `${name}: ${value}`)
  }
  const edits: Edit[] = []
  if (value !== h.value) edits.push([h.valueSpan, value])
  if (name !== h.name) edits.push([h.nameSpan, name])
  return edits.length ? applyEdits(raw, edits) : raw
}

export function removeHeader(raw: string, kind: Kind, index: number): string {
  const h = parseMessage(raw, kind).headers[index]
  if (!h) throw new EditError('That header no longer exists.')
  return splice(raw, h.line, '')
}

export function addHeader(raw: string, kind: Kind, name: string, value: string): string {
  checkHeader(name, value)
  const p = parseMessage(raw, kind)
  const line = `${name}: ${value}`
  if (p.blank) return splice(raw, [p.headEnd, p.headEnd], line + p.eol)
  return raw + (raw.endsWith('\n') || !raw.length ? '' : p.eol) + line + p.eol
}

export type Attr = 'method' | 'target' | 'proto' | 'status' | 'reason' | 'host'

export function setAttr(raw: string, kind: Kind, attr: Attr, value: string): string {
  const p = parseMessage(raw, kind)
  if (/[\r\n]/.test(value)) throw new EditError('Line breaks are not allowed here.')
  if (attr === 'host') {
    // HTTP/2 names the target in :authority; edit that rather than adding a Host header.
    const h = header(p, 'host') ?? header(p, ':authority')
    return h ? setHeader(raw, kind, h.index, h.name, value) : addHeader(raw, kind, 'Host', value)
  }
  if (attr !== 'reason' && /\s/.test(value)) throw new EditError('Spaces are not allowed here.')
  if (!value && attr !== 'reason') throw new EditError('This cannot be empty.')
  const cur = p[attr]
  if (cur) return value === cur.text ? raw : splice(raw, cur.span, value)
  if (attr === 'reason' && p.status) return value ? splice(raw, [p.status.span[1], p.status.span[1]], ' ' + value) : raw
  if (attr === 'proto' && p.kind === 'request' && p.target) return splice(raw, [p.target.span[1], p.target.span[1]], ' ' + value)
  throw new EditError('The start line is too malformed to edit here; use the Raw editor.')
}

/** Apply a text transform to raw[s, e). */
export function transformSpan(raw: string, s: number, e: number, fn: (t: string) => string | null): { raw: string; span: Span } {
  const t = fn(raw.slice(s, e))
  if (t === null) throw new EditError('The selection cannot be decoded that way.')
  return { raw: splice(raw, [s, e], t), span: [s, s + t.length] }
}

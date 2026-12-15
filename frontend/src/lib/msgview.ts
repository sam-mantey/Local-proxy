// Display views of an HTTP message and the mapping back to its true text.
//
// The message (`raw`) is the source of truth and keeps its exact bytes,
// including CRLF line endings. A <textarea> cannot show CR characters and
// returns LF-only text, and the Pretty view also re-indents JSON bodies, so
// what the user sees and edits (`View.text`) differs from `raw`. Every view
// character records which raw characters it stands for; an edit to the view
// is turned into the smallest equivalent splice of `raw`, so nothing outside
// the edited region ever changes.

export interface View {
  text: string
  /**
   * For each view character, the raw offset it represents. Characters that
   * exist only in the view (Pretty indentation) carry the raw offset just
   * after the preceding copied character, so the array never decreases.
   * null means the view is identical to raw.
   */
  start: Int32Array | null
  /** Raw characters each view character stands for: 0 view-only, 1 copied, 2 CRLF shown as LF. */
  width: Uint8Array | null
  rawLength: number
  /** True when the body was re-indented for display. */
  reformatted: boolean
}

/** Bounds of the header section: where the blank line starts and the body starts. */
export function headBounds(raw: string): { headEnd: number; bodyStart: number; blank: boolean } {
  let i = raw.indexOf('\n')
  while (i >= 0) {
    const next = i + 1
    if (raw.startsWith('\r\n', next)) return { headEnd: next, bodyStart: next + 2, blank: true }
    if (raw[next] === '\n') return { headEnd: next, bodyStart: next + 1, blank: true }
    i = raw.indexOf('\n', next)
  }
  return { headEnd: raw.length, bodyStart: raw.length, blank: false }
}

/**
 * Accumulates a view: text in chunks (CR-free stretches are copied as one
 * slice) and the per-character maps in growable typed arrays, so building a
 * view of a multi-megabyte message stays fast.
 */
class Builder {
  parts: string[] = []
  start: Int32Array
  width: Uint8Array
  n = 0
  lastEnd = 0 // raw offset after the last copied character
  private nextCR = -1 // cached position of the next CR at or after the last copy (Infinity: none)

  constructor(capacity: number) {
    this.start = new Int32Array(Math.max(16, capacity))
    this.width = new Uint8Array(Math.max(16, capacity))
  }

  private ensure(k: number) {
    if (this.n + k <= this.start.length) return
    const cap = Math.max(this.start.length * 2, this.n + k)
    const s = new Int32Array(cap)
    s.set(this.start.subarray(0, this.n))
    const w = new Uint8Array(cap)
    w.set(this.width.subarray(0, this.n))
    this.start = s
    this.width = w
  }

  /** Copy raw[from, to) into the view, showing CR LF and lone CR as LF. */
  copy(raw: string, from: number, to: number) {
    let i = from
    while (i < to) {
      // Copies move forward through raw, so the CR search is redone only once
      // it has been passed (otherwise copying many small tokens is quadratic).
      if (this.nextCR < i) {
        const f = raw.indexOf('\r', i)
        this.nextCR = f < 0 ? Infinity : f
      }
      const cr = Math.min(this.nextCR, to)
      if (cr > i) {
        const len = cr - i
        this.parts.push(raw.slice(i, cr))
        this.ensure(len)
        const { start, width } = this
        for (let k = 0; k < len; k++) {
          start[this.n] = i + k
          width[this.n] = 1
          this.n++
        }
        i = cr
        this.lastEnd = i
      }
      if (i < to) { // a CR
        this.ensure(1)
        this.parts.push('\n')
        this.start[this.n] = i
        const pair = i + 1 < to && raw.charCodeAt(i + 1) === 10
        this.width[this.n] = pair ? 2 : 1
        this.n++
        i += pair ? 2 : 1
        this.lastEnd = i
      }
    }
  }

  /** Add characters that exist only in the view. */
  insert(s: string) {
    this.parts.push(s)
    this.ensure(s.length)
    for (let k = 0; k < s.length; k++) {
      this.start[this.n] = this.lastEnd
      this.width[this.n] = 0
      this.n++
    }
  }

  build(rawLength: number, reformatted: boolean): View {
    return { text: this.parts.join(''), start: this.start.slice(0, this.n), width: this.width.slice(0, this.n), rawLength, reformatted }
  }
}

/** The Raw view: the message exactly, with line endings shown as LF. */
export function rawView(raw: string): View {
  if (!raw.includes('\r')) return { text: raw, start: null, width: null, rawLength: raw.length, reformatted: false }
  const b = new Builder(raw.length)
  b.copy(raw, 0, raw.length)
  return b.build(raw.length, false)
}

const PRETTY_LIMIT = 2 << 20

/**
 * The Pretty view: like Raw, but a JSON body is re-indented. Only
 * whitespace between JSON tokens changes; strings, numbers and escapes are
 * shown exactly as sent. Long lines are wrapped by the editor, not here.
 */
export function prettyView(raw: string): View {
  const { bodyStart } = headBounds(raw)
  const bodyLen = raw.length - bodyStart
  if (bodyLen < 2 || bodyLen > PRETTY_LIMIT) return rawView(raw)
  const toks = jsonTokens(raw, bodyStart, raw.length)
  if (!toks) return rawView(raw)
  const b = new Builder(raw.length + (raw.length >> 1))
  b.copy(raw, 0, bodyStart)
  if (!prettyJSON(raw, toks, b)) return rawView(raw)
  b.copy(raw, toks.e[toks.n - 1], raw.length) // trailing whitespace, as sent
  const v = b.build(raw.length, true)
  const plain = rawView(raw)
  // Already formatted the same way: nothing was re-indented.
  if (v.text === plain.text) return plain
  return v
}

/** JSON tokens in parallel typed arrays (no per-token objects). */
interface Toks { n: number; k: Uint8Array; s: Int32Array; e: Int32Array }
// Token kinds: the punctuation characters' codes, plus these two.
const T_STR = 1
const T_LIT = 2
const OPEN_OBJ = 123, CLOSE_OBJ = 125, OPEN_ARR = 91, CLOSE_ARR = 93, COMMA = 44, COLON = 58

/** Tokenise raw[from, to) as JSON. Returns null if it is not a single JSON value. */
function jsonTokens(raw: string, from: number, to: number): Toks | null {
  let cap = Math.max(64, (to - from) >> 2)
  let k = new Uint8Array(cap), s = new Int32Array(cap), e = new Int32Array(cap)
  let n = 0
  const push = (kind: number, a: number, b: number) => {
    if (n === cap) {
      cap *= 2
      const k2 = new Uint8Array(cap); k2.set(k); k = k2
      const s2 = new Int32Array(cap); s2.set(s); s = s2
      const e2 = new Int32Array(cap); e2.set(e); e = e2
    }
    k[n] = kind; s[n] = a; e[n] = b; n++
  }
  const lit = /^(?:true|false|null|-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?)$/
  let i = from
  while (i < to) {
    const c = raw.charCodeAt(i)
    if (c === 32 || c === 9 || c === 10 || c === 13) { i++; continue }
    if (c === OPEN_OBJ || c === CLOSE_OBJ || c === OPEN_ARR || c === CLOSE_ARR || c === COMMA || c === COLON) { push(c, i, i + 1); i++; continue }
    if (c === 34) {
      let j = i + 1
      while (j < to) {
        const d = raw.charCodeAt(j)
        if (d === 34) break
        if (d === 92) j++
        else if (d === 10) return null
        j++
      }
      if (j >= to) return null
      push(T_STR, i, j + 1)
      i = j + 1
      continue
    }
    let j = i
    while (j < to) {
      const d = raw.charCodeAt(j)
      if (d === 32 || d === 9 || d === 10 || d === 13 || d === OPEN_OBJ || d === CLOSE_OBJ || d === OPEN_ARR || d === CLOSE_ARR || d === COMMA || d === COLON || d === 34) break
      j++
    }
    if (j === i || !lit.test(raw.slice(i, j))) return null
    push(T_LIT, i, j)
    i = j
  }
  if (!n || (k[0] !== OPEN_OBJ && k[0] !== OPEN_ARR)) return null
  // Brackets must balance and close exactly at the end.
  const stack: number[] = []
  for (let t = 0; t < n; t++) {
    const kk = k[t]
    if (kk === OPEN_OBJ || kk === OPEN_ARR) stack.push(kk)
    else if (kk === CLOSE_OBJ || kk === CLOSE_ARR) {
      if (stack.pop() !== (kk === CLOSE_OBJ ? OPEN_OBJ : OPEN_ARR)) return null
      if (stack.length === 0 && t !== n - 1) return null
    }
  }
  return stack.length === 0 ? { n, k, s, e } : null
}

const indents: string[] = []
const indent = (depth: number) => indents[depth] ?? (indents[depth] = '\n' + '  '.repeat(depth))

function prettyJSON(raw: string, t: Toks, b: Builder): boolean {
  let depth = 0
  const { k, s, e } = t
  for (let n = 0; n < t.n; n++) {
    switch (k[n]) {
      case OPEN_OBJ:
      case OPEN_ARR: {
        b.copy(raw, s[n], e[n])
        if (n + 1 < t.n && (k[n + 1] === CLOSE_OBJ || k[n + 1] === CLOSE_ARR)) {
          b.copy(raw, s[n + 1], e[n + 1])
          n++
        } else {
          depth++
          b.insert(indent(depth))
        }
        break
      }
      case CLOSE_OBJ:
      case CLOSE_ARR:
        depth--
        if (depth < 0) return false
        b.insert(indent(depth))
        b.copy(raw, s[n], e[n])
        break
      case COMMA:
        b.copy(raw, s[n], e[n])
        b.insert(indent(depth))
        break
      case COLON:
        b.copy(raw, s[n], e[n])
        b.insert(' ')
        break
      default:
        b.copy(raw, s[n], e[n])
    }
  }
  return true
}

/** Raw span [rs, re) that the view range [a, e) stands for. */
export function viewToRaw(view: View, a: number, e: number): [number, number] {
  const { start, width } = view
  if (!start || !width) return [a, e]
  const n = view.text.length
  const rs = a < n ? start[a] : view.rawLength
  if (e <= a) return [rs, rs]
  for (let j = e - 1; j >= a; j--) {
    if (width[j] > 0) return [rs, start[j] + width[j]]
  }
  return [rs, rs] // only view-only characters selected
}

/**
 * View offset of raw offset p. For the start of a span ('start') view-only
 * characters in front of p (Pretty indentation) are skipped; for the end of a
 * span ('end') the position right after the preceding character is returned.
 */
export function rawToView(view: View, p: number, bias: 'start' | 'end' = 'start'): number {
  const { start, width } = view
  if (!start || !width) return Math.min(p, view.text.length)
  let lo = 0, hi = start.length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (start[mid] < p) lo = mid + 1
    else hi = mid
  }
  if (bias === 'start') while (lo < start.length && width[lo] === 0 && start[lo] === p) lo++
  return lo
}

/**
 * Apply an edit made in the view (the textarea now holds `text`) to raw.
 * Returns the new raw message and a view that shows exactly `text`, so the
 * user's own formatting in the Pretty view is kept while they type.
 * Line breaks typed into a part of the message that uses CRLF become CRLF.
 */
export function applyViewEdit(raw: string, view: View, text: string): { raw: string; view: View } {
  const old = view.text
  if (text === old) return { raw, view }
  let a = 0
  const max = Math.min(old.length, text.length)
  while (a < max && old.charCodeAt(a) === text.charCodeAt(a)) a++
  let b = 0
  while (b < max - a && old.charCodeAt(old.length - 1 - b) === text.charCodeAt(text.length - 1 - b)) b++
  const e = old.length - b
  const ins = text.slice(a, text.length - b)
  const [rs, re] = viewToRaw(view, a, e)

  const { headEnd, bodyStart } = headBounds(raw)
  const region = rs < bodyStart ? raw.slice(0, headEnd) : raw.slice(bodyStart)
  const crlf = region.includes('\r\n')
  const insRaw = crlf ? ins.replace(/\n/g, '\r\n') : ins
  const newRaw = raw.slice(0, rs) + insRaw + raw.slice(re)

  if (!view.start || !view.width) {
    if (!crlf || !ins.includes('\n')) {
      return { raw: newRaw, view: { text, start: null, width: null, rawLength: newRaw.length, reformatted: false } }
    }
    // Identity view but the inserted text needs CRLF: switch to a mapped view.
    return { raw: newRaw, view: rawView(newRaw) }
  }

  const n = text.length
  const start = new Int32Array(n)
  const width = new Uint8Array(n)
  start.set(view.start.subarray(0, a), 0)
  width.set(view.width.subarray(0, a), 0)
  let p = rs
  for (let k = 0; k < ins.length; k++) {
    const w = crlf && ins[k] === '\n' ? 2 : 1
    start[a + k] = p
    width[a + k] = w
    p += w
  }
  const delta = insRaw.length - (re - rs)
  const tail = a + ins.length
  for (let k = 0; k < b; k++) {
    start[tail + k] = view.start[e + k] + delta
    width[tail + k] = view.width[e + k]
  }
  return { raw: newRaw, view: { text, start, width, rawLength: newRaw.length, reformatted: view.reformatted } }
}

/** Replace view range [a, e) with `s` (used for transforms of a selection). */
export function spliceView(raw: string, view: View, a: number, e: number, s: string) {
  return applyViewEdit(raw, view, view.text.slice(0, a) + s + view.text.slice(e))
}

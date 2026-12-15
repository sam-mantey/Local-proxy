// Encoders and decoders used by the Inspector and the message editors.
// Decoders are lossless where possible: input they cannot decode is left as
// it was rather than replaced, so decoding never silently destroys data.

const utf8 = new TextEncoder()
const utf8Strict = new TextDecoder('utf-8', { fatal: true })

/** Length of s in bytes when encoded as UTF-8. */
export function utf8Length(s: string): number {
  let n = 0
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i)
    if (c < 0x80) n += 1
    else if (c < 0x800) n += 2
    else if (c >= 0xd800 && c <= 0xdbff && i + 1 < s.length) {
      const d = s.charCodeAt(i + 1)
      if (d >= 0xdc00 && d <= 0xdfff) { n += 4; i++ } else n += 3
    } else n += 3
  }
  return n
}

const HEX = '0123456789ABCDEF'
const pct = (b: number) => '%' + HEX[b >> 4] + HEX[b & 15]

/** Percent-encode every character except the RFC 3986 unreserved set. */
export function urlEncodeAll(s: string): string {
  let out = ''
  for (const b of utf8.encode(s)) {
    const ch = String.fromCharCode(b)
    out += /[A-Za-z0-9\-._~]/.test(ch) ? ch : pct(b)
  }
  return out
}

/**
 * Percent-encode only what would change how a query string, form body or
 * cookie is split: % & = + # ; whitespace, control and non-ASCII characters.
 * Everything else is left readable. Space becomes '+' or '%20'.
 */
export function urlEncodeKey(s: string, space: '+' | '%20' = '%20'): string {
  let out = ''
  for (const b of utf8.encode(s)) {
    if (b === 0x20) out += space
    else if (b < 0x20 || b >= 0x7f || '%&=+#;'.includes(String.fromCharCode(b))) out += pct(b)
    else out += String.fromCharCode(b)
  }
  return out
}

/**
 * Decode %XX sequences as UTF-8. Runs that are not valid UTF-8 are kept
 * exactly as written. With plusAsSpace, '+' becomes ' ' (form encoding).
 */
export function urlDecode(s: string, plusAsSpace = false): string {
  if (!s.includes('%') && !(plusAsSpace && s.includes('+'))) return s
  let out = ''
  let i = 0
  while (i < s.length) {
    const c = s[i]
    if (c === '%' && /^[0-9A-Fa-f]{2}$/.test(s.slice(i + 1, i + 3))) {
      // Collect a run of %XX bytes and decode them together.
      const start = i
      const bytes: number[] = []
      while (s[i] === '%' && /^[0-9A-Fa-f]{2}$/.test(s.slice(i + 1, i + 3))) {
        bytes.push(parseInt(s.slice(i + 1, i + 3), 16))
        i += 3
      }
      try {
        out += utf8Strict.decode(new Uint8Array(bytes))
      } catch {
        out += s.slice(start, i)
      }
      continue
    }
    out += plusAsSpace && c === '+' ? ' ' : c
    i++
  }
  return out
}

/** Base64-encode the UTF-8 bytes of s. */
export function b64Encode(s: string): string {
  let bin = ''
  for (const b of utf8.encode(s)) bin += String.fromCharCode(b)
  return btoa(bin)
}

/**
 * Decode standard or URL-safe Base64 (whitespace and missing padding are
 * tolerated). Returns null if s is not Base64. Bytes that are not valid UTF-8
 * are returned as Latin-1 characters, one per byte.
 */
export function b64Decode(s: string): string | null {
  let t = s.replace(/\s+/g, '')
  if (!t || !/^[A-Za-z0-9+/_-]+={0,2}$/.test(t)) return null
  t = t.replace(/=+$/, '').replace(/-/g, '+').replace(/_/g, '/')
  if (t.length % 4 === 1) return null
  t += '='.repeat((4 - (t.length % 4)) % 4)
  let bin: string
  try {
    bin = atob(t)
  } catch {
    return null
  }
  const bytes = new Uint8Array(bin.length)
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i)
  try {
    return utf8Strict.decode(bytes)
  } catch {
    return bin
  }
}

/** Encode the characters that are special in HTML text and attributes. */
export function htmlEncode(s: string): string {
  return s.replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#x27;' })[c]!)
}

const NAMED: Record<string, string> = {
  amp: '&', lt: '<', gt: '>', quot: '"', apos: "'", nbsp: ' ', copy: '©', reg: '®', hellip: '…',
  ndash: '–', mdash: '—', lsquo: '‘', rsquo: '’', ldquo: '“', rdquo: '”', laquo: '«', raquo: '»',
  middot: '·', bull: '•', trade: '™', euro: '€', pound: '£', yen: '¥', cent: '¢', sect: '§', deg: '°',
  times: '×', divide: '÷', para: '¶', iexcl: '¡', iquest: '¿', shy: '­', tab: '\t', newline: '\n',
}

/** Decode named (common set) and numeric character references. Unknown ones are kept. */
export function htmlDecode(s: string): string {
  if (!s.includes('&')) return s
  return s.replace(/&(#[xX][0-9A-Fa-f]{1,6}|#[0-9]{1,7}|[A-Za-z][A-Za-z0-9]{1,31});/g, (m, ref: string) => {
    if (ref[0] === '#') {
      const n = ref[1] === 'x' || ref[1] === 'X' ? parseInt(ref.slice(2), 16) : parseInt(ref.slice(1), 10)
      if (n > 0x10ffff || (n >= 0xd800 && n <= 0xdfff)) return m
      return String.fromCodePoint(n)
    }
    return NAMED[ref] ?? NAMED[ref.toLowerCase()] ?? m
  })
}

/** Escape s for use inside a JSON string literal (without the quotes). */
export function jsonEscape(s: string): string {
  let out = ''
  for (const ch of s) {
    const c = ch.codePointAt(0)!
    if (ch === '"') out += '\\"'
    else if (ch === '\\') out += '\\\\'
    else if (ch === '\n') out += '\\n'
    else if (ch === '\r') out += '\\r'
    else if (ch === '\t') out += '\\t'
    else if (c < 0x20 || c === 0x2028 || c === 0x2029) out += '\\u' + c.toString(16).padStart(4, '0')
    else out += ch
  }
  return out
}

/** Value of a JSON string literal (including its quotes); the literal itself if it is invalid. */
export function jsonUnescape(literal: string): string {
  try {
    const v = JSON.parse(literal)
    return typeof v === 'string' ? v : literal
  } catch {
    return literal
  }
}

/** Escape s as XML character data (attr: also quotes). */
export function xmlEscape(s: string, attr = false): string {
  return s.replace(attr ? /[&<>"']/g : /[&<>]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&apos;' })[c]!)
}

/** Decode the XML predefined entities and numeric references. */
export const xmlUnescape = htmlDecode

export interface Transform {
  id: string
  label: string
  short: string
  apply: (s: string) => string | null // null: input cannot be transformed
}

/** The encode/decode operations offered for selections and values. */
export const TRANSFORMS: Transform[] = [
  { id: 'url-enc', label: 'URL-encode', short: 'URL enc', apply: (s) => urlEncodeKey(s) },
  { id: 'url-enc-all', label: 'URL-encode all characters', short: 'URL enc (all)', apply: urlEncodeAll },
  { id: 'url-dec', label: 'URL-decode', short: 'URL dec', apply: (s) => urlDecode(s, true) },
  { id: 'b64-enc', label: 'Base64-encode', short: 'B64 enc', apply: b64Encode },
  { id: 'b64-dec', label: 'Base64-decode', short: 'B64 dec', apply: b64Decode },
  { id: 'html-enc', label: 'HTML-encode', short: 'HTML enc', apply: htmlEncode },
  { id: 'html-dec', label: 'HTML-decode', short: 'HTML dec', apply: htmlDecode },
]

/** Decoded forms of s worth showing (those that change it and succeed). */
export function decodings(s: string): { label: string; text: string }[] {
  const out: { label: string; text: string }[] = []
  const add = (label: string, t: string | null) => {
    if (t !== null && t !== s && !out.some((o) => o.text === t)) out.push({ label, text: t })
  }
  add('URL-decoded', urlDecode(s, true))
  // Only offer Base64 when the result looks like text, to avoid noise on ordinary words.
  if (s.length >= 4) {
    const b = b64Decode(s)
    if (b !== null && !/[\x00-\x08\x0e-\x1f]/.test(b) && /[A-Za-z0-9+/_-]{4}/.test(s)) add('Base64-decoded', b)
  }
  add('HTML-decoded', htmlDecode(s))
  return out
}

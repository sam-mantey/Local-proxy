import { test } from 'node:test'
import assert from 'node:assert/strict'
import { applyViewEdit, prettyView, rawToView, rawView, spliceView, viewToRaw, type View } from './msgview.ts'
import { protoOfRaw, targetFromRaw } from './http.ts'

const REQ = 'POST /api HTTP/1.1\r\nHost: a\r\nContent-Type: application/json\r\n\r\n{"a":1,"b":[true,"x\\"y"],"c":{}}'

/** Simulate typing: replace view range [a, e) with s and return the result. */
function edit(raw: string, v: View, a: number, e: number, s: string) {
  return spliceView(raw, v, a, e, s)
}

test('raw view shows CRLF as LF and maps back exactly', () => {
  const v = rawView(REQ)
  assert.equal(v.text, REQ.replace(/\r\n/g, '\n'))
  // No edit: identity.
  assert.equal(applyViewEdit(REQ, v, v.text).raw, REQ)
  // Edit a header value: only those bytes change, CRLFs stay.
  const i = v.text.indexOf('Host: a') + 6
  const r = edit(REQ, v, i, i + 1, 'example.com')
  assert.equal(r.raw, REQ.replace('Host: a', 'Host: example.com'))
  // Typing a line break in a CRLF head inserts CRLF.
  const j = r.view.text.indexOf('\n') // end of request line
  const r2 = edit(r.raw, r.view, j, j, '\nX-New: 1')
  assert.ok(r2.raw.startsWith('POST /api HTTP/1.1\r\nX-New: 1\r\nHost: example.com\r\n'), JSON.stringify(r2.raw))
  // Deleting a line break removes the whole CRLF.
  const k = r2.view.text.indexOf('\nX-New')
  const r3 = edit(r2.raw, r2.view, k, k + 1, '')
  assert.ok(r3.raw.startsWith('POST /api HTTP/1.1X-New: 1\r\n'), JSON.stringify(r3.raw))
})

test('LF-only bodies keep LF, CRLF bodies get CRLF', () => {
  const m = 'POST / HTTP/1.1\r\nHost: a\r\n\r\nline1\nline2'
  const v = rawView(m)
  const at = v.text.length
  assert.equal(edit(m, v, at, at, '\nline3').raw, m + '\nline3')
  const mp = 'POST / HTTP/1.1\r\nHost: a\r\n\r\n--b\r\nx\r\n--b--\r\n'
  const vp = rawView(mp)
  const p = vp.text.indexOf('x') + 1
  assert.equal(edit(mp, vp, p, p, '\ny').raw, mp.replace('x\r\n', 'x\r\ny\r\n'))
})

test('identity view for LF-only messages', () => {
  const m = 'GET / HTTP/1.1\nHost: a\n\n'
  const v = rawView(m)
  assert.equal(v.start, null)
  const r = edit(m, v, 4, 5, '/x')
  assert.equal(r.raw, 'GET /x HTTP/1.1\nHost: a\n\n')
  assert.equal(r.view.start, null)
})

test('pretty view re-indents JSON without touching tokens', () => {
  const v = prettyView(REQ)
  assert.ok(v.reformatted)
  assert.equal(v.text.split('\n\n')[1], '{\n  "a": 1,\n  "b": [\n    true,\n    "x\\"y"\n  ],\n  "c": {}\n}')
  // No edit maps back to the exact original.
  assert.equal(applyViewEdit(REQ, v, v.text).raw, REQ)
  // Editing a value in the pretty view changes only that value in raw.
  const i = v.text.indexOf('1,')
  const r = edit(REQ, v, i, i + 1, '42')
  assert.equal(r.raw, REQ.replace('"a":1', '"a":42'))
  // Indentation the user adds in the pretty view is kept in the view…
  const j = r.view.text.indexOf('"c"')
  const r2 = edit(r.raw, r.view, j, j, '  ')
  assert.equal(r2.view.text.slice(j, j + 5), '  "c"')
  // …and lands in raw at the matching place (inside the gap before "c").
  assert.equal(r2.raw, REQ.replace('"a":1', '"a":42').replace(',"c"', ',  "c"'))
  // Deleting view-only indentation does not change raw.
  const k = r.view.text.indexOf('  "b"')
  const r3 = edit(r.raw, r.view, k, k + 2, '')
  assert.equal(r3.raw, r.raw)
  // Numbers and escapes are shown exactly, never re-serialised.
  const big = 'POST / HTTP/1.1\r\n\r\n{"n":12345678901234567890,"f":1.50,"u":"\\u003c"}'
  const pv = prettyView(big)
  assert.ok(pv.text.includes('12345678901234567890') && pv.text.includes('1.50') && pv.text.includes('"\\u003c"'))
})

test('pretty view falls back to raw for non-JSON and keeps already formatted JSON as is', () => {
  for (const m of ['GET / HTTP/1.1\r\n\r\n', 'POST / HTTP/1.1\r\n\r\n{not json', 'POST / HTTP/1.1\r\n\r\n<a>x</a>',
    'POST / HTTP/1.1\r\n\r\n{"a":1}{"b":2}', 'POST / HTTP/1.1\r\n\r\n{\n  "a": 1\n}']) {
    const v = prettyView(m)
    assert.equal(v.reformatted, false, m)
    assert.equal(v.text, m.replace(/\r\n/g, '\n'))
  }
})

test('raw/view position mapping', () => {
  const v = prettyView(REQ)
  const raw1 = REQ.indexOf('"b"')
  const vi = rawToView(v, raw1)
  assert.equal(v.text.slice(vi, vi + 3), '"b"')
  assert.deepEqual(viewToRaw(v, vi, vi + 3), [raw1, raw1 + 3])
  // A span ending at a CRLF maps to after the CRLF.
  const rv = rawView(REQ)
  const hostLine = REQ.indexOf('Host')
  const lf = rv.text.indexOf('\n', rawToView(rv, hostLine))
  // The end of a token maps to just after it, not past the following indentation.
  const endB = rawToView(v, raw1 + 3, 'end')
  assert.equal(v.text.slice(vi, endB), '"b"')
  assert.deepEqual(viewToRaw(rv, lf, lf + 1), [REQ.indexOf('\r\n', hostLine), REQ.indexOf('\r\n', hostLine) + 2])
})

test('random edits through the view always equal the same edits on LF text', () => {
  // Property check: for a CRLF message, an edit through the raw view must give
  // the LF-normalised result of the same edit, with CRLF kept around it.
  let seed = 7
  const rnd = (n: number) => { seed = (seed * 1103515245 + 12345) & 0x7fffffff; return seed % n }
  let raw = REQ
  let v = rawView(raw)
  for (let n = 0; n < 500; n++) {
    const a = rnd(v.text.length + 1)
    const e = Math.min(v.text.length, a + rnd(4))
    const s = ['', 'x', '\n', 'ab', '\r'][rnd(5)].replace('\r', 'é')
    const expected = v.text.slice(0, a) + s + v.text.slice(e)
    const r = edit(raw, v, a, e, s)
    raw = r.raw
    v = r.view
    assert.equal(v.text, expected)
    assert.equal(raw.replace(/\r\n/g, '\n').replace(/\r/g, '\n'), expected, `step ${n}`)
    assert.equal(rawView(raw).text, expected)
  }
})

test('protocol helpers read the start line, never guess', () => {
  assert.equal(protoOfRaw('GET / HTTP/2\r\n:scheme: https\r\n\r\n'), 'HTTP/2')
  assert.equal(protoOfRaw('GET / HTTP/1.0\n\n'), 'HTTP/1.0')
  assert.equal(protoOfRaw('HTTP/1.1 200 OK\r\n\r\n'), 'HTTP/1.1')
  assert.equal(protoOfRaw('HTTP/2.0 204\r\n\r\n'), 'HTTP/2')
  assert.equal(protoOfRaw('GET /'), '')
  assert.deepEqual(targetFromRaw('GET / HTTP/2\n:authority: ex.test:8443\n\n', true), { host: 'ex.test', port: 8443 })
})

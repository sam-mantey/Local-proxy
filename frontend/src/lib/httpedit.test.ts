import { test } from 'node:test'
import assert from 'node:assert/strict'
import { EditError, addHeader, addParam, removeHeader, removeParam, setAttr, setHeader, setParam, transformSpan } from './httpedit.ts'
import { parseMessage } from './httpparse.ts'
import { b64Encode } from './codec.ts'

const REQ = 'GET /s?a=1&b=2&b=3 HTTP/1.1\r\nHost: x\r\nCookie: k=v; t=1\r\nX-Dup: 1\r\nX-Dup: 2\r\n\r\n'
const id = (raw: string, name: string) => {
  const p = parseMessage(raw)
  return [...p.query, ...p.cookies, ...p.bodyParams].find((x) => x.name === name)!.id
}

test('query params: edit with encoding, duplicates kept apart, add and remove', () => {
  const second = parseMessage(REQ).query[2].id // the second "b"
  let r = setParam(REQ, 'request', second, { name: 'b', value: 'x y&z', encode: true })
  assert.equal(r, REQ.replace('b=3', 'b=x%20y%26z'))
  r = setParam(r, 'request', second, { name: 'b', value: '<raw>', encode: false })
  assert.ok(r.startsWith('GET /s?a=1&b=2&b=<raw> HTTP/1.1\r\n'))
  // Unchanged value: nothing is rewritten even though encoding would differ.
  const enc = 'GET /?q=a+b HTTP/1.1\r\n\r\n'
  assert.equal(setParam(enc, 'request', 'q:0', { name: 'q', value: 'a b', encode: true }), enc)
  // Remove middle, last and only params.
  assert.equal(removeParam(REQ, 'request', 'q:1'), REQ.replace('b=2&', ''))
  assert.equal(removeParam(REQ, 'request', 'q:2'), REQ.replace('&b=3', ''))
  assert.equal(removeParam('GET /p?only=1 HTTP/1.1\r\n\r\n', 'request', 'q:0'), 'GET /p HTTP/1.1\r\n\r\n')
  // Add.
  assert.equal(addParam('GET /p HTTP/1.1\r\n\r\n', 'request', 'query', { name: 'n', value: 'a b', encode: true }), 'GET /p?n=a%20b HTTP/1.1\r\n\r\n')
  assert.equal(addParam(REQ, 'request', 'query', { name: 'c', value: '4', encode: true }), REQ.replace('b=3 ', 'b=3&c=4 '))
  // A flag without "=" gains one when given a value.
  assert.equal(setParam('GET /?f HTTP/1.1\r\n\r\n', 'request', 'q:0', { name: 'f', value: '1', encode: true }), 'GET /?f=1 HTTP/1.1\r\n\r\n')
})

test('headers: duplicates, add, remove, rename, validation', () => {
  let r = setHeader(REQ, 'request', 3, 'X-Dup', 'two')
  assert.equal(r, REQ.replace('X-Dup: 2', 'X-Dup: two'))
  assert.equal(removeHeader(REQ, 'request', 2), REQ.replace('X-Dup: 1\r\n', ''))
  r = addHeader(REQ, 'request', 'Authorization', 'Bearer t')
  assert.ok(r.endsWith('X-Dup: 2\r\nAuthorization: Bearer t\r\n\r\n'))
  assert.equal(setHeader(REQ, 'request', 0, 'host', 'x'), REQ.replace('Host:', 'host:'))
  assert.throws(() => addHeader(REQ, 'request', 'Bad Name', 'v'), EditError)
  assert.throws(() => setHeader(REQ, 'request', 0, 'Host', 'a\r\nInjected: 1'), EditError)
  // Stale edit is refused.
  assert.throws(() => setHeader(REQ, 'request', 0, 'Host', 'y', { name: 'Host', value: 'changed' }), EditError)
  // Messages without a blank line still get a well-formed header.
  assert.equal(addHeader('GET / HTTP/1.1\nHost: a', 'request', 'X', '1'), 'GET / HTTP/1.1\nHost: a\nX: 1\n')
})

test('cookies', () => {
  assert.equal(setParam(REQ, 'request', id(REQ, 't'), { name: 't', value: '2', encode: false }), REQ.replace('t=1', 't=2'))
  assert.equal(removeParam(REQ, 'request', id(REQ, 'k')), REQ.replace('k=v; ', ''))
  assert.equal(removeParam(REQ, 'request', id(REQ, 't')), REQ.replace('; t=1', ''))
  const one = 'GET / HTTP/1.1\r\nCookie: only=1\r\nA: b\r\n\r\n'
  assert.equal(removeParam(one, 'request', id(one, 'only')), 'GET / HTTP/1.1\r\nA: b\r\n\r\n')
  assert.equal(addParam(REQ, 'request', 'cookie', { name: 'n', value: 'v', encode: false }), REQ.replace('t=1', 't=1; n=v'))
  assert.equal(addParam('GET / HTTP/1.1\r\n\r\n', 'request', 'cookie', { name: 'n', value: 'v', encode: false }), 'GET / HTTP/1.1\r\nCookie: n=v\r\n\r\n')
})

test('form bodies keep Content-Length correct only when it was correct', () => {
  const form = 'POST / HTTP/1.1\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 11\r\n\r\nuser=al+ice'
  const r = setParam(form, 'request', id(form, 'user'), { name: 'user', value: 'bob smith', encode: true })
  assert.equal(r, form.replace('al+ice', 'bob+smith').replace('Content-Length: 11', 'Content-Length: 14'))
  const wrong = form.replace('Content-Length: 11', 'Content-Length: 999')
  assert.equal(setParam(wrong, 'request', id(wrong, 'user'), { name: 'user', value: 'x', encode: true }), wrong.replace('al+ice', 'x'))
  const added = addParam(form, 'request', 'body', { name: 'p', value: '1&2', encode: true })
  assert.ok(added.endsWith('Content-Length: 19\r\n\r\nuser=al+ice&p=1%262'), added)
  // Adding to an empty body creates a form body and Content-Type.
  const empty = addParam('POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 0\r\n\r\n', 'request', 'body', { name: 'a', value: '1', encode: true })
  assert.equal(empty, 'POST / HTTP/1.1\r\nHost: a\r\nContent-Length: 3\r\nContent-Type: application/x-www-form-urlencoded\r\n\r\na=1')
})

test('JSON bodies: typed edits, rename, add and remove keep formatting', () => {
  const j = 'POST / HTTP/1.1\r\nContent-Type: application/json\r\n\r\n{"user": "al", "id": 7, "tags": ["a", "b"]}'
  let r = setParam(j, 'request', id(j, 'user'), { name: 'user', value: 'say "hi"\n', encode: true })
  assert.ok(r.endsWith('{"user": "say \\"hi\\"\\n", "id": 7, "tags": ["a", "b"]}'), r)
  r = setParam(j, 'request', id(j, 'id'), { name: 'id', value: '8', encode: false })
  assert.ok(r.endsWith('"id": 8, "tags"'.length ? '{"user": "al", "id": 8, "tags": ["a", "b"]}' : ''))
  assert.throws(() => setParam(j, 'request', id(j, 'id'), { name: 'id', value: 'eight', encode: false }), EditError)
  r = setParam(j, 'request', id(j, 'user'), { name: 'login', value: 'al', encode: true })
  assert.ok(r.endsWith('{"login": "al", "id": 7, "tags": ["a", "b"]}'))
  r = addParam(j, 'request', 'body', { name: 'admin', value: 'true', encode: false })
  assert.ok(r.endsWith('"tags": ["a", "b"], "admin": true}'), r)
  r = removeParam(j, 'request', id(j, 'id'))
  assert.ok(r.endsWith('{"user": "al", "tags": ["a", "b"]}'), r)
  r = removeParam(j, 'request', id(j, 'tags[1]'))
  assert.ok(r.endsWith('"tags": ["a"]}'), r)
  r = removeParam(j, 'request', id(j, 'tags[0]'))
  assert.ok(r.endsWith('"tags": ["b"]}'), r)
  const pretty = 'POST / HTTP/1.1\r\n\r\n{\n  "a": 1\n}'
  r = addParam(pretty, 'request', 'body', { name: 'b', value: 'x', encode: true })
  assert.ok(r.endsWith('{\n  "a": 1, "b": "x"\n}'), JSON.stringify(r))
})

test('multipart: edit text part, add and remove parts with CRLF', () => {
  const mp = 'POST /up HTTP/1.1\r\nContent-Type: multipart/form-data; boundary=B\r\nContent-Length: 77\r\n\r\n' +
    '--B\r\nContent-Disposition: form-data; name="title"\r\n\r\nHello\r\n--B--\r\n'
  const fixed = mp.replace('Content-Length: 77', `Content-Length: ${parseMessage(mp).bodyInfo.size}`)
  let r = setParam(fixed, 'request', 'm:0', { name: 'title', value: 'Hi', encode: false })
  assert.ok(r.includes('\r\n\r\nHi\r\n--B--'))
  assert.equal(parseMessage(r).bodyInfo.declaredLength, parseMessage(r).bodyInfo.size)
  r = addParam(fixed, 'request', 'body', { name: 'extra', value: 'v', encode: false })
  assert.ok(r.includes('Hello\r\n--B\r\nContent-Disposition: form-data; name="extra"\r\n\r\nv\r\n--B--\r\n'), r)
  assert.equal(parseMessage(r).bodyParams.length, 2)
  r = removeParam(r, 'request', 'm:0')
  assert.deepEqual(parseMessage(r).bodyParams.map((x) => x.name), ['extra'])
  r = setParam(fixed, 'request', 'm:0', { name: 'new"name', value: 'Hello', encode: false })
  assert.ok(r.includes('name="new%22name"'))
  // Line breaks typed into a text box follow the value's own convention.
  const crlfValue = fixed.replace('\r\n\r\nHello\r\n', '\r\n\r\nHello\r\nthere\r\n')
  r = setParam(crlfValue, 'request', 'm:0', { name: 'title', value: 'a\nb', encode: false })
  assert.ok(r.includes('\r\n\r\na\r\nb\r\n--B--'), JSON.stringify(r))
  r = setParam(fixed, 'request', 'm:0', { name: 'title', value: 'a\nb', encode: false }) // "Hello" had no line break
  assert.ok(r.includes('\r\n\r\na\nb\r\n--B--'), JSON.stringify(r))
  r = addParam(fixed, 'request', 'body', { name: 'multi', value: 'x\ny', encode: false })
  assert.ok(r.includes('name="multi"\r\n\r\nx\r\ny\r\n--B--'), JSON.stringify(r))
})

test('XML values are escaped', () => {
  const x = 'POST / HTTP/1.1\r\nContent-Type: text/xml\r\n\r\n<a id="1"><b>old</b></a>'
  let r = setParam(x, 'request', parseMessage(x).bodyParams[1].id, { name: '', value: '<new & improved>', encode: true })
  assert.ok(r.endsWith('<b>&lt;new &amp; improved&gt;</b></a>'))
  r = setParam(x, 'request', parseMessage(x).bodyParams[0].id, { name: '', value: 'a"b', encode: true })
  assert.ok(r.includes('id="a&quot;b"'))
  assert.throws(() => removeParam(x, 'request', parseMessage(x).bodyParams[0].id), EditError)
})

test('start line attributes and selection transforms', () => {
  assert.equal(setAttr(REQ, 'request', 'method', 'POST'), REQ.replace('GET', 'POST'))
  assert.equal(setAttr(REQ, 'request', 'host', 'y.test'), REQ.replace('Host: x', 'Host: y.test'))
  assert.throws(() => setAttr(REQ, 'request', 'target', '/a b'), EditError)
  const resp = 'HTTP/1.1 200 OK\r\n\r\n'
  assert.equal(setAttr(resp, 'response', 'status', '403'), 'HTTP/1.1 403 OK\r\n\r\n')
  assert.equal(setAttr(resp, 'response', 'reason', 'Forbidden here'), 'HTTP/1.1 200 Forbidden here\r\n\r\n')
  const s = REQ.indexOf('a=1')
  const t = transformSpan(REQ, s, s + 3, b64Encode)
  assert.equal(t.raw, REQ.replace('a=1', 'YT0x'))
  assert.deepEqual(t.span, [s, s + 4])
})

test('HTTP/2: host edits go to :authority, pseudo-header names are accepted', () => {
  const h2 = 'GET / HTTP/2\r\n:scheme: https\r\n:authority: a.test\r\n\r\n'
  assert.equal(setAttr(h2, 'request', 'host', 'b.test'), 'GET / HTTP/2\r\n:scheme: https\r\n:authority: b.test\r\n\r\n')
  assert.equal(setHeader(h2, 'request', 0, ':scheme', 'http'), 'GET / HTTP/2\r\n:scheme: http\r\n:authority: a.test\r\n\r\n')
  assert.throws(() => addHeader(h2, 'request', 'a:b', '1'))
})

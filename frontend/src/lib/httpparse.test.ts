import { test } from 'node:test'
import assert from 'node:assert/strict'
import { header, itemsAt, locatable, parseMessage } from './httpparse.ts'
import { b64Decode, b64Encode, decodings, htmlDecode, htmlEncode, urlDecode, urlEncodeAll, urlEncodeKey, utf8Length } from './codec.ts'

const slice = (raw: string, s: [number, number]) => raw.slice(s[0], s[1])

test('request line, duplicate headers, duplicate query params', () => {
  const raw = 'GET /search?q=a%20b&tag=x&tag=y&flag&e=%E2%82%AC+1 HTTP/1.1\r\nHost: shop.test\r\nAccept: */*\r\nX-Dup: 1\r\nX-Dup: 2\r\n\r\n'
  const p = parseMessage(raw)
  assert.equal(p.kind, 'request')
  assert.equal(p.method!.text, 'GET')
  assert.equal(p.proto!.text, 'HTTP/1.1')
  assert.deepEqual(p.headers.map((h) => [h.name, h.value]), [['Host', 'shop.test'], ['Accept', '*/*'], ['X-Dup', '1'], ['X-Dup', '2']])
  assert.equal(slice(raw, p.headers[3].line), 'X-Dup: 2\r\n')
  assert.deepEqual(p.query.map((q) => [q.name, q.value, q.hasEq]), [['q', 'a b', true], ['tag', 'x', true], ['tag', 'y', true], ['flag', '', false], ['e', '€ 1', true]])
  assert.equal(slice(raw, p.query[2].span), 'tag=y')
  assert.equal(p.warnings.length, 0)
  assert.equal(p.bodyInfo.format, 'none')
})

test('cookies and set-cookie attributes', () => {
  const raw = 'GET / HTTP/1.1\r\nCookie: sid=abc; theme=dark;  lang=en\r\nCookie: second=2\r\n\r\n'
  const p = parseMessage(raw)
  assert.deepEqual(p.cookies.map((c) => [c.name, c.value, c.group]), [['sid', 'abc', 'cookie:0'], ['theme', 'dark', 'cookie:0'], ['lang', 'en', 'cookie:0'], ['second', '2', 'cookie:1']])
  assert.equal(slice(raw, p.cookies[2].span), 'lang=en')
  const resp = 'HTTP/1.1 302 Found\r\nSet-Cookie: sid=xyz; Path=/; HttpOnly; Secure; SameSite=Lax\r\nSet-Cookie: a=1\r\nLocation: /\r\n\r\n'
  const r = parseMessage(resp)
  assert.equal(r.kind, 'response')
  assert.equal(r.status!.text, '302')
  assert.equal(r.reason!.text, 'Found')
  assert.equal(r.setCookies[0].name, 'sid')
  assert.deepEqual(r.setCookies[0].attrs, [{ name: 'Path', value: '/' }, { name: 'HttpOnly', value: null }, { name: 'Secure', value: null }, { name: 'SameSite', value: 'Lax' }])
})

test('form, JSON, XML and multipart bodies', () => {
  const form = 'POST /login HTTP/1.1\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: 30\r\n\r\nuser=al+ice&pass=p%26w&remember'
  const f = parseMessage(form)
  assert.equal(f.bodyInfo.format, 'form')
  assert.deepEqual(f.bodyParams.map((x) => [x.name, x.value]), [['user', 'al ice'], ['pass', 'p&w'], ['remember', '']])

  const json = 'POST /api HTTP/1.1\r\nContent-Type: application/json\r\n\r\n{"user":{"name":"Al\\u0069","id":7},"tags":["a","b"],"ok":true,"none":null,"empty":{}}'
  const j = parseMessage(json)
  assert.equal(j.bodyInfo.format, 'json')
  assert.deepEqual(j.bodyParams.map((x) => [x.name, x.value, x.jsonType]), [
    ['user.name', 'Ali', 'string'], ['user.id', '7', 'number'], ['tags[0]', 'a', 'string'], ['tags[1]', 'b', 'string'],
    ['ok', 'true', 'boolean'], ['none', 'null', 'null'], ['empty', '{}', 'object']])
  assert.equal(slice(json, j.bodyParams[0].valueSpan), '"Al\\u0069"')
  assert.equal(j.bodyParams[2].renamable, false)
  assert.equal(j.bodyInfo.tree!.children!.length, 5)

  const xml = 'POST /soap HTTP/1.1\r\nContent-Type: text/xml\r\n\r\n<?xml version="1.0"?><env a="1 &amp; 2"><user id="7"><name>Bob &lt;3</name><empty></empty></user><![CDATA[x]]></env>'
  const x = parseMessage(xml)
  assert.equal(x.bodyInfo.format, 'xml', x.bodyInfo.error)
  assert.deepEqual(x.bodyParams.map((q) => [q.name, q.value]), [['env/@a', '1 & 2'], ['env/user/@id', '7'], ['env/user/name', 'Bob <3'], ['env/user/empty', '']])
  assert.equal(slice(xml, x.bodyParams[2].valueSpan), 'Bob &lt;3')
  assert.equal(x.bodyParams[3].valueSpan[0], x.bodyParams[3].valueSpan[1])

  const mp = 'POST /up HTTP/1.1\r\nContent-Type: multipart/form-data; boundary=----B1\r\n\r\n' +
    '------B1\r\nContent-Disposition: form-data; name="title"\r\n\r\nHello\r\nworld\r\n' +
    '------B1\r\nContent-Disposition: form-data; name="file"; filename="a.txt"\r\nContent-Type: text/plain\r\n\r\nfile body\r\n' +
    '------B1--\r\n'
  const m = parseMessage(mp)
  assert.equal(m.bodyInfo.format, 'multipart')
  assert.equal(m.bodyInfo.error, '')
  assert.deepEqual(m.bodyParams.map((q) => [q.name, q.value, q.file?.filename ?? null]), [['title', 'Hello\r\nworld', null], ['file', 'file body', 'a.txt']])
  assert.equal(slice(mp, m.bodyParams[0].nameSpan!), 'title')
  assert.equal(m.bodyEol, '\r\n')
})

test('malformed and incomplete messages never throw', () => {
  const cases = ['', '\r\n', 'GARBAGE', 'GET', 'GET /', 'GET / HTTP/1.1\r\nno colon here\r\nX: 1', 'HTTP/1.1\r\n\r\n',
    'HTTP/1.1 abc\r\n', 'POST / HTTP/1.1\r\nContent-Type: application/json\r\n\r\n{"a":', 'POST / HTTP/1.1\r\nContent-Type: multipart/form-data\r\n\r\n--x',
    'POST / HTTP/1.1\r\nContent-Type: text/xml\r\n\r\n<a><b></a>', 'GET / HTTP/1.1\r\nX: a\r\n folded\r\n\r\n', '\u0000\u0001binary']
  for (const c of cases) {
    const p = parseMessage(c)
    assert.ok(Array.isArray(p.headers))
  }
  const bad = parseMessage('GET / HTTP/1.1\r\nno colon here\r\nX: 1\r\n\r\n')
  assert.equal(bad.headers[0].malformed, true)
  assert.ok(bad.warnings.some((w) => w.includes('no colon')))
  assert.ok(parseMessage('POST / HTTP/1.1\r\nContent-Type: application/json\r\n\r\n{"a":').bodyInfo.error.startsWith('Invalid JSON'))
  assert.ok(parseMessage('POST / HTTP/1.1\r\nContent-Type: multipart/form-data\r\n\r\n--x').bodyInfo.error.includes('boundary'))
  assert.equal(parseMessage('POST / HTTP/1.1\r\n\r\n\u0000\u0001\u0002').bodyInfo.format, 'binary')
  const folded = parseMessage('GET / HTTP/1.1\r\nX: a\r\n folded\r\nY: 2\r\n\r\n')
  assert.deepEqual(folded.headers.map((h) => h.name), ['X', 'Y'])
})

test('selection maps to the most specific item', () => {
  const raw = 'GET /a?user_id=42&x=1 HTTP/1.1\r\nCookie: sid=abc\r\n\r\n'
  const p = parseMessage(raw)
  const items = locatable(p)
  const s = raw.indexOf('user_id=42')
  assert.deepEqual(itemsAt(items, s, s + 'user_id=42'.length), ['q:0'])
  assert.deepEqual(itemsAt(items, s + 8, s + 10), ['q:0']) // just "42"
  const c = raw.indexOf('abc')
  assert.deepEqual(itemsAt(items, c + 1, c + 1), ['c0:0']) // caret inside the cookie value (Cookie is header 0)
  const h = raw.indexOf('Cookie')
  assert.deepEqual(itemsAt(items, h, h + 3), ['h:0'])
})

test('codecs', () => {
  assert.equal(urlEncodeKey('a b&c=d+e#f;g/h?é'), 'a%20b%26c%3Dd%2Be%23f%3Bg/h?%C3%A9')
  assert.equal(urlEncodeKey('a b', '+'), 'a+b')
  assert.equal(urlEncodeAll('a/b c'), 'a%2Fb%20c')
  assert.equal(urlDecode('a%20b+c%E2%82%AC'), 'a b+c€')
  assert.equal(urlDecode('a+b', true), 'a b')
  assert.equal(urlDecode('bad%FFseq%zz'), 'bad%FFseq%zz') // invalid sequences kept
  assert.equal(b64Encode('héllo'), 'aMOpbGxv')
  assert.equal(b64Decode('aMOpbGxv'), 'héllo')
  assert.equal(b64Decode('aGk'), 'hi') // missing padding
  assert.equal(b64Decode('a-_b'), b64Decode('a+/b')) // URL-safe alphabet
  assert.equal(b64Decode('not base64!'), null)
  assert.equal(htmlEncode(`<a href="x">'&'</a>`), '&lt;a href=&quot;x&quot;&gt;&#x27;&amp;&#x27;&lt;/a&gt;')
  assert.equal(htmlDecode('&lt;b&gt; &#65;&#x42; &unknown; &amp;amp;'), '<b> AB &unknown; &amp;')
  assert.equal(utf8Length('aé€😀'), 1 + 2 + 3 + 4)
  assert.deepEqual(decodings('eyJhIjoxfQ').map((d) => d.label), ['Base64-decoded'])
  assert.deepEqual(decodings('plain').map((d) => d.label), [])
})

test('HTTP/2 text form: pseudo-headers are headers, version is HTTP/2', () => {
  const raw = 'GET /a?x=1 HTTP/2\r\n:scheme: https\r\n:authority: ex.test\r\ncookie: a=1\r\ncookie: b=2\r\n\r\n'
  const p = parseMessage(raw, 'request')
  assert.equal(p.proto!.text, 'HTTP/2')
  assert.deepEqual(p.headers.map((h) => [h.name, h.value]), [[':scheme', 'https'], [':authority', 'ex.test'], ['cookie', 'a=1'], ['cookie', 'b=2']])
  assert.equal(p.warnings.length, 0)
  assert.equal(p.cookies.length, 2)
  assert.equal(header(p, ':authority')!.value, 'ex.test')
})

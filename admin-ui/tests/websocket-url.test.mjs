import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'

const web = new URL('../../api/resources/web/', import.meta.url)
const source = readFileSync(new URL('js/src/connection.ts', web), 'utf8')

// The Dart bundle that used to carry the compiled helper is retired; the
// source is the single served implementation now. Extract and execute the
// real helper instead of restating its branches in the test.
function loadWebSocketUrl() {
  assert.match(source, /const SCHEMA\s*=\s*location\.protocol\s*==\s*"https:"\s*\?\s*"wss:\/\/"\s*:\s*"ws:\/\/"/)
  assert.match(source, /const PORT = 21116/)
  const start = source.indexOf('function getrUriFromRs(')
  assert.ok(start > 0, 'getrUriFromRs missing from connection.ts')
  let depth = 0
  let end = -1
  for (let i = source.indexOf('{', start); i < source.length; i++) {
    if (source[i] === '{') depth++
    else if (source[i] === '}' && --depth === 0) { end = i + 1; break }
  }
  assert.ok(end > start, 'could not brace-match getrUriFromRs')
  const helper = source.slice(start, end).replace(/:\s*(?:string|Boolean|number)\b/g, '')
  return (enabled, protocol, relay, host = 'desk.example.org', offset = 0) => {
    const location = { host: 'web.example.org:8443' }
    const make = runInNewContext(helper + ';getrUriFromRs', {
      window: { deskforgeWsProxy: enabled }, location, SCHEMA: protocol, PORT: 21116,
    })
    return make(host, relay, offset)
  }
}

test('connection selects both same-origin WSS routes and preserves legacy direct ports', () => {
  const url = loadWebSocketUrl()
  assert.equal(url(true, 'wss://', false), 'wss://web.example.org:8443/ws/id')
  assert.equal(url(true, 'wss://', true, 'relay.example.org:21117', 2), 'wss://web.example.org:8443/ws/relay')
  assert.equal(url(true, 'ws://', true), 'ws://web.example.org:8443/ws/relay')
  assert.equal(url(false, 'ws://', false), 'ws://desk.example.org:21118')
  assert.equal(url(false, 'wss://', true, 'relay.example.org:21117', 2), 'wss://relay.example.org:21119')
})

test('connection keeps IPv6 literals whole and brackets bare ones', () => {
  const url = loadWebSocketUrl()
  // A bare IPv6 literal has no port and is not a valid URL authority.
  assert.equal(url(false, 'ws://', false, 'fd00::1'), 'ws://[fd00::1]:21118')
  assert.equal(url(false, 'ws://', false, '::1'), 'ws://[::1]:21118')
  // No explicit port keeps the legacy relay offset, as for a hostname.
  assert.equal(url(false, 'ws://', true, 'fd00::1'), 'ws://[fd00::1]:21119')
  // Bracketed literals keep their brackets; an explicit port is still shifted.
  assert.equal(url(false, 'ws://', false, '[fd00::1]'), 'ws://[fd00::1]:21118')
  assert.equal(url(false, 'ws://', false, '[fd00::1]:21116'), 'ws://[fd00::1]:21118')
  assert.equal(url(false, 'ws://', true, '[fd00::1]:21116'), 'ws://[fd00::1]:21119')
  assert.equal(url(false, 'ws://', true, '[fd00::1]:21116', 2), 'ws://[fd00::1]:21118')
  // Hostnames and IPv4 keep the legacy split.
  assert.equal(url(false, 'ws://', false, '192.168.1.10'), 'ws://192.168.1.10:21118')
  assert.equal(url(false, 'ws://', false, '192.168.1.10:21116'), 'ws://192.168.1.10:21118')
})

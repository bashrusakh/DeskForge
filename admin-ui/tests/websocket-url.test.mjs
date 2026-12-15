import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'

const web = new URL('../../api/resources/web/', import.meta.url)
const source = readFileSync(new URL('js/src/connection.ts', web), 'utf8')
const worker = readFileSync(new URL('flutter_service_worker.js', web), 'utf8')

test('connection selects both same-origin WSS routes and preserves legacy direct ports', () => {
  // The Dart bundle that used to carry the compiled helper is retired; the
  // source is the single served implementation now. Extract and execute the
  // real helper instead of restating its branches in the test.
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
  const url = (enabled, protocol, relay, host = 'desk.example.org', offset = 0) => {
    const location = { host: 'web.example.org:8443' }
    const make = runInNewContext(helper + ';getrUriFromRs', {
      window: { deskforgeWsProxy: enabled }, location, SCHEMA: protocol, PORT: 21116,
    })
    return make(host, relay, offset)
  }
  assert.equal(url(true, 'wss://', false), 'wss://web.example.org:8443/ws/id')
  assert.equal(url(true, 'wss://', true, 'relay.example.org:21117', 2), 'wss://web.example.org:8443/ws/relay')
  assert.equal(url(true, 'ws://', true), 'ws://web.example.org:8443/ws/relay')
  assert.equal(url(false, 'ws://', false), 'ws://desk.example.org:21118')
  assert.equal(url(false, 'wss://', true, 'relay.example.org:21117', 2), 'wss://relay.example.org:21119')
})

test('retired flutter service worker neutralizes old caches without intercepting the UI', () => {
  // No fetch handler: the old worker must never serve the Vue UI from the
  // Flutter cache. Install/activate only drop flutter-* caches and claim.
  assert.doesNotMatch(worker, /addEventListener\(['"]fetch['"]/)
  assert.match(worker, /addEventListener\(['"]install['"][\s\S]*skipWaiting/)
  assert.match(worker, /addEventListener\(['"]activate['"][\s\S]*caches\.keys\(\)/)
  assert.match(worker, /indexOf\(['"]flutter-['"]\) === 0[\s\S]*caches\.delete/)
  assert.match(worker, /clients\.claim\(\)/)
})

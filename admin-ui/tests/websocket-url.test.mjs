import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import { createHash } from 'node:crypto'

const web = new URL('../../api/resources/web/', import.meta.url)
const bundle = readFileSync(new URL('js/dist/index.js', web), 'utf8')
const source = readFileSync(new URL('js/src/connection.ts', web), 'utf8')
const worker = readFileSync(new URL('flutter_service_worker.js', web), 'utf8')

test('served bundle selects both same-origin WSS routes and preserves legacy direct ports', () => {
  // Exercise the actual checked-in bundle's URL helper, without loading Flutter/DOM.
  const start = bundle.indexOf('function hu(e,u=!1,r=0)')
  const end = bundle.indexOf('function lu(', start)
  assert.ok(start >= 0 && end > start)
  const helper = bundle.slice(start, end)
  const url = (enabled, protocol, relay, host = 'desk.example.org', offset = 0) => {
    const location = { host: 'web.example.org:8443' }
    const make = runInNewContext(helper + ';hu', {
      window: { deskforgeWsProxy: enabled }, location, un: protocol, en: 21116,
    })
    return make(host, relay, offset)
  }
  assert.equal(url(true, 'wss://', false), 'wss://web.example.org:8443/ws/id')
  assert.equal(url(true, 'wss://', true, 'relay.example.org:21117', 2), 'wss://web.example.org:8443/ws/relay')
  assert.equal(url(true, 'ws://', true), 'ws://web.example.org:8443/ws/relay')
  assert.equal(url(false, 'ws://', false), 'ws://desk.example.org:21118')
  assert.equal(url(false, 'wss://', true, 'relay.example.org:21117', 2), 'wss://relay.example.org:21119')
  assert.match(source, /window\.deskforgeWsProxy/)
  assert.match(source, /location\.host \+ "\/ws\/"/)
})

test('service worker manifest matches the updated served assets', () => {
  for (const [name, path] of [['js/dist/index.js', 'js/dist/index.js'], ['index.html', 'index.html'], ['/', 'index.html']]) {
    const hash = createHash('md5').update(readFileSync(new URL(path, web))).digest('hex')
    assert.ok(worker.includes(JSON.stringify(name) + ': "' + hash + '"'), name)
  }
})

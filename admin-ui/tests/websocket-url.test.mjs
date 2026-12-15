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
  // Minified names change on every rebuild, so anchor on the helper's stable
  // behavior marker and brace-match its body instead of the next function name.
  const marker = bundle.indexOf('if(window.deskforgeWsProxy)return')
  assert.ok(marker > 0)
  const start = bundle.lastIndexOf('function ', marker)
  let depth = 0
  let end = -1
  for (let i = bundle.indexOf('{', start); i < bundle.length; i++) {
    if (bundle[i] === '{') depth++
    else if (bundle[i] === '}' && --depth === 0) { end = i + 1; break }
  }
  assert.ok(start >= 0 && end > start)
  const helper = bundle.slice(start, end)
  const name = helper.match(/^function (\w+)/)[1]
  // The constants the helper closes over are minified as well. Derive them from
  // their stable values instead of hardcoding identifiers: SCHEMA is the
  // binding initialized from location.protocol to the wss/ws prefixes, and the
  // default port is the binding initialized to 21116.
  const bindings = [...bundle.matchAll(/(?:^|[;},])\s*(?:var\s+)?([A-Za-z_$][\w$]*)=([^;,{}]*)/g)]
    .map(([, identifier, value]) => ({ identifier, value }))
  const derive = (description, predicate) => {
    const names = bindings.filter(predicate).map(({ identifier }) => identifier)
    assert.equal(names.length, 1, `expected exactly one ${description} binding in the served bundle, found ${names.length}`)
    return names[0]
  }
  const schema = derive('SCHEMA', ({ value }) => value.includes('wss://') && value.includes('ws://'))
  const defaultPort = derive('default port', ({ value }) => value === '21116')
  const url = (enabled, protocol, relay, host = 'desk.example.org', offset = 0) => {
    const location = { host: 'web.example.org:8443' }
    const make = runInNewContext(helper + ';' + name, {
      window: { deskforgeWsProxy: enabled }, location, [schema]: protocol, [defaultPort]: 21116,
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

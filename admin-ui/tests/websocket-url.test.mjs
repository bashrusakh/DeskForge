import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import { createHash } from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const web = new URL('../../api/resources/web/', import.meta.url)
const bundle = readFileSync(new URL('js/dist/index.js', web), 'utf8')
const source = readFileSync(new URL('js/src/connection.ts', web), 'utf8')
const worker = readFileSync(new URL('flutter_service_worker.js', web), 'utf8')

// Manifest entries that were already stale on the branch base: the Flutter
// service worker is a build artifact regenerated only by a full web build, and
// these files changed afterwards without one. Each pair pins the audited
// manifest hash and the file hash at that baseline, so further drift in either
// fails the test instead of being silently ignored. Regenerate the manifest and
// prune an entry once the web build is next produced.
const KNOWN_STALE = {
  'assets/NOTICES': { manifest: '5550015e65deb04cb66d6d6a7719a454', file: '7b68ec67708c0f4f74502224f68bdd93' },
  'js/src/connection.ts': { manifest: '41227113806d32ddc469005c0b4b9185', file: 'a73fef7329bc3c0a14ee430c7aa4b151' },
  'js/src/main.ts': { manifest: '8b48889fa8ee4e464a8e5580c386e494', file: 'b0f2bfbc183c87e47c5ed802a54fbfa6' },
  'js/src/vite-env.d.ts': { manifest: 'db266f67270495e5478804f291146e99', file: '4c531b6361cf97c34ebbca5c258ecc96' },
  'js/vite.config.js': { manifest: '42132f5fd99e75b4025408f9050436ec', file: 'c305f98a84c4bb0a7b1f6f423f86a27f' },
}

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

  // Audit every manifest entry backed by a tracked file, not just the entries
  // hardcoded above: any served file that changed without regenerating the
  // worker must fail here (js/yarn.lock was exactly that case).
  const entries = new Map(
    [...worker.matchAll(/^\s*"([^"]+)": "([0-9a-f]{32})",?$/gm)].map(([, name, hash]) => [name, hash]),
  )
  assert.ok(entries.size > 1000, `parsed only ${entries.size} manifest entries`)
  const repo = fileURLToPath(new URL('../../', import.meta.url))
  const tracked = execFileSync('git', ['ls-files', '-z', '--', 'api/resources/web'], { cwd: repo, encoding: 'utf8' })
    .split('\0').filter(Boolean).map((path) => path.replace(/^api\/resources\/web\//, ''))
  let audited = 0
  for (const name of tracked) {
    const manifestHash = entries.get(name)
    if (manifestHash === undefined) continue
    const fileHash = createHash('md5').update(readFileSync(new URL(name, web))).digest('hex')
    const known = KNOWN_STALE[name]
    if (known) {
      assert.equal(manifestHash, known.manifest, `${name}: known-stale manifest hash changed; regenerate the worker and prune the allowlist`)
      assert.equal(fileHash, known.file, `${name}: file changed since the known-stale audit; regenerate the manifest instead of extending the allowlist`)
      continue
    }
    assert.equal(manifestHash, fileHash, `${name}: flutter_service_worker.js hash is stale`)
    audited++
  }
  assert.ok(audited > 100, `audited only ${audited} manifest entries`)
})

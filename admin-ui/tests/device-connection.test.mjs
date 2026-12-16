import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { normalizeDeviceId, scheduleNativeLaunchHint } from '../src/utils/deviceConnection.mjs'

test('numeric IDs normalize common grouping spaces without rewriting custom IDs', () => {
  for (const raw of ['123 456 789','123\u00a0456\u202f789',' 123\t456\n789 ','123456789']) {
    assert.equal(normalizeDeviceId(raw), '123456789')
  }
  for (const raw of ['custom-id','123@server:21116?key=abc','name with spaces','001-234','设备-123']) {
    assert.equal(normalizeDeviceId(raw), raw)
  }
  assert.equal(normalizeDeviceId('  custom-id  '), 'custom-id')
  assert.equal(normalizeDeviceId('  '), '')
})

function fixture() {
  const listeners = new Set()
  let callback, cancelled = 0, notified = 0
  const doc = { hidden: false, addEventListener(name, fn) { listeners.add(fn) }, removeEventListener(name, fn) { listeners.delete(fn) } }
  const timers = { schedule(fn, delay) { assert.equal(delay,3000); callback = fn; return 1 }, cancel(id) { assert.equal(id,1); cancelled++ } }
  const stop = scheduleNativeLaunchHint(doc, () => notified++, timers)
  return { doc, listeners, stop, tick: () => callback(), hide: () => { doc.hidden = true; [...listeners].forEach(fn => fn()) }, notified: () => notified, cancelled: () => cancelled }
}

test('launch hint is conditional, one-shot, cancelled on leaving the visible tab', () => {
  const visible = fixture()
  visible.tick()
  visible.tick()
  assert.equal(visible.notified(), 1)
  assert.equal(visible.listeners.size, 0)
  const hidden = fixture()
  hidden.hide()
  hidden.doc.hidden = false
  hidden.tick()
  assert.equal(hidden.notified(), 0)
  assert.equal(hidden.cancelled(), 1)
  assert.equal(hidden.listeners.size, 0)
  const replaced = fixture()
  replaced.stop()
  replaced.tick()
  assert.equal(replaced.notified(), 0)
})

test('dashboard connection and device/contact filters use the same normalizer', () => {
  const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
  assert.equal(src('views/index/index.vue').match(/normalizeDeviceId\(quickId.value\)/g)?.length, 2)
  for (const path of ['views/peer/index.vue','views/my/peer/index.vue','views/address_book/index.js']) {
    assert.match(src(path), /listQuery.id = normalizeDeviceId\(listQuery.id\)/)
  }
  assert.match(src('utils/peer.js'), /T\('RustDeskClientLaunchHint'\)/)
  assert.doesNotMatch(src('utils/peer.js'), /RustDeskClientNotFound/)
  for (const lang of ['en','ru','zh_CN']) {
    const locale = JSON.parse(src('utils/i18n/' + lang + '.json'))
    assert.ok(locale.RustDeskClientLaunchHint.One)
  }
})

test('native launch registers the hint before dispatch and cleans up on dispatch failure', () => {
  const source = readFileSync(new URL('../src/utils/peer.js', import.meta.url), 'utf8')
  assert.ok(source.indexOf('cancelLaunchHint = scheduleNativeLaunchHint(') < source.indexOf('a.click()'))
  assert.match(source, /try \{\s+a.click\(\)\s+\} catch \{\s+cancelLaunchHint\(\)/)
})

test('default timers do not receive the adapter object as their receiver', t => {
  const listeners = new Set()
  const doc = { hidden: false, addEventListener(name, fn) { listeners.add(fn) }, removeEventListener(name, fn) { listeners.delete(fn) } }
  let callback, cancelled = 0, notified = 0
  // Firefox rejects Window timer methods invoked with an arbitrary receiver.
  t.mock.method(globalThis, 'setTimeout', function (fn, delay) {
    assert.ok(this === undefined || this === globalThis)
    assert.equal(delay, 3000)
    callback = fn
    return 1
  })
  t.mock.method(globalThis, 'clearTimeout', function (id) {
    assert.ok(this === undefined || this === globalThis)
    assert.equal(id, 1)
    cancelled++
  })
  const stop = scheduleNativeLaunchHint(doc, () => notified++)
  callback()
  stop()
  assert.equal(cancelled, 1)
  assert.equal(notified, 1)
  assert.equal(listeners.size, 0)
})

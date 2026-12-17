import test from 'node:test'
import assert from 'node:assert/strict'
import { copyTextToClipboard } from '../src/session/clipboard.ts'
import { createVueSink } from '../src/session/vue-sink.ts'
import {
  CLIPBOARD_FAILURE_NOTICE_MS,
  shouldNotifyClipboardFailure,
} from '../src/session/clipboard-notice.ts'

function fakeDocument({ supported = true, execResult = true, execThrows = false } = {}) {
  const events = []
  return {
    events,
    doc: {
      queryCommandSupported: (command) => {
        events.push(['supported', command])
        return supported
      },
      createElement: (tag) => {
        events.push(['create', tag])
        return {
          style: {},
          textContent: '',
          select() {
            events.push(['select', this.textContent])
          },
        }
      },
      execCommand: (command) => {
        events.push(['exec', command])
        if (execThrows) throw new Error('denied')
        return execResult
      },
      body: {
        appendChild: (el) => events.push(['append', el.textContent]),
        removeChild: (el) => events.push(['remove', el.textContent]),
      },
    },
  }
}

test('uses the async clipboard API first in a secure context', async () => {
  const written = []
  const { doc, events } = fakeDocument()
  const ok = await copyTextToClipboard('hello', {
    isSecureContext: true,
    clipboard: { writeText: async (text) => written.push(text) },
    document: doc,
  })
  assert.equal(ok, true)
  assert.deepEqual(written, ['hello'])
  assert.deepEqual(events, [])
})

test('falls back to execCommand when the clipboard API rejects', async () => {
  const { doc, events } = fakeDocument({ execResult: true })
  const ok = await copyTextToClipboard('hello', {
    isSecureContext: true,
    clipboard: { writeText: async () => Promise.reject(new Error('denied')) },
    document: doc,
  })
  assert.equal(ok, true)
  assert.deepEqual(events, [
    ['supported', 'copy'],
    ['create', 'textarea'],
    ['append', 'hello'],
    ['select', 'hello'],
    ['exec', 'copy'],
    ['remove', 'hello'],
  ])
})

test('plain-HTTP deployments skip the clipboard API and still copy', async () => {
  let clipboardCalls = 0
  const { doc } = fakeDocument()
  const ok = await copyTextToClipboard('insecure', {
    isSecureContext: false,
    clipboard: { writeText: async () => (clipboardCalls += 1) },
    document: doc,
  })
  assert.equal(ok, true)
  assert.equal(clipboardCalls, 0)
})

test('a missing clipboard API also uses the fallback', async () => {
  const { doc } = fakeDocument()
  assert.equal(await copyTextToClipboard('text', { isSecureContext: true, document: doc }), true)
})

test('prefers the legacy clipboardData path over execCommand', async () => {
  const calls = []
  const { doc, events } = fakeDocument()
  const ok = await copyTextToClipboard('legacy', {
    clipboardData: {
      setData: (format, text) => {
        calls.push([format, text])
        return true
      },
    },
    document: doc,
  })
  assert.equal(ok, true)
  assert.deepEqual(calls, [['Text', 'legacy']])
  assert.deepEqual(events, [])
})

test('reports failure when every path is unavailable or throws', async () => {
  assert.equal(await copyTextToClipboard('nothing', {}), false)

  const unsupported = fakeDocument({ supported: false })
  assert.equal(await copyTextToClipboard('none', { document: unsupported.doc }), false)
  assert.deepEqual(unsupported.events, [['supported', 'copy']])

  const denied = fakeDocument({ execThrows: true })
  assert.equal(await copyTextToClipboard('boom', { document: denied.doc }), false)
  // The textarea is removed even when execCommand throws.
  assert.deepEqual(denied.events.at(-1), ['remove', 'boom'])

  const rejected = fakeDocument({ execResult: false })
  assert.equal(await copyTextToClipboard('no', { document: rejected.doc }), false)
  assert.deepEqual(rejected.events.at(-1), ['remove', 'no'])
})

test('clipboard failure warnings are throttled without dropping failures', () => {
  const interval = CLIPBOARD_FAILURE_NOTICE_MS
  assert.ok(interval > 0)

  // First failure warns.
  assert.equal(shouldNotifyClipboardFailure(1, 0, 1000, 0), true)
  // Further failures inside the window stay silent...
  assert.equal(shouldNotifyClipboardFailure(2, 1, 2000, 1000), false)
  assert.equal(shouldNotifyClipboardFailure(5, 4, 1000 + interval - 1, 1000), false)
  // ...but the next one after the window warns again.
  assert.equal(shouldNotifyClipboardFailure(6, 5, 1000 + interval, 1000), true)
  // A reset counter (new connect) never warns and re-arms the next failure.
  assert.equal(shouldNotifyClipboardFailure(0, 6, 2000, 1000), false)
  assert.equal(shouldNotifyClipboardFailure(1, 0, 2100, 0), true)
  // An unchanged counter (e.g. a re-render) does not warn.
  assert.equal(shouldNotifyClipboardFailure(1, 1, 999999, 0), false)
})

test('expired clipboard writes do not enter either fallback after a delayed rejection', async () => {
  for (const legacy of [false, true]) {
    const { doc, events } = fakeDocument()
    let reject
    let current = true
    let legacyCalls = 0
    const env = {
      isSecureContext: true,
      clipboard: { writeText: () => new Promise((_, fail) => { reject = fail }) },
      clipboardData: legacy ? { setData: () => { legacyCalls++; return true } } : undefined,
      document: doc,
    }
    const pending = copyTextToClipboard('old', env, () => current)
    current = false
    reject(Error('denied'))
    assert.equal(await pending, false)
    assert.equal(legacyCalls, 0)
    assert.deepEqual(events, [])
    assert.equal(await copyTextToClipboard('already stale', env, () => current), false)
  }
})

test('clipboard failure feedback belongs only to the current session', async () => {
  let failures = 0
  let current = true
  let settle
  let copies = 0
  const sink = createVueSink({
    store: { recordClipboardFailure: () => failures++ },
    frameSink: {},
    copyText: () => { copies++; return new Promise(resolve => { settle = resolve }) },
  })
  const stale = sink.copyToClipboard('old', () => current)
  current = false
  settle(false)
  await stale
  assert.equal(failures, 0)
  await sink.copyToClipboard('already stale', () => current)
  assert.equal(copies, 1)
  current = true
  const active = sink.copyToClipboard('new', () => current)
  settle(false)
  await active
  assert.equal(failures, 1)
})

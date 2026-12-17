import test from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import { useSessionStore } from '../src/store/session.ts'
import { createVueSink } from '../src/session/vue-sink.ts'
import { createChromeActions } from '../src/session/session-actions.ts'

function peerInfo() {
  return {
    username: 'remote',
    hostname: 'desk',
    platform: 'Linux',
    version: '1.0',
    current_display: 0,
    displays: [
      { x: 0, y: 0, width: 1920, height: 1080, name: 'Primary', cursor_embedded: false },
      { x: 0, y: 0, width: 1280, height: 720, name: 'Secondary', cursor_embedded: false },
    ],
  }
}

function setup() {
  setActivePinia(createPinia())
  const store = useSessionStore()
  const calls = []
  const facade = {
    close: () => calls.push(['close']),
    reconnect: () => calls.push(['reconnect']),
    refresh: () => calls.push(['refresh']),
    lockScreen: () => calls.push(['lockScreen']),
    ctrlAltDel: () => calls.push(['ctrlAltDel']),
    switchDisplay: (display) => calls.push(['switchDisplay', display]),
    changeDisplayResolution: (size) => calls.push(['changeDisplayResolution', size]),
    setImageQuality: (quality) => calls.push(['setImageQuality', quality]),
    setCodecPreference: (codec) => calls.push(['setCodecPreference', codec]),
    toggleOption: (name) => calls.push(['toggleOption', name]),
    setOption: (name, value) => calls.push(['setOption', name, value]),
    sendChat: (text) => calls.push(['sendChat', text]),
  }
  const actions = createChromeActions(facade, store)
  return { store, calls, actions }
}

const frameSink = { attach() {}, detach() {}, draw() {} }

test('toolbar controls emit their exact facade payloads', () => {
  const { actions, calls } = setup()
  actions.disconnect()
  actions.reconnect()
  actions.refresh()
  actions.lockScreen()
  actions.ctrlAltDel()
  actions.selectDisplay(1)
  actions.selectQuality('best')
  actions.selectCodec('h264')
  actions.togglePeerOption('privacy-mode')
  actions.setPeerOption('auto-login', true)
  actions.sendChat('  hello  ')
  actions.sendChat('   ')

  assert.deepEqual(calls, [
    ['close'],
    ['reconnect'],
    ['refresh'],
    ['lockScreen'],
    ['ctrlAltDel'],
    ['switchDisplay', 1],
    ['setImageQuality', 'best'],
    ['setCodecPreference', 'h264'],
    ['toggleOption', 'privacy-mode'],
    ['setOption', 'auto-login', true],
    ['sendChat', 'hello'],
  ])
})

test('block input is momentary and never persisted as a peer option', () => {
  const { store, actions, calls } = setup()
  assert.equal(store.inputBlocked, false)

  actions.toggleBlockInput()
  assert.equal(store.inputBlocked, true)
  actions.toggleBlockInput()
  assert.equal(store.inputBlocked, false)

  assert.deepEqual(calls, [['toggleOption', 'block-input'], ['toggleOption', 'unblock-input']])
  store.beginConnect('again')
  assert.equal(store.inputBlocked, false)
})

test('mute playback drops audio packets at the sink and is reversible locally', () => {
  const { store, actions, calls } = setup()
  const played = []
  const sink = createVueSink({
    store,
    frameSink,
    isAudioMuted: () => store.audioMuted,
    playAudio: (packet) => played.push(packet),
  })
  const first = new Uint8Array([1])
  const second = new Uint8Array([2])
  const third = new Uint8Array([3])

  sink.playAudio(first)
  actions.toggleMute()
  assert.equal(store.audioMuted, true)
  sink.playAudio(second)
  actions.toggleMute()
  sink.playAudio(third)

  assert.deepEqual(played, [first, third])
  assert.deepEqual(calls, [])
})

test('display select follows switch_display events instead of the click', () => {
  const { store, actions } = setup()
  store.beginConnect('1')
  store.setPeerInfo(peerInfo())
  assert.equal(store.currentDisplay, 0)

  actions.selectDisplay(1)
  assert.equal(store.currentDisplay, 0)

  store.handleEvent({
    name: 'switch_display',
    payload: { display: 1, width: 1280, height: 720, cursor_embedded: true },
  })
  assert.equal(store.currentDisplay, 1)
  assert.equal(store.remoteWidth, 1280)
  assert.equal(store.cursorEmbedded, true)
})

test('chat log is timestamped, keeps sent messages, and unread resets when read', () => {
  const { store } = setup()
  store.beginConnect('1')
  store.handleEvent({ name: 'chat_client_mode', payload: 'one' })
  store.handleEvent({ name: 'chat_client_mode', payload: 'two' })

  // `chat` mirrors inbound core events only.
  assert.deepEqual(store.chat, ['one', 'two'])
  assert.equal(store.chatLog.length, 2)
  assert.equal(store.chatLog[0].text, 'one')
  assert.equal(store.chatLog[0].direction, 'in')
  assert.equal(typeof store.chatLog[0].at, 'number')
  assert.equal(store.chatUnread, 2)

  // Locally sent messages join the transcript without an unread count or an
  // inbound-mirror entry.
  store.recordOutgoingChat('  reply  ')
  store.recordOutgoingChat('   ')
  assert.equal(store.chatLog.length, 3)
  assert.deepEqual(store.chatLog.at(-1).direction, 'out')
  assert.equal(store.chatLog.at(-1).text, 'reply')
  assert.deepEqual(store.chat, ['one', 'two'])
  assert.equal(store.chatUnread, 2)

  store.markChatRead()
  assert.equal(store.chatUnread, 0)
})

test('permission badges only appear for channels the peer reported', () => {
  const { store } = setup()
  assert.deepEqual(store.permissionsSeen, { keyboard: false, clipboard: false, audio: false })

  store.handleEvent({ name: 'permission', payload: { clipboard: false } })
  assert.deepEqual(store.permissionsSeen, { keyboard: false, clipboard: true, audio: false })
  assert.equal(store.permissions.clipboard, false)

  store.handleEvent({ name: 'permission', payload: { keyboard: true } })
  assert.equal(store.permissionsSeen.keyboard, true)
  assert.deepEqual(store.permissionsSeen, { keyboard: true, clipboard: true, audio: false })
})

test('clipboard copy failures are recorded for the toast host', async () => {
  const { store } = setup()
  const syncSink = createVueSink({ store, frameSink, copyText: () => false })
  assert.equal(syncSink.copyToClipboard('text', () => true), false)
  assert.equal(store.clipboardFailures, 1)

  const okSink = createVueSink({ store, frameSink, copyText: () => true })
  assert.equal(okSink.copyToClipboard('text', () => true), true)
  assert.equal(store.clipboardFailures, 1)

  const asyncSink = createVueSink({ store, frameSink, copyText: () => Promise.resolve(false) })
  assert.equal(await asyncSink.copyToClipboard('text', () => true), false)
  assert.equal(store.clipboardFailures, 2)
})

test('resolution command forwards only the explicit requested mode', () => {
  const { actions, calls, store } = setup()
  store.beginConnect('1')
  store.setPeerInfo(peerInfo())
  const target = { width: 1280, height: 720 }
  actions.selectResolution(target)
  assert.deepEqual(calls, [['changeDisplayResolution', target]])
  assert.equal(store.remoteWidth, 1920)
})

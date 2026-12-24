import test from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import { useSessionStore } from '../src/store/session.ts'
import { createVueSink } from '../src/session/vue-sink.ts'
import { clearCursors, getCursor, putCursor } from '../src/session/cursor-cache.ts'

function peerInfo() {
  return {
    username: 'remote',
    hostname: 'desk',
    platform: 'Linux',
    version: '1.0',
    current_display: 0,
    displays: [
      {
        x: 0,
        y: 0,
        width: 1920,
        height: 1080,
        name: 'Primary',
        online: true,
        cursor_embedded: false,
        scale: 1,
      },
    ],
  }
}

function setup() {
  setActivePinia(createPinia())
  const store = useSessionStore()
  const frames = []
  const cursors = []
  const sink = createVueSink({
    store,
    frameSink: {
      attach() {},
      detach() {},
      draw(frame) {
        frames.push(frame)
      },
    },
    isRetry: (type, title) => type === 'error' && title === 'Connection Error',
    initAudio() {},
    playAudio() {},
    putCursor(data) {
      cursors.push(data)
    },
    copyText: () => true,
    successDelayMs: 5,
  })
  return { store, sink, frames, cursors }
}

test('session events update the store but frames never do', () => {
  const { store, sink, frames, cursors } = setup()
  assert.equal(store.phase, 'idle')

  store.beginConnect('123456')
  assert.equal(store.phase, 'connecting')

  sink.emit({ name: 'connection_ready', payload: { secure: true, direct: false } })
  assert.deepEqual(store.connectionReady, { secure: true, direct: false })

  sink.emit({ name: 'peer_info', payload: peerInfo() })
  assert.equal(store.phase, 'session')
  assert.equal(store.currentDisplay, 0)
  assert.equal(store.remoteWidth, 1920)
  assert.equal(store.remoteHeight, 1080)

  const frame = { y: {}, u: {}, v: {}, format: { displayWidth: 1280, displayHeight: 720 } }
  sink.drawFrame(frame)
  assert.equal(frames.length, 1)
  assert.equal(frames[0], frame)
  assert.equal(JSON.stringify(store.$state).includes('1280'), false)

  sink.emit({ name: 'permission', payload: { keyboard: false, audio: true } })
  assert.equal(store.permissions.keyboard, false)
  assert.equal(store.permissions.clipboard, true)

  sink.emit({ name: 'switch_display', payload: { display: 1, width: 1280, height: 720, cursor_embedded: true } })
  assert.equal(store.currentDisplay, 1)
  assert.equal(store.remoteWidth, 1280)
  assert.equal(store.cursorEmbedded, true)

  sink.emit({ name: 'cursor_id', payload: { id: '7' } })
  sink.emit({ name: 'cursor_position', payload: { x: 10, y: 20 } })
  assert.deepEqual({ ...store.cursor }, { id: '7', x: 10, y: 20, version: 0 })
  assert.equal(store.cursorPositionKnown, true)

  const cursorData = { id: '18446744073709551615', hotx: 1, hoty: 2, width: 2, height: 2, colors: new Uint8Array(16) }
  sink.emit({ name: 'cursor_data', payload: cursorData })
  assert.equal(cursors.length, 1)
  assert.equal(store.cursor.id, '18446744073709551615')
  assert.equal(store.cursor.version, 1)
  assert.equal(JSON.stringify(store.$state).includes('colors'), false)

  sink.emit({ name: 'chat_client_mode', payload: 'hello' })
  sink.emit({ name: 'clipboard', payload: 'copied' })
  assert.deepEqual(store.chat, ['hello'])
  assert.equal(store.clipboard, 'copied')

  sink.onDecodePath('webcodecs-vp9')
  assert.equal(store.decodePath, 'webcodecs-vp9')
})

test('connecting getter tracks the connect surface phase', () => {
  const { store, sink } = setup()
  assert.equal(store.connecting, false)

  store.beginConnect('1')
  assert.equal(store.connecting, true)

  sink.msgbox('input-password', 'Password Required', '')
  assert.equal(store.connecting, false, 'the password prompt ends the connecting phase')
  store.dismissMsgbox()
  assert.equal(store.connecting, true, 'cancelling the password prompt resumes connecting')

  sink.msgbox('error', 'Login Error', 'boom')
  assert.equal(store.connecting, false, 'an error dialog ends the connecting phase')
  store.dismissMsgbox()
  assert.equal(store.phase, 'idle')
  assert.equal(store.connecting, false)

  store.beginConnect('2')
  sink.emit({ name: 'peer_info', payload: peerInfo() })
  assert.equal(store.inSession, true)
  assert.equal(store.connecting, false)

  store.closeSession()
  assert.equal(store.connecting, false)
})

test('msgbox queue drives phase transitions', () => {
  const { store, sink } = setup()
  store.beginConnect('1')

  sink.msgbox('connecting', 'Connecting...', 'Logging in...')
  assert.equal(store.phase, 'connecting')

  sink.msgbox('error', 'Connection Error', 'Reset by the peer')
  assert.equal(store.phase, 'error')
  assert.equal(store.msgbox.hasRetry, true)
  assert.equal(store.msgboxQueue.length, 0)

  sink.msgbox('error', 'Login Error', 'No retry for this one')
  assert.equal(store.msgboxQueue.length, 1)

  store.dismissMsgbox()
  assert.equal(store.phase, 'error')
  assert.equal(store.msgbox.title, 'Login Error')
  assert.equal(store.msgbox.hasRetry, false)

  store.dismissMsgbox()
  assert.equal(store.phase, 'idle')
  assert.equal(store.msgbox, null)
})

test('the connecting dialog is the reconnect indicator and replaces itself', () => {
  // SessionScreen unmounts outside phase 'session', so a reconnect banner
  // inside it could never show; the msgbox host is the single indicator.
  const { store, sink } = setup()
  store.beginConnect('1')

  sink.msgbox('connecting', 'Connecting...', 'Reconnecting...')
  assert.equal(store.phase, 'connecting')
  assert.equal(store.msgbox.text, 'Reconnecting...')

  sink.msgbox('connecting', 'Connecting...', 'Logging in...')
  assert.equal(store.msgboxQueue.length, 0)
  assert.equal(store.msgbox.text, 'Logging in...')
})

test('password prompt and success auto-dismiss', async () => {
  const { store, sink } = setup()
  store.beginConnect('1')

  sink.msgbox('input-password', 'Password Required', '')
  assert.equal(store.phase, 'password')
  store.dismissMsgbox()
  assert.equal(store.phase, 'connecting')

  sink.msgbox('connecting', 'Connecting...', 'Logging in...')
  sink.msgbox('success', 'Successful', 'Connected')
  assert.equal(store.msgbox.type, 'success')
  assert.equal(store.msgboxQueue.length, 0)

  await new Promise((resolve) => setTimeout(resolve, 25))
  assert.equal(store.msgbox, null)
})

test('cursor bitmaps are cleared on connect and close', () => {
  const { store } = setup()
  const previousDocument = globalThis.document
  const previousImageData = globalThis.ImageData
  globalThis.document = {
    createElement: () => ({ width: 0, height: 0, getContext: () => ({ putImageData() {} }), toDataURL: () => 'data:image/png;base64,AA==' }),
  }
  globalThis.ImageData = class {
    constructor(rgba, width, height) {
      this.rgba = rgba
      this.width = width
      this.height = height
    }
  }
  const bitmap = { id: '18446744073709551615', hotx: 0, hoty: 0, width: 1, height: 1, colors: new Uint8Array(4) }
  try {
    clearCursors()
    putCursor(bitmap)
    assert.ok(getCursor(bitmap.id))
    const neighbor = { ...bitmap, id: '18446744073709551614' }
    putCursor(neighbor)
    assert.equal(getCursor(bitmap.id).id, bitmap.id)
    assert.equal(getCursor(neighbor.id).id, neighbor.id)
    store.beginConnect('123456')
    assert.equal(getCursor(bitmap.id), undefined)

    putCursor(bitmap)
    assert.ok(getCursor(bitmap.id))
    store.closeSession()
    assert.equal(getCursor(bitmap.id), undefined)
  } finally {
    clearCursors()
    if (previousDocument === undefined) delete globalThis.document
    else globalThis.document = previousDocument
    if (previousImageData === undefined) delete globalThis.ImageData
    else globalThis.ImageData = previousImageData
  }
})

test('audio mute is a tab preference that survives reconnect and close', () => {
  const { store } = setup()
  assert.equal(store.audioMuted, false)
  store.toggleAudioMute()
  assert.equal(store.audioMuted, true)

  store.beginConnect('123456')
  assert.equal(store.audioMuted, true, 'reconnect must not unmute')
  store.closeSession()
  assert.equal(store.audioMuted, true, 'closing the session must not unmute')

  store.toggleAudioMute()
  assert.equal(store.audioMuted, false)
})

test('boot leaves account state empty without localStorage', () => {
  const { store } = setup()
  store.boot()
  assert.equal(store.hasAccessToken, false)
  assert.equal(store.user, null)
})

test('peer info dismisses connecting notice immediately and preserves display origin', () => {
  const { store, sink } = setup()
  store.beginConnect('1')
  sink.msgbox('connecting', 'Connecting...', 'Logging in...')
  const info = peerInfo()
  info.displays[0].x = -1920
  info.displays[0].y = 120
  sink.emit({ name: 'peer_info', payload: info })
  assert.equal(store.phase, 'session')
  assert.equal(store.msgbox, null)
  assert.equal(store.remoteX, -1920)
  assert.equal(store.remoteY, 120)
  assert.equal(store.cursorPositionKnown, false)
  sink.emit({ name: 'cursor_position', payload: { x: -1800, y: 200 } })
  assert.equal(store.cursorPositionKnown, true)
  sink.emit({ name: 'switch_display', payload: { display: 1, x: 1920, y: -120, width: 1280, height: 720, cursor_embedded: false } })
  assert.equal(store.remoteX, 1920)
  assert.equal(store.remoteY, -120)
  assert.equal(store.cursorPositionKnown, false)
  store.closeSession()
  assert.equal(store.remoteX, 0)
  assert.equal(store.remoteY, 0)
  assert.equal(store.cursorPositionKnown, false)
})


test('local cursor moves retain a position without requiring a peer echo', () => {
  const { store, sink } = setup()
  store.beginConnect('123456')
  store.recordLocalCursorPosition({ x: -1800, y: 200 })
  assert.equal(store.cursorPositionKnown, true)
  assert.equal(store.cursorPositionLocal, true)
  assert.deepEqual({ x: store.cursor.x, y: store.cursor.y }, { x: -1800, y: 200 })
  sink.emit({ name: 'cursor_position', payload: { x: 25, y: 50 } })
  assert.equal(store.cursorPositionLocal, false)
  assert.deepEqual({ x: store.cursor.x, y: store.cursor.y }, { x: 25, y: 50 })
  store.closeSession()
  assert.equal(store.cursorPositionKnown, false)
  assert.equal(store.cursorPositionLocal, false)
})


test('quality statistics and codec capabilities reset with the session', () => {
  const { store, sink } = setup()
  store.beginConnect('123456')
  store.showQualityMonitor = true
  sink.emit({ name: 'available_codecs', payload: ['av1', 'vp9'] })
  const quality = { codec: 'av1', decodedFps: 25, presentedFps: 24, videoKbps: 1200, delayMs: 40, targetKbps: 2000 }
  sink.emit({ name: 'quality_status', payload: quality })
  assert.deepEqual(store.qualityStatus, quality)
  assert.deepEqual(store.availableCodecs, ['av1', 'vp9'])
  store.beginConnect('123456')
  assert.equal(store.qualityStatus, null)
  assert.deepEqual(store.availableCodecs, ['vp9'])
  assert.equal(store.showQualityMonitor, true)
  store.closeSession()
  assert.equal(store.qualityStatus, null)
})

test('supported_encoding events update peer encoding immutably and ignore missing peerInfo', () => {
  const { store, sink } = setup()
  sink.emit({ name: 'supported_encoding', payload: { h264: false, h265: false, vp8: true, av1: true } })
  assert.equal(store.peerInfo, null)

  store.beginConnect('1')
  const info = { ...peerInfo(), encoding: { h264: true, h265: false, vp8: true, av1: true } }
  sink.emit({ name: 'peer_info', payload: info })
  const previous = store.peerInfo
  const encoding = { h264: false, h265: false, vp8: true, av1: true }
  sink.emit({ name: 'supported_encoding', payload: encoding })
  assert.notEqual(store.peerInfo, previous)
  assert.equal(previous.encoding.h264, true)
  assert.deepEqual(store.peerInfo.encoding, encoding)
  assert.equal(store.peerInfo.platform, previous.platform)
  assert.equal(store.peerInfo.displays, previous.displays)
})

test('resolution changes follow peer confirmation, permission and monitor lifecycle', () => {
  const { store } = setup()
  const target = { width: 1280, height: 720 }
  store.beginConnect('1')
  store.setPeerInfo({ ...peerInfo(), version: '1.5.5', resolutions: { resolutions: [target] } })
  assert.equal(store.canChangeResolution, true)
  assert.equal(store.beginResolutionRequest({ width: 800, height: 600 }), false)
  assert.equal(store.beginResolutionRequest(target), true)
  assert.equal(store.remoteWidth, 1920)
  const first = store.resolutionRequest
  store.expireResolutionRequest(first)
  assert.equal(store.resolutionUnconfirmed, true)
  assert.equal(store.beginResolutionRequest(target), true)
  store.expireResolutionRequest(first)
  assert.notEqual(store.resolutionRequest, null)
  store.handleEvent({ name: 'switch_display', payload: { display: 0, ...target } })
  assert.equal(store.remoteWidth, 1280)
  assert.equal(store.resolutionRequest, null)
  assert.equal(store.resolutionUnconfirmed, false)
  store.handleEvent({ name: 'switch_display', payload: { display: 1, width: 1920, height: 1080 } })
  assert.equal(store.canChangeResolution, false)
  store.setPeerInfo({ ...peerInfo(), version: '1.5.5', resolutions: { resolutions: [target] } })
  store.handleEvent({ name: 'permission', payload: { keyboard: false } })
  assert.equal(store.beginResolutionRequest(target), false)
  store.beginConnect('1')
  assert.equal(store.resolutionRequest, null)
  assert.deepEqual(store.resolutionModes, [])
})

test('late confirmation clears timeout and a topology broadcast does not reset the session', () => {
  const { store } = setup()
  const target = { width: 1280, height: 720 }
  const info = peerInfo()
  const second = { ...info.displays[0], name: 'Secondary', x: -1920 }
  store.beginConnect('1')
  store.setPeerInfo({ ...info, current_display: 1, version: '1.5.5', displays: [...info.displays, second],
    resolutions: { resolutions: [target] } })
  store.handleEvent({ name: 'permission', payload: { keyboard: true } })
  store.beginResolutionRequest(target)
  store.expireResolutionRequest(store.resolutionRequest)
  assert.equal(store.resolutionUnconfirmed, true)
  store.handleEvent({ name: 'displays_changed', payload: [...info.displays, { ...second, ...target }] })
  assert.equal(store.currentDisplay, 1)
  assert.equal(store.peerInfo.version, '1.5.5')
  assert.equal(store.permissionsSeen.keyboard, true)
  assert.equal(store.remoteWidth, 1280)
  assert.equal(store.resolutionUnconfirmed, false)
  store.handleEvent({ name: 'displays_changed', payload: info.displays })
  assert.equal(store.currentDisplay, -1)
  assert.equal(store.canChangeResolution, false)
  assert.equal(store.remoteWidth, 0)
  assert.deepEqual(store.resolutionModes, [])
  store.handleEvent({ name: 'switch_display', payload: { display: 0, width: 1920, height: 1080,
    resolutions: { resolutions: [target] }, cursor_embedded: true } })
  assert.equal(store.canChangeResolution, true)
  store.handleEvent({ name: 'displays_changed', payload: info.displays })
  assert.equal(store.cursorEmbedded, true)
})

test('macOS resolution confirmation uses the topology scale, not stale capture dimensions', () => {
  const { store } = setup()
  const target = { width: 1280, height: 720 }
  const info = peerInfo()
  store.beginConnect('1')
  store.setPeerInfo({ ...info, platform: 'Mac OS', version: '1.5.5',
    displays: [{ ...info.displays[0], width: 3840, height: 2160, scale: 2 }],
    resolutions: { resolutions: [target] } })
  assert.deepEqual(store.remoteResolution, { width: 1920, height: 1080 })
  assert.equal(store.beginResolutionRequest(target), true)
  store.handleEvent({ name: 'switch_display', payload: { display: 0, width: 2560, height: 1440 } })
  assert.notEqual(store.resolutionRequest, null)
  store.handleEvent({ name: 'displays_changed', payload: [{ ...info.displays[0], width: 2560, height: 1440, scale: 2 }] })
  assert.deepEqual(store.remoteResolution, target)
  assert.equal(store.resolutionRequest, null)
})

test('local display preference survives reconnect and store recreation without writing peer settings', () => {
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  const map = new Map()
  try {
    Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
      getItem: key => map.get(key) ?? null,
      setItem: (key, value) => map.set(key, value),
    } })
    const { store } = setup()
    assert.equal(store.displayMode, 'fit')
    store.setDisplayMode('actual')
    store.beginConnect('1')
    assert.equal(store.displayMode, 'actual')
    assert.deepEqual(store.settings, {})
    assert.equal(setup().store.displayMode, 'actual')
    store.setDisplayMode('fit')
    assert.equal(setup().store.displayMode, 'fit')
  } finally {
    if (previous) Object.defineProperty(globalThis, 'localStorage', previous)
    else delete globalThis.localStorage
  }
})

test('input waits for the presented generation, even for equal-sized monitors', () => {
  const { store, sink } = setup()
  const info = peerInfo()
  const second = { ...info.displays[0], x: 1920, name: 'Secondary' }
  store.beginConnect('1')
  sink.emit({ name: 'peer_info', payload: { ...info, displays: [...info.displays, second] } })
  const first = store.captureGeneration
  assert.equal(store.canSendDesktopInput, false)
  store.markCapturePresented(first)
  assert.equal(store.canSendDesktopInput, true)
  // Repeated topology reports are routine and must not interrupt input.
  sink.emit({ name: 'displays_changed', payload: [...info.displays, second] })
  assert.equal(store.captureGeneration, first)
  assert.equal(store.canSendDesktopInput, true)
  sink.emit({ name: 'switch_display', payload: { display: 1, ...second } })
  const switched = store.captureGeneration
  assert.notEqual(switched, first)
  assert.equal(store.canSendDesktopInput, false)
  store.markCapturePresented(first)
  assert.equal(store.canSendDesktopInput, false)
  store.markCapturePresented(switched)
  assert.equal(store.canSendDesktopInput, true)
  sink.emit({ name: 'permission', payload: { keyboard: false } })
  assert.equal(store.captureReady, true)
  assert.equal(store.canSendDesktopInput, false)
  sink.emit({ name: 'permission', payload: { keyboard: true } })
  assert.equal(store.canSendDesktopInput, true)
  store.beginConnect('1')
  store.markCapturePresented(switched)
  assert.equal(store.canSendDesktopInput, false)
  sink.emit({ name: 'peer_info', payload: info })
  store.markCapturePresented(switched)
  assert.equal(store.canSendDesktopInput, false)
  store.markCapturePresented(store.captureGeneration)
  assert.equal(store.canSendDesktopInput, true)
})

test('topology changes pause input until a confirmed stream boundary and presented frame', () => {
  const { store, sink } = setup()
  const info = peerInfo()
  store.beginConnect('1')
  sink.emit({ name: 'peer_info', payload: info })
  store.markCapturePresented(store.captureGeneration)
  const moved = { ...info.displays[0], x: -1920 }
  sink.emit({ name: 'displays_changed', payload: [moved] })
  assert.equal(store.captureConfirmed, false)
  store.markCapturePresented(store.captureGeneration)
  assert.equal(store.canSendDesktopInput, false)
  sink.emit({ name: 'switch_display', payload: { display: 0, ...moved } })
  assert.equal(store.captureConfirmed, true)
  assert.equal(store.canSendDesktopInput, false)
  store.markCapturePresented(store.captureGeneration)
  assert.equal(store.canSendDesktopInput, true)
  // A later matching topology snapshot must not re-invalidate this stream.
  sink.emit({ name: 'displays_changed', payload: [moved] })
  assert.equal(store.canSendDesktopInput, true)
  sink.emit({ name: 'displays_changed', payload: [] })
  assert.equal(store.captureConfirmed, false)
  assert.equal(store.canSendDesktopInput, false)
  assert.equal(store.currentDisplay, -1)
  store.closeSession()
  assert.equal(store.captureReady, false)
})

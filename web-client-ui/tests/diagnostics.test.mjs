import test from 'node:test'
import assert from 'node:assert/strict'
import {
  DIAGNOSTICS_PROFILE_SLOT_MS,
  DIAGNOSTICS_SCHEMA,
  DIAGNOSTICS_SESSION_DURATION_MS,
  DIAGNOSTICS_VERSION,
  DiagnosticsRecorder,
  classifyNoticeType,
  diagnosticsFilename,
  sanitizeNotice,
  sanitizePresentationPath,
  sanitizePresentationSurface,
  sanitizeTransportRoute,
} from '../src/session/diagnostics.ts'
import { diagnosticsAnnouncement } from '../src/session/diagnostics-announcements.ts'

function fakeClock() {
  let monotonic = 0
  let wall = Date.UTC(2026, 0, 2, 3, 4, 5)
  return {
    monotonic: () => monotonic,
    wall: () => wall,
    advance(ms) {
      monotonic += ms
      wall += ms
    },
  }
}

function sampleState(overrides = {}) {
  return {
    codec: 'vp9', decodedFps: 30, presentedFps: 29, videoKbps: 1500, delayMs: 18,
    targetKbps: 2000, maxDecodeQueueSize: 3, droppedFrames: 1,
    workerCoalescedFrames: 2, mainCoalescedFrames: 1,
    drawAvgMs: 1.5, drawMaxMs: 3, rafWaitAvgMs: 4, rafWaitMaxMs: 8,
    presentationPath: 'webcodecs:raster', presentationSurface: '2d',
    canvasWidth: 1920, canvasHeight: 1080,
    inputToPresentAvgMs: 12.5, inputToPresentMaxMs: 40, inputToPresentSamples: 4,
    frameGapAvgMs: 16.7, frameGapMaxMs: 33, inputMessagesSent: 6, sendBufferedMaxBytes: 2048,
    imageQuality: 'best', requestedFps: 30, codecPreference: 'auto', displayMode: 'fit',
    remote: { x: 10, y: 20, width: 1920, height: 1080 },
    viewer: { width: 1280, height: 720 },
    captureReady: true, visibilityState: 'visible', focused: true,
    route: { transport: 'direct', local: 'host', remote: 'srflx' },
    secure: true, direct: true, decodePath: 'webcodecs:vp9', msgbox: null,
    ...overrides,
  }
}

function setup({ transport = async () => null, original = 'best', downloadImpl } = {}) {
  const clock = fakeClock()
  const state = {
    environment: {
      userAgent: 'UA', platform: 'Win32', language: 'en-US', timezone: 'UTC',
      viewport: { width: 1280, height: 720 }, screen: { width: 1920, height: 1080 },
      devicePixelRatio: 1, secureContext: true, hardwareConcurrency: 8,
      deviceMemory: 8, webCodecsAvailable: true,
    },
    session: {
      peer: { version: '1.5.5', platform: 'Windows', encoding: { h264: true, h265: false, vp8: true, av1: true, i444: null } },
      connection: { secure: true, direct: true, route: { transport: 'direct', local: 'host', remote: 'srflx' } },
      decodePath: 'webcodecs:vp9', imageQuality: 'best', codecPreference: 'auto',
      displayMode: 'fit', remote: { x: 10, y: 20, width: 1920, height: 1080 },
      viewer: { width: 1280, height: 720 }, availableCodecs: ['vp9', 'av1'],
    },
    sample: sampleState(),
  }
  const downloads = []
  const profileCalls = []
  let currentTransport = transport
  let transportCalls = 0
  const recorder = new DiagnosticsRecorder({
    clock,
    capture: {
      environment: () => state.environment,
      session: () => state.session,
      sample: () => state.sample,
    },
    transportStats: () => {
      transportCalls++
      return currentTransport()
    },
    download: (report, filename) => {
      if (downloadImpl) downloadImpl(report, filename)
      else downloads.push({ report, filename })
    },
    profiles: {
      current: () => original,
      set: (profile) => {
        profileCalls.push(profile)
        state.sample.imageQuality = profile
      },
    },
  })
  return {
    recorder, clock, state, downloads, profileCalls,
    transportCalls: () => transportCalls,
    setTransport(fn) { currentTransport = fn },
  }
}

test('recorder collects second samples and events, sanitizes the schema, then auto-downloads', async () => {
  const { recorder, clock, state, downloads, profileCalls } = setup()
  // Runtime extras on a capture object must not leak into the report.
  state.sample = { ...state.sample, password: 'secret-password', username: 'operator', hostname: 'fixture', ip: '203.0.113.9' }
  await recorder.start('session')
  assert.equal(recorder.isActive, true)
  assert.equal(recorder.currentMode, 'session')
  assert.equal(recorder.remainingMs(), DIAGNOSTICS_SESSION_DURATION_MS)
  assert.equal(downloads.length, 0)

  clock.advance(1000)
  state.sample = sampleState({
    imageQuality: 'low', route: { transport: 'relay' }, secure: true, direct: false,
    decodePath: 'ogv-vp9', visibilityState: 'hidden', focused: false,
    msgbox: { type: 'error', title: 'Notice', text: 'changed' },
  })
  await recorder.poll()
  assert.equal(recorder.remainingMs(), DIAGNOSTICS_SESSION_DURATION_MS - 1000)
  for (let second = 2; second <= 59; second++) {
    clock.advance(1000)
    await recorder.poll()
  }
  assert.equal(recorder.isActive, true)
  clock.advance(1000)
  await recorder.poll()
  assert.equal(recorder.isActive, false)
  assert.equal(downloads.length, 1)

  const { report, filename } = downloads[0]
  assert.equal(report.schema, DIAGNOSTICS_SCHEMA)
  assert.equal(report.version, DIAGNOSTICS_VERSION)
  assert.equal(report.mode, 'session')
  assert.equal(report.stopReason, 'completed')
  assert.equal(report.durationMs, 60000)
  assert.equal(report.startedAt, '2026-01-02T03:04:05.000Z')
  assert.equal(report.endedAt, '2026-01-02T03:05:05.000Z')
  assert.deepEqual(report.environment, state.environment)
  assert.deepEqual(report.session, state.session)
  assert.equal(filename, diagnosticsFilename(report))
  assert.match(filename, /^deskforge-diagnostics-session-.*\.json$/)
  assert.equal(report.samples.length, 60)
  assert.equal(report.samples[0].tMs, 0)
  assert.equal(report.samples.at(-1).tMs, 59000)

  const first = report.samples[0]
  assert.deepEqual({
    codec: first.codec, decodedFps: first.decodedFps, presentedFps: first.presentedFps,
    videoKbps: first.videoKbps, delayMs: first.delayMs, targetKbps: first.targetKbps,
    maxDecodeQueueSize: first.maxDecodeQueueSize, droppedFrames: first.droppedFrames,
    workerCoalescedFrames: first.workerCoalescedFrames, mainCoalescedFrames: first.mainCoalescedFrames,
    drawAvgMs: first.drawAvgMs, drawMaxMs: first.drawMaxMs,
    rafWaitAvgMs: first.rafWaitAvgMs, rafWaitMaxMs: first.rafWaitMaxMs,
    presentationPath: first.presentationPath, presentationSurface: first.presentationSurface,
    canvasWidth: first.canvasWidth, canvasHeight: first.canvasHeight,
    inputToPresentAvgMs: first.inputToPresentAvgMs, inputToPresentMaxMs: first.inputToPresentMaxMs,
    inputToPresentSamples: first.inputToPresentSamples, frameGapAvgMs: first.frameGapAvgMs,
    frameGapMaxMs: first.frameGapMaxMs, inputMessagesSent: first.inputMessagesSent,
    sendBufferedMaxBytes: first.sendBufferedMaxBytes,
    imageQuality: first.imageQuality, requestedFps: first.requestedFps, codecPreference: first.codecPreference,
    displayMode: first.displayMode,
  }, {
    codec: 'vp9', decodedFps: 30, presentedFps: 29, videoKbps: 1500, delayMs: 18,
    targetKbps: 2000, maxDecodeQueueSize: 3, droppedFrames: 1,
    workerCoalescedFrames: 2, mainCoalescedFrames: 1,
    drawAvgMs: 1.5, drawMaxMs: 3, rafWaitAvgMs: 4, rafWaitMaxMs: 8,
    presentationPath: 'webcodecs:raster', presentationSurface: '2d',
    canvasWidth: 1920, canvasHeight: 1080,
    inputToPresentAvgMs: 12.5, inputToPresentMaxMs: 40, inputToPresentSamples: 4,
    frameGapAvgMs: 16.7, frameGapMaxMs: 33, inputMessagesSent: 6, sendBufferedMaxBytes: 2048,
    imageQuality: 'best', requestedFps: 30, codecPreference: 'auto', displayMode: 'fit',
  })
  assert.deepEqual(first.remote, { x: 10, y: 20, width: 1920, height: 1080 })
  assert.deepEqual(first.viewer, { width: 1280, height: 720 })
  assert.equal(first.captureReady, true)
  assert.equal(first.visibilityState, 'visible')
  assert.equal(first.focused, true)
  assert.deepEqual(first.route, { transport: 'direct', local: 'host', remote: 'srflx' })
  assert.equal(first.secure, true)
  assert.equal(first.direct, true)
  assert.equal(first.decodePath, 'webcodecs:vp9')
  assert.equal(first.msgbox, null)
  assert.equal(first.transportStats, null)

  const changed = report.samples[1]
  assert.equal(changed.imageQuality, 'low')
  assert.equal(changed.decodePath, 'ogv-vp9')
  assert.equal(changed.visibilityState, 'hidden')
  assert.deepEqual(changed.route, { transport: 'relay' })
  assert.deepEqual(report.events.map(event => event.type), [
    'start', 'route-change', 'decode-path-change', 'profile-change', 'visibility-change', 'msgbox-change', 'stop',
  ])
  assert.deepEqual(changed.msgbox, { type: 'error' })
  assert.deepEqual(profileCalls, [])
  const serialized = JSON.stringify(report)
  for (const forbidden of [
    'password', 'username', 'hostname', '"ip"', 'secret-password', 'operator', 'fixture',
    '203.0.113.9', 'Notice', 'changed',
  ]) {
    assert.equal(serialized.includes(forbidden), false, forbidden)
  }
})

test('presentation diagnostics export only bounded enums and finite values without runtime extras', async () => {
  const { recorder, state, downloads } = setup()
  state.sample = sampleState({
    workerCoalescedFrames: 2,
    mainCoalescedFrames: undefined,
    drawAvgMs: -1,
    drawMaxMs: Number.NaN,
    rafWaitAvgMs: Number.POSITIVE_INFINITY,
    rafWaitMaxMs: 4,
    presentationPath: 'peer-controlled:raster',
    presentationSurface: 'offscreen',
    canvasWidth: 1920.5,
    canvasHeight: 1080,
    inputToPresentAvgMs: -1,
    inputToPresentMaxMs: Number.NaN,
    inputToPresentSamples: 1.5,
    frameGapAvgMs: Number.POSITIVE_INFINITY,
    frameGapMaxMs: 12,
    inputMessagesSent: -3,
    sendBufferedMaxBytes: Number.NaN,
    requestedFps: 30.5,
    password: 'secret-password',
    extraRuntimeField: 'must-not-leak',
  })
  await recorder.start('session')
  const report = recorder.stop('stopped')
  const sample = report.samples[0]
  assert.equal(sample.workerCoalescedFrames, 2)
  assert.equal(sample.mainCoalescedFrames, null)
  assert.equal(sample.drawAvgMs, null)
  assert.equal(sample.drawMaxMs, null)
  assert.equal(sample.rafWaitAvgMs, null)
  assert.equal(sample.rafWaitMaxMs, 4)
  assert.equal(sample.presentationPath, null)
  assert.equal(sample.presentationSurface, null)
  assert.equal(sample.canvasWidth, null)
  assert.equal(sample.canvasHeight, 1080)
  assert.equal(sample.inputToPresentAvgMs, null)
  assert.equal(sample.inputToPresentMaxMs, null)
  assert.equal(sample.inputToPresentSamples, null)
  assert.equal(sample.frameGapAvgMs, null)
  assert.equal(sample.frameGapMaxMs, 12)
  assert.equal(sample.inputMessagesSent, null)
  assert.equal(sample.sendBufferedMaxBytes, null)
  assert.equal(sample.requestedFps, null)
  assert.equal(sanitizePresentationPath('webcodecs:yuv'), 'webcodecs:yuv')
  assert.equal(sanitizePresentationPath('webcodecs:external'), null)
  assert.equal(sanitizePresentationPath(7), null)
  assert.equal(sanitizePresentationSurface('2d'), '2d')
  assert.equal(sanitizePresentationSurface('webgl'), 'webgl')
  assert.equal(sanitizePresentationSurface('offscreen'), null)
  const raw = JSON.stringify(downloads[0].report)
  for (const forbidden of ['secret-password', 'must-not-leak', 'peer-controlled', 'offscreen']) {
    assert.equal(raw.includes(forbidden), false, forbidden)
  }
})

test('requested FPS exports only a positive finite integer', async () => {
  const { recorder, state } = setup()
  for (const [value, expected] of [
    [30, 30], [15, 15], [0, null], [-5, null], [30.5, null], [Number.NaN, null], [undefined, null],
  ]) {
    state.sample = sampleState({ requestedFps: value })
    await recorder.start('session')
    const report = recorder.stop('stopped')
    assert.equal(report.samples[0].requestedFps, expected, String(value))
  }
})

test('notice data exports only a bounded type classification', () => {
  assert.deepEqual(sanitizeNotice(null), null)
  assert.deepEqual(
    sanitizeNotice({
      type: 'error',
      title: 'Zq 203.0.113.9',
      text: '2001:db8::1 fe80::1 ::1 free-form',
    }),
    { type: 'error' },
  )
  for (const type of ['input-password', 're-input-password', 'connecting', 'success']) {
    assert.deepEqual(sanitizeNotice({ type }), { type })
  }
  assert.deepEqual(sanitizeNotice({ type: 'peer-supplied-text' }), { type: 'other' })
  assert.equal(classifyNoticeType(undefined), 'other')
})

test('manual profile changes emit observed events without duplicates', async () => {
  const { recorder, clock, state, downloads } = setup()
  await recorder.start('session')
  clock.advance(1000)
  state.sample = sampleState({ imageQuality: 'smooth' })
  await recorder.poll()
  clock.advance(1000)
  await recorder.poll()
  clock.advance(1000)
  state.sample = sampleState({ imageQuality: 'best' })
  await recorder.poll()
  const report = recorder.stop('stopped')
  assert.deepEqual(
    report.events.filter(event => event.type === 'profile-change').map(event => [event.tMs, event.profile]),
    [[1000, 'smooth'], [3000, 'best']],
  )
  assert.equal(downloads.length, 1)
})

test('diagnostics announcements cover lifecycle/profile changes but not countdown ticks', () => {
  const idle = { active: false, mode: null, profile: null }
  const session = { active: true, mode: 'session', profile: null, remainingMs: 60000 }
  assert.equal(diagnosticsAnnouncement(idle, session), 'session-started')
  assert.equal(diagnosticsAnnouncement(session, { ...session, remainingMs: 59000 }), null)
  const sweep = { active: true, mode: 'profile-sweep', profile: 'low', remainingMs: 80000 }
  assert.equal(diagnosticsAnnouncement(idle, sweep), 'profiles-started')
  assert.equal(diagnosticsAnnouncement(sweep, { ...sweep, remainingMs: 79999 }), null)
  assert.equal(diagnosticsAnnouncement(sweep, { ...sweep, profile: 'balanced', remainingMs: 60000 }), 'profile-changed')
  assert.equal(
    diagnosticsAnnouncement(sweep, { ...sweep, active: false, mode: null, profile: null, remainingMs: 0 }),
    'stopped',
  )
})

test('jittered one-second polls stay on the elapsed grid without skipped or duplicate samples', async () => {
  const { recorder, clock, downloads } = setup()
  await recorder.start('session')
  let previous = 0
  const pollTimes = []
  for (let second = 1; second < 60; second++) {
    const at = second * 1000 + (second % 2 === 1 ? 5 : 0)
    clock.advance(at - previous)
    previous = at
    pollTimes.push(at)
    await recorder.poll()
  }
  assert.equal(recorder.isActive, true)
  clock.advance(60000 - previous)
  await recorder.poll()
  assert.equal(recorder.isActive, false)
  assert.equal(downloads.length, 1)
  const { report } = downloads[0]
  assert.equal(report.stopReason, 'completed')
  assert.equal(report.durationMs, 60000)
  assert.equal(report.samples.length, 60)
  assert.deepEqual(report.samples.map(sample => sample.tMs), [0, ...pollTimes])
  assert.deepEqual(report.samples.map(sample => Math.floor(sample.tMs / 1000)),
    Array.from({ length: 60 }, (_, second) => second))
})

test('pending transport stats do not serialize samples or stop and late results are discarded', async () => {
  const { recorder, clock, downloads, transportCalls, setTransport } = setup()
  let resolveFirst
  setTransport(() => new Promise(resolve => { resolveFirst = resolve }))
  await recorder.start('session')
  assert.equal(recorder.isActive, true)
  assert.equal(transportCalls(), 1)
  clock.advance(1000)
  await recorder.poll()
  assert.equal(transportCalls(), 1, 'a pending stats request is not duplicated')
  const partial = recorder.stop('stopped')
  assert.equal(partial.stopReason, 'stopped')
  assert.equal(partial.samples.length, 2, 'initial and poll samples are captured while stats are pending')
  assert.equal(partial.samples[0].transportStats, null)
  assert.equal(partial.samples[1].transportStats, null)
  assert.equal(downloads.length, 1)
  resolveFirst(null)
  await Promise.resolve()
  assert.equal(downloads[0].report.samples[0].transportStats, null)

  let resolveSecond
  setTransport(() => new Promise(resolve => { resolveSecond = resolve }))
  await recorder.start('session')
  assert.equal(transportCalls(), 2)
  const secondPartial = recorder.stop('session-ended')
  assert.equal(secondPartial.stopReason, 'session-ended')
  assert.equal(secondPartial.samples.length, 1)
  assert.equal(downloads.length, 2)
  resolveSecond(null)
  await Promise.resolve()
  assert.equal(downloads[1].report.samples[0].transportStats, null)
  assert.equal(recorder.isActive, false)
})

test('stale transport stats cannot attach to an old report or clear a newer run guard', async () => {
  const { recorder, clock, downloads, transportCalls, setTransport } = setup()
  const pending = []
  setTransport(() => new Promise(resolve => pending.push(resolve)))
  await recorder.start('session')
  const first = recorder.stop('stopped')
  await recorder.start('session')
  assert.equal(transportCalls(), 2)
  pending[0]({
    candidatePair: null,
    transport: null,
    dataChannel: { messagesSent: 9, messagesReceived: 8, bytesSent: 7, bytesReceived: 6 },
  })
  await Promise.resolve()
  assert.equal(first.samples[0].transportStats, null)
  assert.equal(downloads[0].report.samples[0].transportStats, null)
  clock.advance(1000)
  await recorder.poll()
  assert.equal(transportCalls(), 2, 'stale resolution does not clear the new run in-flight guard')
  const second = recorder.stop('stopped')
  assert.equal(second.samples.length, 2)
  assert.equal(second.samples[1].transportStats, null)
})

test('manual stop downloads once and the last report stays downloadable', async () => {
  const { recorder, clock, state, downloads } = setup()
  await recorder.start('session')
  assert.equal(recorder.hasLastReport, false)
  assert.equal(recorder.downloadLast(), false)
  clock.advance(1500)
  state.sample = sampleState({ codec: 'av1', imageQuality: 'smooth' })
  await recorder.poll()
  const report = recorder.stop('stopped')
  assert.equal(report.stopReason, 'stopped')
  assert.equal(report.durationMs, 1500)
  assert.equal(report.endedAt, '2026-01-02T03:04:06.500Z')
  assert.equal(report.samples.length, 2)
  assert.equal(downloads.length, 1)
  assert.equal(recorder.stop('stopped'), null)
  assert.equal(downloads.length, 1)
  assert.equal(recorder.hasLastReport, true)
  assert.equal(recorder.downloadLast(), true)
  assert.equal(downloads.length, 2)
  assert.equal(downloads[1].report, report)
  assert.equal(downloads[1].filename, downloads[0].filename)
})

test('transport stats are sampled when available and null when unavailable or failing', async () => {
  const { recorder, downloads, setTransport } = setup()
  setTransport(async () => { throw new Error('closed') })
  await recorder.start('session')
  await Promise.resolve()
  assert.equal(recorder.stop('stopped').samples[0].transportStats, null)
  setTransport(async () => null)
  await recorder.start('session')
  await Promise.resolve()
  assert.equal(recorder.stop('stopped').samples[0].transportStats, null)
  const stats = {
    candidatePair: { rttMs: 12, availableOutgoingBitrateBps: 1000, localCandidateType: 'host', remoteCandidateType: 'srflx' },
    transport: null,
    dataChannel: null,
  }
  setTransport(async () => stats)
  await recorder.start('session')
  await Promise.resolve()
  assert.deepEqual(recorder.stop('stopped').samples[0].transportStats, stats)
  assert.equal(downloads.length, 3)
})

test('slow transport stats attach only to their requesting sample and allow a later request', async () => {
  const { recorder, clock, state, downloads, transportCalls, setTransport } = setup()
  const pending = []
  setTransport(() => new Promise(resolve => pending.push(resolve)))
  await recorder.start('session')
  assert.equal(transportCalls(), 1)
  clock.advance(1000)
  state.sample = sampleState({ codec: 'av1' })
  await recorder.poll()
  clock.advance(1000)
  state.sample = sampleState({ codec: 'h264' })
  await recorder.poll()
  assert.equal(transportCalls(), 1, 'one in-flight stats request')
  const stats = {
    candidatePair: { rttMs: 5, availableOutgoingBitrateBps: null, localCandidateType: 'host', remoteCandidateType: 'host' },
    transport: null,
    dataChannel: null,
  }
  pending[0](stats)
  await Promise.resolve()
  clock.advance(1000)
  await recorder.poll()
  assert.equal(transportCalls(), 2, 'a settled request allows the next sample to request stats')
  const report = recorder.stop('stopped')
  assert.equal(report.samples.length, 4)
  assert.deepEqual(report.samples[0].transportStats, stats)
  assert.equal(report.samples[1].transportStats, null)
  assert.equal(report.samples[2].transportStats, null)
  assert.equal(report.samples[1].codec, 'av1')
  assert.equal(report.samples[2].codec, 'h264')
  assert.equal(downloads.length, 1)
})

test('profile sweep cycles every 20 s and restores the original profile on completion', async () => {
  const { recorder, clock, state, downloads, profileCalls } = setup({ original: 'smooth' })
  await recorder.start('profile-sweep')
  assert.deepEqual(profileCalls, ['low'])
  assert.equal(state.sample.imageQuality, 'low')
  assert.equal(recorder.currentProfile, 'low')
  assert.equal(recorder.remainingMs(), 4 * DIAGNOSTICS_PROFILE_SLOT_MS)
  for (const [at, profile] of [[20000, 'balanced'], [40000, 'smooth'], [60000, 'best']]) {
    clock.advance(at - clock.monotonic())
    await recorder.poll()
    assert.equal(profileCalls.at(-1), profile)
    assert.equal(recorder.currentProfile, profile)
  }
  clock.advance(20000)
  await recorder.poll()
  assert.equal(recorder.isActive, false)
  assert.deepEqual(profileCalls, ['low', 'balanced', 'smooth', 'best', 'smooth'])
  assert.equal(downloads.length, 1)
  const { report } = downloads[0]
  assert.equal(report.mode, 'profile-sweep')
  assert.equal(report.stopReason, 'completed')
  assert.equal(report.durationMs, 80000)
  assert.deepEqual(
    report.events.filter(event => event.type === 'profile-change' || event.type === 'profile-restore')
      .map(event => [event.type, event.profile]),
    [
      ['profile-change', 'low'], ['profile-change', 'balanced'],
      ['profile-change', 'smooth'], ['profile-change', 'best'],
      ['profile-restore', 'smooth'],
    ],
  )
  assert.equal(report.samples[0].imageQuality, 'low')
  assert.equal(report.samples.find(sample => sample.tMs === 20000).imageQuality, 'balanced')
})

test('early profile stop restores the original and session leave downloads a partial report', async () => {
  const { recorder, clock, state, downloads, profileCalls } = setup({ original: 'best' })
  await recorder.start('profile-sweep')
  assert.deepEqual(profileCalls, ['low'])
  clock.advance(25000)
  await recorder.poll()
  assert.equal(recorder.currentProfile, 'balanced')
  const report = recorder.stop('stopped')
  assert.equal(report.stopReason, 'stopped')
  assert.equal(report.durationMs, 25000)
  assert.deepEqual(profileCalls, ['low', 'balanced', 'best'])
  assert.equal(state.sample.imageQuality, 'best')
  assert.equal(downloads.length, 1)
  assert.equal(report.events.at(-2).type, 'profile-restore')
  assert.equal(report.events.at(-2).profile, 'best')

  const before = downloads.length
  await recorder.start('session')
  clock.advance(1500)
  await recorder.poll()
  const partial = recorder.stop('session-ended')
  assert.equal(partial.stopReason, 'session-ended')
  assert.equal(partial.durationMs, 1500)
  assert.equal(partial.samples.length, 2)
  assert.equal(downloads.length, before + 1)
  assert.equal(recorder.stop('session-ended'), null)
  assert.equal(downloads.length, before + 1)
})

test('profile sweep restores the effective balanced default live when no profile was stored', async () => {
  const { recorder, clock, downloads, profileCalls } = setup({ original: null })
  await recorder.start('profile-sweep')
  assert.deepEqual(profileCalls, ['low'])
  clock.advance(500)
  const report = recorder.stop('stopped')
  assert.equal(report.stopReason, 'stopped')
  assert.deepEqual(profileCalls, ['low', 'balanced'])
  assert.equal(report.events.at(-2).type, 'profile-restore')
  assert.equal(report.events.at(-2).profile, 'balanced')
  assert.equal(downloads.length, 1)
})

test('never-settling transport stats still advance profiles, capture samples and complete', async () => {
  for (const [mode, duration, expectedSamples] of [
    ['session', DIAGNOSTICS_SESSION_DURATION_MS, 60],
    ['profile-sweep', 4 * DIAGNOSTICS_PROFILE_SLOT_MS, 80],
  ]) {
    const { recorder, clock, downloads, profileCalls, setTransport, transportCalls } = setup({ original: 'best' })
    setTransport(() => new Promise(() => {}))
    await recorder.start(mode)
    assert.equal(transportCalls(), 1)
    assert.equal(recorder.isActive, true)
    for (let second = 1; second < duration / 1000; second++) {
      clock.advance(1000)
      await recorder.poll()
    }
    assert.equal(recorder.isActive, true)
    clock.advance(1000)
    await recorder.poll()
    assert.equal(recorder.isActive, false)
    assert.equal(downloads.length, 1)
    const report = downloads[0].report
    assert.equal(report.stopReason, 'completed')
    assert.equal(report.durationMs, duration)
    assert.equal(report.samples.length, expectedSamples)
    assert.equal(report.samples[0].tMs, 0)
    assert.equal(report.samples.at(-1).tMs, duration - 1000)
    assert.equal(transportCalls(), 1, 'one pending request for the whole run')
    assert.equal(report.samples.every(sample => sample.transportStats === null), true)
    assert.equal(recorder.stop('stopped'), null)
    if (mode === 'profile-sweep') {
      assert.deepEqual(profileCalls, ['low', 'balanced', 'smooth', 'best', 'best'])
      assert.equal(report.samples.find(sample => sample.tMs === 20000).imageQuality, 'balanced')
      assert.equal(report.samples.find(sample => sample.tMs === 40000).imageQuality, 'smooth')
      assert.equal(report.samples.find(sample => sample.tMs === 60000).imageQuality, 'best')
      assert.deepEqual(
        report.events.filter(event => event.type === 'profile-change' || event.type === 'profile-restore')
          .map(event => [event.type, event.profile]),
        [
          ['profile-change', 'low'], ['profile-change', 'balanced'],
          ['profile-change', 'smooth'], ['profile-change', 'best'],
          ['profile-restore', 'best'],
        ],
      )
    } else {
      assert.deepEqual(profileCalls, [])
    }
  }
})

test('download failures are non-fatal and keep the cached report downloadable', async (t) => {
  const warnings = []
  t.mock.method(console, 'warn', (...args) => warnings.push(args))
  let fail = true
  const downloaded = []
  const { recorder, downloads } = setup({
    downloadImpl: (report, filename) => {
      if (fail) throw new Error('download blocked')
      downloaded.push({ report, filename })
    },
  })
  await recorder.start('session')
  const report = recorder.stop('stopped')
  assert.equal(report.stopReason, 'stopped')
  assert.equal(recorder.hasLastReport, true)
  assert.equal(downloads.length, 0)
  assert.ok(warnings.length > 0)
  fail = false
  assert.equal(recorder.downloadLast(), true)
  assert.equal(downloaded.length, 1)
  assert.equal(downloaded[0].report, report)
  fail = true
  assert.equal(recorder.downloadLast(), false)
  assert.equal(recorder.hasLastReport, true)
})

test('deferred transport stats cannot reorder visibility events behind an older sample', async () => {
  const { recorder, clock, state, downloads, setTransport } = setup()
  await recorder.start('session')
  let resolveStats
  setTransport(() => new Promise(resolve => { resolveStats = resolve }))
  clock.advance(1000)
  state.sample = sampleState({ visibilityState: 'visible', focused: true })
  const pendingPoll = recorder.poll()
  clock.advance(250)
  state.sample = sampleState({ visibilityState: 'hidden', focused: false })
  recorder.notifyVisibilityChange()
  resolveStats(null)
  await pendingPoll
  setTransport(async () => null)
  clock.advance(750)
  await recorder.poll()
  const report = recorder.stop('stopped')
  assert.deepEqual(
    report.events.filter(event => event.type === 'visibility-change')
      .map(event => [event.tMs, event.visibilityState, event.focused]),
    [[1250, 'hidden', false]],
  )
  const times = report.events.map(event => event.tMs)
  assert.deepEqual(times, [...times].sort((a, b) => a - b))
  assert.equal(report.samples[1].visibilityState, 'visible')
  assert.equal(report.samples.at(-1).visibilityState, 'hidden')
  assert.equal(downloads.length, 1)
})

test('visibility changes recorded between samples are not duplicated and routes stay sanitized', async () => {
  const { recorder, clock, state, downloads } = setup()
  assert.deepEqual(
    sanitizeTransportRoute({ transport: 'relay', local: 'host', remote: 'bogus', address: '1.2.3.4' }),
    { transport: 'relay', local: 'host', remote: 'unknown' },
  )
  await recorder.start('session')
  clock.advance(250)
  state.sample = sampleState({ visibilityState: 'hidden', focused: false })
  recorder.notifyVisibilityChange()
  clock.advance(750)
  await recorder.poll()
  const report = recorder.stop('session-ended')
  assert.equal(report.samples[1].visibilityState, 'hidden')
  assert.deepEqual(
    report.events.filter(event => event.type === 'visibility-change')
      .map(event => [event.tMs, event.visibilityState, event.focused]),
    [[250, 'hidden', false]],
  )
  assert.equal(downloads.length, 1)
})

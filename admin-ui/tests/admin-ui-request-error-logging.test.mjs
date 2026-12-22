// Run with: bun test --isolate tests/*.test.mjs
// Issue #96 regression guard: a failing admin-ui HTTP request must never print
// the raw request error.
//
// A raw request error can carry `error.config`, and the admin client attaches
// the session token to EVERY request as the `api-token` header. `config.data`
// carries the request body. Printing the object therefore prints the API token
// and the request body into devtools and into any console screenshot taken for
// support.
//
// The same holds for a JSON.parse failure: the V8 SyntaxError message quotes an
// excerpt of the offending input, so a preset's custom_json (which can hold
// permanent_password/key) must never reach the console through a message either.
//
// These tests drive the REAL implementations. Every audited module is read from
// source, the relevant slice is extracted by string boundaries, evaluated in a
// node:vm context with a stubbed console, and then called with an admin error
// whose request internals carry a canary token and a canary body. Nothing here
// re-implements the production code path: if a site starts logging the raw
// object again, the runtime assertions below fail.
//
// The same pattern (read the SFC, extract a slice by string boundaries, run it
// in a node:vm context with a stubbed console) is used by
// tests/custom-client-validation.test.mjs.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'
import { ref, reactive, toRefs, nextTick } from 'vue'
import { preparePresetDraft } from '../src/views/custom-client/builderDraft.ts'
import { FIELD_TAB } from '../src/views/custom-client/builderTabs.ts'

// Canary secrets. These values appear nowhere else in the repository: if one of
// them shows up in a console log, a raw error object reached the console.
const LEAK_TOKEN = 'LEAK_CANARY_API_TOKEN_96'
const LEAK_BODY = 'LEAK_CANARY_BODY_96'
// The bounded diagnostic must still carry the useful part of the failure.
const BOUNDED_MESSAGE = 'Request failed with status code 500'

const readSource = (relative) => readFileSync(new URL(relative, import.meta.url), 'utf8')

// Slice a source file between two literal boundaries, the way the existing
// custom-client test does. The end marker is exclusive.
const between = (source, start, end) => {
  assert.ok(source.includes(start) && source.includes(end), `missing source boundary: ${start}`)
  return source.slice(source.indexOf(start), source.indexOf(end, source.indexOf(start)))
}

// Mirrors src/api/client.ts isAdminApiError. The vm slices below can only see
// globals, and client.ts itself cannot be imported here (it reads
// import.meta.env and the pinia stores at module load).
const isAdminApiError = error =>
  typeof error === 'object' && error !== null && error.isAdminApiError === true

// The admin HTTP layer's rejection shape, retaining under `config` the request
// internals the raw-error guard is about: the submitted body and the api-token
// header. A site that logs the raw object would print both canaries.
const adminErrorWithSecrets = () => Object.assign(
  new Error(BOUNDED_MESSAGE),
  {
    isAdminApiError: true,
    code: 'ERR_BAD_RESPONSE',
    response: { status: 500, data: { code: 101, message: 'OperationFailed', data: null } },
    config: { data: LEAK_BODY, headers: { 'api-token': LEAK_TOKEN } },
  },
)

// Capture every console channel so a site that logs through warn/error/info
// is covered by the same assertions.
const makeConsole = () => {
  const calls = []
  const record = (method) => (...args) => { calls.push({ method, args }) }
  return {
    calls,
    console: {
      error: record('error'),
      warn: record('warn'),
      log: record('log'),
      info: record('info'),
      debug: record('debug'),
    },
  }
}

// Render a logged value the way a browser console actually displays it.
//
// This must NOT be plain JSON.stringify: a real Error's `message` and `stack`
// are non-enumerable, so JSON.stringify(error) yields "{}" and would hide the
// exact leak this file guards (the V8 JSON.parse message quotes an excerpt of
// the offending input). A browser console renders the error's message and
// stack, so this renderer does the same for Error-like values.
const renderLoggedValue = (value) => {
  if (typeof value === 'string') return value
  if (value instanceof Error) {
    return `${value.name}: ${value.message}${value.stack ? `\n${value.stack}` : ''}`
  }
  try { return JSON.stringify(value) } catch { return String(value) }
}

const serializedLogs = (calls) => calls
  .map(({ args }) => args.map(renderLoggedValue).join(' '))
  .join('\n')

// Half 1 of the contract: the raw config/headers/body must not be present in
// what was logged, and no raw error object may be handed to the console.
const assertNoRequestSecretsLogged = (calls, label) => {
  const rendered = serializedLogs(calls)
  assert.equal(rendered.includes(LEAK_TOKEN), false,
    `${label}: the api-token must never be logged, got: ${rendered}`)
  assert.equal(rendered.includes(LEAK_BODY), false,
    `${label}: the request body must never be logged, got: ${rendered}`)
  for (const { method, args } of calls) {
    for (const arg of args) {
      assert.equal(typeof arg, 'string',
        `${label}: console.${method} must not receive a raw error object`)
    }
  }
}

// Half 2 of the contract: a bounded diagnostic is still logged, and it carries
// the failure's message so the log stays useful.
const assertBoundedDiagnosticLogged = (calls, label) => {
  assert.ok(calls.length > 0, `${label}: a bounded diagnostic must still be logged`)
  const rendered = serializedLogs(calls)
  assert.ok(rendered.includes(BOUNDED_MESSAGE),
    `${label}: the bounded diagnostic must carry the error message, got: ${rendered}`)
}

// Supplementary source check: inside an audited function, no console call may
// receive the caught error identifier in a form that can carry request
// internals. This is a belt-and-braces guard on top of the runtime assertions
// above, not a replacement for them.
//
// Flagged (leaks):
//   console.error(e)                 — the raw object
//   console.error('m', e)            — the raw object alongside a message
//   console.error('m', e, more)      — the raw object as a NON-final argument
//   console.error(`m ${e}`)          — template interpolation
//   console.error('m', e?.config)    — a property of the raw object
//
// NOT flagged (bounded by construction):
//   console.error('m', e?.message)   — the error's own message
//   console.error('m', e.message)
//   console.error('m', e?.name)      — a class-level identifier
//   console.error('m', e?.name || 'Error')
//
// The argument list is extracted by counting parentheses, so a message argument
// that itself contains parentheses does not truncate the scan.
const CONSOLE_CALL = /console\.\w+\(/g

// Split a call's argument list on top-level commas (commas nested in
// parentheses, brackets, braces, or strings do not separate arguments).
const splitArguments = (argumentText) => {
  const args = []
  let depth = 0
  let quote = null
  let current = ''
  for (let i = 0; i < argumentText.length; i++) {
    const ch = argumentText[i]
    const prev = argumentText[i - 1]
    if (quote) {
      current += ch
      if (ch === quote && prev !== '\\') quote = null
      continue
    }
    if (ch === '"' || ch === "'" || ch === '`') { quote = ch; current += ch; continue }
    if (ch === '(' || ch === '[' || ch === '{') { depth++; current += ch; continue }
    if (ch === ')' || ch === ']' || ch === '}') { depth--; current += ch; continue }
    if (ch === ',' && depth === 0) { args.push(current); current = ''; continue }
    current += ch
  }
  if (current.trim() !== '') args.push(current)
  return args.map(arg => arg.trim())
}

// Find the argument list of every console.<method>(...) call in the source.
const consoleCallArguments = (source) => {
  const calls = []
  let match
  CONSOLE_CALL.lastIndex = 0
  while ((match = CONSOLE_CALL.exec(source)) !== null) {
    let depth = 1
    let i = match.index + match[0].length
    let quote = null
    for (; i < source.length && depth > 0; i++) {
      const ch = source[i]
      const prev = source[i - 1]
      if (quote) {
        if (ch === quote && prev !== '\\') quote = null
        continue
      }
      if (ch === '"' || ch === "'" || ch === '`') { quote = ch; continue }
      if (ch === '(') depth++
      else if (ch === ')') depth--
    }
    if (depth === 0) {
      calls.push({
        call: match[0].replace(/\($/, ''),
        args: splitArguments(source.slice(match.index + match[0].length, i - 1)),
      })
      CONSOLE_CALL.lastIndex = i
    }
  }
  return calls
}

// An argument that references the caught error identifier in an unbounded way.
// A bare identifier, a member access that is not a bounded scalar property, or
// a template literal that interpolates the identifier.
//
// The bounded scalar properties are `message` and `name`: a message is the
// error's own text and a name is a class-level identifier ("SyntaxError").
// `String(e)` is bounded too — it stringifies the error rather than passing
// the object on.
const ERROR_IDENTIFIER = /\b(err|e)\b/g
const BOUNDED_ERROR_PROPERTIES = ['message', 'name']

const isUnboundedErrorReference = (argument) => {
  const text = argument.trim()
  if (text === '') return false
  // Template interpolation: `... ${e} ...` (or ${e?.message}, which is bounded).
  if (text.includes('${')) {
    const interpolations = [...text.matchAll(/\$\{([^}]*)\}/g)].map(m => m[1].trim())
    return interpolations.some(isUnboundedErrorReference)
  }
  // Every occurrence of the error identifier is examined, so an argument that
  // mixes a bounded and an unbounded reference is still flagged.
  let unbounded = false
  ERROR_IDENTIFIER.lastIndex = 0
  let match
  while ((match = ERROR_IDENTIFIER.exec(text)) !== null) {
    // `String(e)` stringifies the error: bounded, not a raw object.
    if (/\bString\(\s*$/.test(text.slice(0, match.index))) continue
    const rest = text.slice(match.index + match[0].length)
    const property = rest.match(/^\s*(?:\?\.)?\.?\s*([A-Za-z_$][\w$]*)/)
    if (property) {
      if (!BOUNDED_ERROR_PROPERTIES.includes(property[1])) unbounded = true
    } else {
      // A bare identifier reference.
      unbounded = true
    }
  }
  return unbounded
}

const assertNoRawErrorArgument = (source, label) => {
  for (const { call, args } of consoleCallArguments(source)) {
    for (const argument of args) {
      assert.equal(isUnboundedErrorReference(argument), false,
        `${label}: ${call}(...) must not receive the caught error unbounded, got: ${argument}`)
    }
  }
}

// --- fixtures ---------------------------------------------------------------

// src/views/custom-client/index.vue: the four request paths named by issue #96
// (custom_preset/list, custom_build/list, custom_preset/delete,
// custom_build/delete), the config/all fetch, and the preset custom_json parse
// (a JSON.parse failure, whose V8 message quotes an excerpt of the input).
const customClientSource = readSource('../src/views/custom-client/index.vue')
const customClientSlices = {
  lifecycleGuard: between(customClientSource,
    '    const requestGenerations: Record<string, number> = Object.create(null)', '    // при silent=true'),
  loadBuilds: between(customClientSource,
    '    const loadBuilds = async (silent = false) => {', '\n    // история билдов не обновлялась сама'),
  loadPresets: between(customClientSource,
    '    const loadPresets = async () => {', '\n    // Single source of truth for the fields persisted inside custom_json.'),
  deletePreset: between(customClientSource,
    '    const deletePreset = async (preset: PresetRow) => {', '\n    const submitBuild = async () => {'),
  deleteBuild: between(customClientSource,
    '    const deleteBuild = async (row: BuildRow) => {', '\n    const resetForm = () => {'),
  loadConfig: between(customClientSource,
    '    const loadConfig = async () => {', '\n    onMounted(async () => {'),
  loadPresetIntoForm: between(customClientSource,
    '    const loadPresetIntoForm = (preset: PresetRow, prepared: ReturnType<typeof preparePresetDraft>) => {', '\n    const onPresetSelect = async (id: number | null) => {'),
  onPresetSelect: between(customClientSource,
    '    const onPresetSelect = async (id: number | null) => {', '\n    const savingPreset = ref(false)'),
}

function customClientFixture (apis) {
  const { calls, console } = makeConsole()
  const context = {
    ref, reactive, nextTick, isAdminApiError,
    console, calls,
    T: value => value,
    onUnmounted: () => {},
    errors: [],
    ElMessage: { success: () => {}, error: key => context.errors.push(key) },
    ElMessageBox: { confirm: async () => true },
    list: apis.list,
    listPresets: apis.listPresets,
    removePreset: apis.removePreset,
    remove: apis.remove,
    fetchConfig: apis.fetchConfig,
    applyServerConfigDefaults: () => {},
    builds: ref([]),
    buildHistoryError: ref(false),
    presetsError: ref(false),
    total: ref(0),
    loading: ref(false),
    presets: ref([]),
    selectedPresetId: ref(null),
    presetChoice: ref(null),
    switchingPreset: ref(false),
    submitting: ref(false),
    savingPreset: ref(false),
    presetSelectRef: ref(null),
    preparePresetDraft,
    FORM_DEFAULTS: {},
    SUBMITTED_RECORD_FIELDS: [],
    confirmDraftReplacement: async () => true,
    markDraftClean: () => {},
    resetForm: () => {},
    serverConfigDefaults: reactive({ key: '' }),
    publicApiServerMissing: ref(false),
    page: ref(1),
    pageSize: ref(10),
    buildSortOrder: ref('desc'),
    // State the preset loader touches.
    form: reactive({}),
    formRef: ref(null),
    activeTab: ref('client'), FIELD_TAB,
    explicitPresetFields: ref(new Set()),
    invalidFields: ref({}),
    serverFieldErrors: ref({}),
    resetFormFields: () => {},
    syncFieldAria: () => {},
    ensurePolling: () => {},
    announceBuildStatusChanges: () => {},
    hasActiveBuilds: () => false,
    PRESET_FIELDS: [],
  }
  vm.createContext(context)
  vm.runInContext(
    new Bun.Transpiler({ loader: 'ts' }).transformSync(
      Object.values(customClientSlices).join('\n') + `
    lifecycleGuard.mounted = true;
    globalThis.api = { lifecycleGuard, loadBuilds, loadPresets, deletePreset, deleteBuild, loadConfig, onPresetSelect };
  `), context)
  return context
}

// The dashboard poll now lives in a composable; relay formatting is separate.
const serverHealthSource = readSource('../src/components/dashboard/useServerHealth.ts')
const serverHealthSlice = new Bun.Transpiler({ loader: 'ts' }).transformSync(
  serverHealthSource.replace(/^import .*\n/gm, '').replace('export function ', 'function '),
)
const relayActivitySource = readSource('../src/components/dashboard/RelayActivity.vue')
const relayFormattingSlice = new Bun.Transpiler({ loader: 'ts' }).transformSync(
  between(relayActivitySource, '    const fmtDuration', '\n    return {\n      ...toRefs'),
)
const dashboardStateSource = readSource('../src/utils/dashboardState.ts')
const dashboardStateScript = new Bun.Transpiler({ loader: 'ts' }).transformSync(dashboardStateSource)
const { knownNumber } = await import('data:text/javascript;base64,' + Buffer.from(dashboardStateScript).toString('base64'))

const dashboardEnglish = JSON.parse(readSource('../src/utils/i18n/en.json'))
const dashboardTranslate = (key, params = {}) => (dashboardEnglish[key]?.One || key)
  .replace(/{(\w+)}/g, (match, name) => name in params ? params[name] : match)

function serverHealthFixture (fetchHealth) {
  const { calls, console } = makeConsole()
  const hooks = {}
  const timers = new Map()
  let timerId = 0
  const context = {
    reactive, toRefs, console, calls, T: dashboardTranslate, fetchHealth, knownNumber, isAdminApiError,
    onMounted: fn => { hooks.mounted = fn },
    onUnmounted: fn => { hooks.unmounted = fn },
    onActivated: fn => { hooks.activated = fn },
    onDeactivated: fn => { hooks.deactivated = fn },
    setInterval: fn => { timers.set(++timerId, fn); return timerId },
    clearInterval: id => { timers.delete(id) },
  }
  vm.createContext(context)
  // Expose the real load method and state for the existing runtime assertions.
  const source = serverHealthSlice.replace('return { state, refreshNow }', 'return { state, refreshNow, load }')
  vm.runInContext(source + '\n' + relayFormattingSlice + '\n' +
    'const health = useServerHealth(); globalThis.api = { ...toRefs(health.state), load: health.load, fmtDuration, fmtTotal, fmtSpeed };', context)
  return Object.assign(context, { hooks, timers })
}

// src/views/index/index.vue — the dashboard stats / login-log load.
const dashboardSource = readSource('../src/views/index/index.vue')
const dashboardSlice = between(dashboardSource,
  '    const loadStats = createSnapshotLoader(', '\n    const connectNative = () => {')
// The helper is TypeScript now; transpile the slice before evaluating it in the VM.
const dashboardSnapshotsSource = new Bun.Transpiler({ loader: 'ts' }).transformSync(readSource('../src/utils/dashboardSnapshots.ts'))

function dashboardFixture (fetchStats, fetchLoginLogs) {
  const { calls, console } = makeConsole()
  const context = {
    ref, console, calls, T: value => value,
    fetchStats, fetchLoginLogs,
    statsSnapshot: reactive({ data: {}, loading: false, error: false, receivedAt: null }),
    logsSnapshot: reactive({ data: [], loading: false, error: false, receivedAt: null }),
  }
  vm.createContext(context)
  vm.runInContext(dashboardSnapshotsSource.replace(/^export /gm, '') + '\n' +
    dashboardSlice + '\n    globalThis.api = { loadStats, loadLogs };', context)
  return context
}

// src/views/server/config.vue — the /config/all load.
const serverConfigSource = readSource('../src/views/server/config.vue')
const serverConfigSlice = between(serverConfigSource,
  '    const cfg = ref<ServerConfig>(', '\n    onMounted(loadData)')

function serverConfigFixture (fetchAllConfig) {
  const { calls, console } = makeConsole()
  const context = {
    ref, console, calls, T: value => value,
    onMounted: () => {},
    fetchAllConfig,
  }
  vm.createContext(context)
  vm.runInContext(new Bun.Transpiler({ loader: 'ts' }).transformSync(
    serverConfigSlice + '\n    globalThis.api = { loadData, cfg, loading, error };'), context)
  return context
}

// src/store/app.ts — the getAdminConfig action.
const appStoreSource = readSource('../src/store/app.ts')
const appStoreSlice = between(appStoreSource,
  '    getAdminConfig () {', '\n    replaceAdminTitle (')

function appStoreFixture (adminConfig) {
  const { calls, console } = makeConsole()
  const context = { console, calls, adminConfig }
  vm.createContext(context)
  vm.runInContext(
    new Bun.Transpiler({ loader: 'ts' }).transformSync(
      `const __store = { ${appStoreSlice} };\n    globalThis.api = __store;`), context)
  return context
}

// --- the four request paths named by issue #96 -------------------------------

test('custom_build/list failure does not log the raw request error', async () => {
  const ctx = customClientFixture({
    list: async () => { throw adminErrorWithSecrets() },
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  await ctx.api.loadBuilds()
  assertNoRequestSecretsLogged(ctx.calls, 'custom_build/list')
  assertBoundedDiagnosticLogged(ctx.calls, 'custom_build/list')
  assertNoRawErrorArgument(customClientSlices.loadBuilds, 'custom_build/list')
})

test('custom_preset/list failure does not log the raw request error', async () => {
  const ctx = customClientFixture({
    list: async () => ({}),
    listPresets: async () => { throw adminErrorWithSecrets() },
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  await ctx.api.loadPresets()
  assertNoRequestSecretsLogged(ctx.calls, 'custom_preset/list')
  assertBoundedDiagnosticLogged(ctx.calls, 'custom_preset/list')
  assertNoRawErrorArgument(customClientSlices.loadPresets, 'custom_preset/list')
})

test('custom_preset/delete failure does not log the raw request error', async () => {
  const ctx = customClientFixture({
    list: async () => ({}),
    listPresets: async () => ({}),
    removePreset: async () => { throw adminErrorWithSecrets() },
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  await ctx.api.deletePreset({ id: 7 })
  assertNoRequestSecretsLogged(ctx.calls, 'custom_preset/delete')
  assertBoundedDiagnosticLogged(ctx.calls, 'custom_preset/delete')
  assertNoRawErrorArgument(customClientSlices.deletePreset, 'custom_preset/delete')
})

test('custom_build/delete failure does not log the raw request error', async () => {
  const ctx = customClientFixture({
    list: async () => ({}),
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => { throw adminErrorWithSecrets() },
    fetchConfig: async () => ({}),
  })
  await ctx.api.deleteBuild({ id: 9 })
  assertNoRequestSecretsLogged(ctx.calls, 'custom_build/delete')
  assertBoundedDiagnosticLogged(ctx.calls, 'custom_build/delete')
  assertNoRawErrorArgument(customClientSlices.deleteBuild, 'custom_build/delete')
})

// --- the preset custom_json parse path ---------------------------------------

// A preset's custom_json can hold the secret-bearing fields (permanent_password
// and key). A malformed one makes JSON.parse throw a SyntaxError whose message
// quotes an EXCERPT of the offending input, so the excerpt — not the whole
// value — is what leaks.
//
// The canary is chosen so that the excerpt V8 produces is a recognisable
// substring of it. Measured on Node 20, 22 and 24, parsing
// `{"permanent_password":ZQX7LEAKCANARY96}` yields exactly:
//
//   Unexpected token 'Z', ..."password":ZQX7LEAKCA"... is not valid JSON
//
// i.e. the excerpt carries the first 10 characters of the value
// ("ZQX7LEAKCA"). Asserting on the FULL value alone would not discriminate —
// the excerpt is a fragment — so the fragment is asserted as well.
const PRESET_SECRET_CANARY = 'ZQX7LEAKCANARY96'
const PRESET_SECRET_FRAGMENT = 'ZQX7LEAKCA'

test('a malformed preset custom_json never logs the secret or any fragment of it', async () => {
  const ctx = customClientFixture({
    list: async () => ({}),
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  // The unquoted value makes V8 quote an excerpt of it in the SyntaxError.
  const malformed = `{"permanent_password":${PRESET_SECRET_CANARY}}`
  ctx.selectedPresetId.value = 2
  ctx.presetChoice.value = 1
  ctx.form.key = 'existing draft'
  ctx.presets.value = [{ id: 1, custom_json: malformed }, { id: 2, custom_json: '{}' }]
  await ctx.api.onPresetSelect(1)
  assert.deepEqual(ctx.errors, ['BuilderPresetInvalid'])
  assert.equal(ctx.selectedPresetId.value, 2)
  assert.equal(ctx.presetChoice.value, 2)
  assert.equal(ctx.form.key, 'existing draft')

  const rendered = serializedLogs(ctx.calls)
  assert.equal(rendered.includes(PRESET_SECRET_CANARY), false,
    `the preset secret must never be logged, got: ${rendered}`)
  assert.equal(rendered.includes(PRESET_SECRET_FRAGMENT), false,
    `no fragment of the preset secret may be logged, got: ${rendered}`)
  // The bounded diagnostic must still be present: the operation marker and the
  // error TYPE (never the message, which is derived from the input).
  assert.ok(rendered.includes('preset custom_json parse error'),
    `the operation marker must still be logged, got: ${rendered}`)
  assert.ok(rendered.includes('SyntaxError'),
    `the error type must still be logged, got: ${rendered}`)
  // No raw error object may reach the console either.
  for (const { method, args } of ctx.calls) {
    for (const arg of args) {
      assert.equal(typeof arg, 'string',
        `console.${method} must not receive a raw error object`)
    }
  }
  assertNoRawErrorArgument(customClientSlices.onPresetSelect, 'preset custom_json parse')
})

test('a malformed preset custom_json is diagnosed without the input-derived message', async () => {
  // The message is derived from the input, so it must not be logged at all —
  // not even a bounded slice of it. This asserts the message itself is absent
  // while the class-level error name is present.
  const ctx = customClientFixture({
    list: async () => ({}),
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  const malformed = `{"permanent_password":${PRESET_SECRET_CANARY}}`
  ctx.selectedPresetId.value = 2
  ctx.presetChoice.value = 1
  ctx.form.key = 'existing draft'
  ctx.presets.value = [{ id: 1, custom_json: malformed }, { id: 2, custom_json: '{}' }]
  await ctx.api.onPresetSelect(1)
  assert.deepEqual(ctx.errors, ['BuilderPresetInvalid'])
  assert.equal(ctx.selectedPresetId.value, 2)
  assert.equal(ctx.presetChoice.value, 2)
  assert.equal(ctx.form.key, 'existing draft')

  const rendered = serializedLogs(ctx.calls)
  assert.equal(rendered.includes('Unexpected token'), false,
    `the input-derived parse message must never be logged, got: ${rendered}`)
  assert.equal(rendered.includes('is not valid JSON'), false,
    `the input-derived parse message must never be logged, got: ${rendered}`)
  assert.ok(rendered.includes('SyntaxError'),
    `the error type must still be logged, got: ${rendered}`)
})

// --- the remaining audited request failures ----------------------------------

test('the custom-client config load failure does not log the raw request error', async () => {
  const ctx = customClientFixture({
    list: async () => ({}),
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => { throw adminErrorWithSecrets() },
  })
  await ctx.api.loadConfig()
  assertNoRequestSecretsLogged(ctx.calls, 'config/all')
  assertBoundedDiagnosticLogged(ctx.calls, 'config/all')
  assertNoRawErrorArgument(customClientSlices.loadConfig, 'config/all')
})

test('the server-health poll failure does not log the raw request error', async () => {
  const ctx = serverHealthFixture(async () => { throw adminErrorWithSecrets() })
  await ctx.api.load()
  assertNoRequestSecretsLogged(ctx.calls, 'dashboard/health')
  assertBoundedDiagnosticLogged(ctx.calls, 'dashboard/health')
  assertNoRawErrorArgument(serverHealthSlice, 'dashboard/health')
})

test('server health preserves measured zero, clears a failed snapshot, and prevents overlapping requests', async () => {
  let calls = 0
  let finish
  const ctx = serverHealthFixture(() => {
    calls++
    if (calls > 1) return Promise.reject(adminErrorWithSecrets())
    return new Promise(resolve => { finish = resolve })
  })
  const pending = ctx.api.load()
  await ctx.api.load()
  assert.equal(calls, 1)
  finish({ code: 0, data: { id_server: { online: true }, active_connections: 0, usage: [] } })
  await pending
  assert.equal(ctx.api.idOnline.value, true)
  assert.equal(ctx.api.activeConnections.value, 0)
  assert.equal(ctx.api.usage.value.length, 0)
  assert.equal(ctx.api.error.value, false)
  assert.equal(ctx.api.fmtDuration(0), '0 s')
  assert.equal(ctx.api.fmtDuration(59), '59 s')
  assert.equal(ctx.api.fmtDuration(60), '1 min')
  assert.equal(ctx.api.fmtTotal(0), '0 MB')
  assert.equal(ctx.api.fmtTotal(0.01), '0.01 MB')
  assert.equal(ctx.api.fmtSpeed(0), '0 kb/s')
  assert.equal(ctx.api.fmtTotal(null), '—')
  assert.equal(ctx.api.fmtSpeed(null), '—')
  await ctx.api.load()
  assert.equal(ctx.api.error.value, true)
  assert.equal(ctx.api.idOnline.value, null)
  assert.equal(ctx.api.activeConnections.value, null)
  assert.equal(ctx.api.usage.value, null)
  assert.equal(ctx.api.loading.value, false)
})

test('server health keeps the visible snapshot during refresh and the failure state during retry', async () => {
  let finish, fail
  let requests = 0
  const ctx = serverHealthFixture(() => {
    requests++
    return new Promise((resolve, reject) => { finish = resolve; fail = reject })
  })
  const api = ctx.api
  const first = api.load()
  assert.equal(api.hasSettled.value, false)
  assert.equal(api.loading.value, true)
  const data = {
    id_server: { online: true, port: 21115 }, relay_server: { online: false, port: 21117 },
    active_connections: 2, total_bandwidth: 100, single_bandwidth: 10, limit_speed: 4,
    current_total_kbps: 5, current_peak_kbps: 3, usage: [{ ip: 'example' }],
  }
  finish({ code: 0, data })
  await first
  assert.equal(api.hasSettled.value, true)
  const keys = ['idOnline', 'relayOnline', 'idPort', 'relayPort', 'activeConnections', 'totalBW',
    'singleBW', 'limitSpeed', 'currentTotalKbps', 'currentPeakKbps', 'usage', 'extraCount']
  const snapshot = keys.map(key => api[key].value)
  const refresh = api.load()
  assert.equal(api.loading.value, true)
  assert.equal(api.hasSettled.value, true)
  assert.equal(api.error.value, false)
  keys.forEach((key, i) => assert.equal(api[key].value, snapshot[i], key))
  await api.load()
  assert.equal(requests, 2)
  fail(new Error('unavailable'))
  await refresh
  assert.equal(api.error.value, true)
  keys.filter(key => key !== 'extraCount').forEach(key => assert.equal(api[key].value, null, key))
  assert.equal(api.extraCount.value, 0)
  const retry = api.load()
  assert.equal(api.error.value, true)
  assert.equal(api.hasSettled.value, true)
  finish({ code: 0, data: { id_server: { online: false }, active_connections: 0, usage: [] } })
  await retry
  assert.equal(api.error.value, false)
  assert.equal(api.idOnline.value, false)
  assert.equal(api.relayOnline.value, null)
  assert.equal(api.activeConnections.value, 0)
  assert.equal(api.loading.value, false)
})

test('server health does not mask or unmount the relay metrics during polling', () => {
  const template = relayActivitySource.split('<script>')[0]
  assert.doesNotMatch(template, /v-loading/)
  assert.doesNotMatch(template, /v-if="loading"|v-else-if="loading"/)
  assert.match(template, /v-else-if="!hasSettled"/)
  assert.match(template, /v-if="error"/)
  assert.match(template, /class="sessions-bw-row"/)
})

test('health distinguishes API gateway failure, auth database failure and unknown responses, then recovers', async () => {
  let response = { code: 0, data: { id_server: { online: true }, relay_server: { online: true }, database: { online: true } } }
  let failure
  const ctx = serverHealthFixture(async () => {
    if (failure) throw failure
    return response
  })
  const api = ctx.api
  await api.load()
  assert.equal(api.apiOnline.value, true)
  assert.equal(api.databaseOnline.value, true)
  const httpError = (status, data) => Object.assign(new Error('HTTP failure'), {
    isAdminApiError: true, code: 'ERR_BAD_RESPONSE', response: { status, data },
  })
  for (const status of [502, 503, 504]) {
    failure = httpError(status, '<html>gateway unavailable</html>')
    await api.load()
    assert.equal(api.apiOnline.value, false)
    assert.equal(api.databaseOnline.value, null)
    assert.equal(api.idOnline.value, null)
    assert.equal(api.relayOnline.value, null)
  }
  failure = Object.assign(new Error('Network Error'), { isAdminApiError: true, code: 'ERR_NETWORK' })
  await api.load()
  assert.equal(api.apiOnline.value, false)
  failure = httpError(503, { code: 503, message: 'AuthDatabaseUnavailable', data: null })
  await api.load()
  assert.equal(api.apiOnline.value, true)
  assert.equal(api.databaseOnline.value, false)
  assert.equal(api.idOnline.value, null)
  assert.equal(api.error.value, true)
  for (const err of [httpError(401, {}), httpError(403, {}), httpError(500, {}), Object.assign(new Error('canceled'), { isAdminApiError: true, code: 'ERR_CANCELED' })]) {
    failure = err
    await api.load()
    assert.equal(api.apiOnline.value, null)
    assert.equal(api.databaseOnline.value, null)
  }
  failure = undefined
  response = { code: 0, data: { database: { online: false } } }
  await api.load()
  assert.equal(api.apiOnline.value, true)
  assert.equal(api.databaseOnline.value, false)
  response = { code: 0, data: { id_server: { online: true }, relay_server: { online: true }, database: { online: true } } }
  await api.load()
  assert.equal(api.databaseOnline.value, true)
  assert.equal(api.error.value, false)
  response = { code: 0, data: {} }
  await api.load()
  assert.equal(api.databaseOnline.value, null)
  response = { code: 1, data: {} }
  await api.load()
  assert.equal(api.apiOnline.value, null)
})

test('dashboard health starts one timer, stops on deactivation and resumes on activation', async () => {
  let requests = 0
  const ctx = serverHealthFixture(async () => {
    requests++
    return { code: 0, data: {} }
  })
  const flush = async () => { await Promise.resolve(); await Promise.resolve() }
  ctx.hooks.mounted()
  ctx.hooks.activated()
  await flush()
  assert.equal(requests, 1)
  assert.equal(ctx.timers.size, 1)
  for (let i = 0; i < 15; i++) [...ctx.timers.values()][0]()
  await flush()
  assert.equal(requests, 2)
  ctx.hooks.deactivated()
  assert.equal(ctx.timers.size, 0)
  ctx.hooks.activated()
  await flush()
  assert.equal(requests, 3)
  assert.equal(ctx.timers.size, 1)
  ctx.hooks.unmounted()
  assert.equal(ctx.timers.size, 0)
})

test('the dashboard load failure does not log the raw request error', async () => {
  const ctx = dashboardFixture(
    async () => { throw adminErrorWithSecrets() },
    async () => ({}),
  )
  await ctx.api.loadStats()
  assert.equal(ctx.statsSnapshot.error, true)
  assert.equal(ctx.statsSnapshot.loading, false)
  assertNoRequestSecretsLogged(ctx.calls, 'dashboard/stats')
  assert.ok(serializedLogs(ctx.calls).includes('Dashboard snapshot refresh failed'))
  assertNoRawErrorArgument(dashboardSnapshotsSource, 'dashboard/stats')
})

test('dashboard history failure is independent and does not log secrets', async () => {
  const ctx = dashboardFixture(async () => ({ code: 0, data: {
    snapshot_at: 0, presence_window_seconds: 30, total_peers: 0,
    online_peers: 0, offline_peers: 0, unknown_peers: 0,
    total_users: 0, total_groups: 0, recent_logins: 0, total_logins: 0,
  } }), async () => { throw adminErrorWithSecrets() })
  await Promise.all([ctx.api.loadStats(), ctx.api.loadLogs()])
  assert.equal(ctx.statsSnapshot.data.total_users, 0)
  assert.equal(ctx.statsSnapshot.error, false)
  assert.equal(ctx.logsSnapshot.error, true)
  assert.equal(ctx.logsSnapshot.loading, false)
  assertNoRequestSecretsLogged(ctx.calls, 'dashboard/login_log')
  assert.ok(serializedLogs(ctx.calls).includes('Dashboard snapshot refresh failed'))
  assertNoRawErrorArgument(dashboardSnapshotsSource, 'dashboard/login_log')
})

test('the server-config load failure does not log the raw request error', async () => {
  const ctx = serverConfigFixture(async () => { throw adminErrorWithSecrets() })
  await ctx.api.loadData()
  assert.equal(ctx.api.error.value, true)
  assert.equal(ctx.api.loading.value, false)
  assertNoRequestSecretsLogged(ctx.calls, 'config/all')
  assertBoundedDiagnosticLogged(ctx.calls, 'config/all')
  assertNoRawErrorArgument(serverConfigSlice, 'config/all')
})

test('server-config retains accepted values while refreshing and prevents overlapping loads', async () => {
  const requests = []
  const ctx = serverConfigFixture(() => new Promise((resolve, reject) => requests.push({ resolve, reject })))
  const { loadData, cfg, loading, error } = ctx.api

  const initial = loadData()
  assert.equal(requests.length, 1)
  assert.equal(loading.value, true)
  requests[0].resolve({ data: { id_server: 'old.example' } })
  await initial
  assert.equal(cfg.value.id_server, 'old.example')

  const refresh = loadData()
  await loadData()
  assert.equal(requests.length, 2)
  assert.equal(loading.value, true)
  assert.equal(cfg.value.id_server, 'old.example')
  requests[1].resolve({ data: { id_server: 'new.example' } })
  await refresh
  assert.equal(cfg.value.id_server, 'new.example')
  assert.equal(loading.value, false)

  const failed = loadData()
  requests[2].reject(adminErrorWithSecrets())
  await failed
  assert.equal(error.value, true)
  assert.equal(loading.value, false)
  assert.equal(cfg.value.id_server, undefined)
  assertNoRequestSecretsLogged(ctx.calls, 'config/all')
  assertBoundedDiagnosticLogged(ctx.calls, 'config/all')

  const retry = loadData()
  assert.equal(error.value, false)
  requests[3].resolve({ data: { id_server: 'recovered.example' } })
  await retry
  assert.equal(cfg.value.id_server, 'recovered.example')
  assert.equal(loading.value, false)
})

test('the admin-config store load failure does not log the raw request error', async () => {
  const ctx = appStoreFixture(async () => { throw adminErrorWithSecrets() })
  await ctx.api.getAdminConfig()
  assertNoRequestSecretsLogged(ctx.calls, 'config/admin')
  assertBoundedDiagnosticLogged(ctx.calls, 'config/admin')
  assertNoRawErrorArgument(appStoreSlice, 'config/admin')
})

// --- preserved behaviour -----------------------------------------------------
// The fix must not change what the UI does. These cases pin the neighbouring
// behaviour of the same code paths: a successful request still populates the
// list, a cancelled confirm stays silent, and the stale-response guard still
// suppresses the log for a superseded request.

test('a successful custom_build/list still populates the build list', async () => {
  const ctx = customClientFixture({
    list: async () => ({ data: { list: [{ id: 1 }], total: 1 } }),
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  await ctx.api.loadBuilds()
  assert.equal(ctx.builds.value.length, 1)
  assert.equal(ctx.total.value, 1)
  assert.equal(ctx.calls.length, 0, 'a successful request must not log anything')
})

test('a successful custom_preset/list still populates the preset list', async () => {
  const ctx = customClientFixture({
    list: async () => ({}),
    listPresets: async () => ({ data: { list: [{ id: 3 }] } }),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  await ctx.api.loadPresets()
  assert.equal(ctx.presets.value.length, 1)
  assert.equal(ctx.calls.length, 0)
})

test('a cancelled delete confirm stays silent', async () => {
  const ctx = customClientFixture({
    list: async () => ({}),
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  // ElMessageBox.confirm rejects with the literal 'cancel' when dismissed.
  ctx.ElMessageBox.confirm = async () => { throw 'cancel' }
  await ctx.api.deletePreset({ id: 7 })
  await ctx.api.deleteBuild({ id: 9 })
  assert.equal(ctx.calls.length, 0, 'a dismissed confirm is not a failure and must stay silent')
})

test('a superseded request is not logged at all', async () => {
  // The per-operation generation guard means a response from a stale request
  // must neither update state nor reach the console: only the CURRENT
  // generation logs, so two overlapping loads produce exactly one bounded
  // diagnostic, not two.
  const ctx = customClientFixture({
    list: async () => { throw adminErrorWithSecrets() },
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  // Start a first load, then start a second one so the first generation is stale.
  const first = ctx.api.loadBuilds()
  const second = ctx.api.loadBuilds()
  await Promise.all([first, second])
  assert.equal(ctx.calls.length, 1,
    'only the current generation may log a bounded diagnostic')
  assertNoRequestSecretsLogged(ctx.calls, 'superseded custom_build/list')
})

test('a non-admin-client failure still logs a bounded diagnostic with its message', async () => {
  // A genuinely unexpected JS failure (no admin-client markers) must still be
  // visible to a developer, but only as a bounded string.
  const ctx = customClientFixture({
    list: async () => { throw new Error('boom in list') },
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  await ctx.api.loadBuilds()
  assert.equal(ctx.calls.length, 1)
  const rendered = serializedLogs(ctx.calls)
  assert.ok(rendered.includes('boom in list'),
    `the bounded diagnostic must carry the message, got: ${rendered}`)
})

test('build history loads and polls using the selected server sort and page', async () => {
  const requests = []
  const ctx = customClientFixture({
    list: async params => {
      requests.push(params)
      return { data: { list: [{ id: 1 }], total: 25 } }
    },
    listPresets: async () => ({}),
    removePreset: async () => ({}),
    remove: async () => ({}),
    fetchConfig: async () => ({}),
  })
  ctx.buildSortOrder.value = 'asc'
  ctx.page.value = 2
  await ctx.api.loadBuilds()
  await ctx.api.loadBuilds(true)
  assert.equal(requests.length, 2)
  for (const params of requests) {
    assert.equal(params.sort_by, 'created_at')
    assert.equal(params.sort_order, 'asc')
    assert.equal(params.page, 2)
    assert.equal(params.page_size, 10)
  }
  ctx.loading.value = true
  await ctx.api.loadBuilds(true)
  assert.equal(requests.length, 2, 'poll must not supersede an explicit page/sort load')
})


test('build history skips overlapping silent polls without blocking explicit loads', async () => {
  const pending = []
  const ctx = customClientFixture({
    list: () => new Promise(resolve => pending.push(resolve)),
  })
  const poll = ctx.api.loadBuilds(true)
  assert.equal(ctx.loading.value, false)
  assert.equal(await ctx.api.loadBuilds(true), null)
  assert.equal(pending.length, 1)
  const manual = ctx.api.loadBuilds()
  assert.equal(pending.length, 2)
  assert.equal(await ctx.api.loadBuilds(true), null)
  pending[1]({ data: { list: [{ id: 2 }], total: 1 } })
  await manual
  pending[0]({ data: { list: [{ id: 1 }], total: 1 } })
  await poll
  assert.equal(ctx.builds.value[0].id, 2)
  const next = ctx.api.loadBuilds(true)
  assert.equal(pending.length, 3)
  pending[2]({ data: { list: [{ id: 3 }], total: 1 } })
  await next
  assert.equal(ctx.builds.value[0].id, 3)
})

test('build history marks failed sorted loads and clears the error after retry', async () => {
  let fail = false
  const ctx = customClientFixture({
    list: async () => {
      if (fail) throw new Error('unavailable')
      return { data: { list: [{ id: 1 }], total: 25 } }
    },
  })
  await ctx.api.loadBuilds()
  assert.equal(ctx.buildHistoryError.value, false)
  fail = true
  ctx.page.value = 2
  await ctx.api.loadBuilds()
  assert.equal(ctx.buildHistoryError.value, true)
  assert.equal(ctx.loading.value, false)
  assert.equal(ctx.page.value, 2)
  fail = false
  await ctx.api.loadBuilds()
  assert.equal(ctx.buildHistoryError.value, false)
  assert.equal(ctx.page.value, 2)
})

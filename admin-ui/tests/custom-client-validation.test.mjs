// Run with: bun test --isolate tests/custom-client-validation.test.mjs
// Exercise the SFC's actual logic with Vue reactivity, not a validator copy.
//
// Design: the server is the single source of truth for field FORMAT validity.
// The create response carries machine-readable per-field reasons
// (`data.fields: [{ field, code }]`) derived from the authoritative Go
// validators (api/service/custom_build_spec.go ValidateCustomBuildInput). The
// form deliberately does NOT parse IPv4/IPv6/host/URL/key itself; it maps those
// server reasons onto `invalidFields` / `:error` / ARIA. These tests therefore
// assert the mapping and the presence/required boundary, not JS parsing parity.
import assert from 'node:assert/strict'
import { test } from 'node:test'
import { readFileSync, mkdtempSync, writeFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { spawnSync } from 'node:child_process'
import vm from 'node:vm'
import { reactive, ref, computed, nextTick, watch } from 'vue'
import { parse, compileScript, compileTemplate } from '@vue/compiler-sfc'
import { preparePresetDraft, builderDraftSnapshot, builderDraftEqual } from '../src/views/custom-client/builderDraft.ts'
import { BUILDER_TABS, FIELD_TAB } from '../src/views/custom-client/builderTabs.ts'

// Mirrors src/api/client.ts isAdminApiError. The vm slices below can only see
// globals, and client.ts itself cannot be imported here (it reads
// import.meta.env and the pinia stores at module load).
const isAdminApiError = error =>
  typeof error === 'object' && error !== null && error.isAdminApiError === true

const sfc = readFileSync(new URL('../src/views/custom-client/index.vue', import.meta.url), 'utf8')
const between = (start, end) => {
  assert.ok(sfc.includes(start) && sfc.includes(end), `missing SFC boundary: ${start}`)
  return sfc.slice(sfc.indexOf(start), sfc.indexOf(end, sfc.indexOf(start)))
}
// The view is TypeScript; strip types before evaluating its slices as plain JS.
const ts = code => new Bun.Transpiler({ loader: 'ts' }).transformSync(code)
// Locate an el-form-item by its prop and slice through its closing tag, so the
// fragment assertions do not depend on the item's indentation or nesting.
const formItemFragment = (prop) => {
  const opening = sfc.match(new RegExp(`<el-form-item\\b[^>]*\\bprop="${prop}"`))
  assert.ok(opening, `missing el-form-item for ${prop}`)
  const closing = sfc.indexOf('</el-form-item>', opening.index)
  assert.ok(closing > opening.index, `missing closing tag for ${prop}`)
  return sfc.slice(opening.index, closing)
}
// The submitted field set (PRESET_FIELDS + record fields) and the blank form are
// defined in the SFC. Extract them from the source of truth rather than
// hardcoding a narrow copy: a fixture that narrows PRESET_FIELDS (e.g. to ['key'])
// hides exactly the F-D defect where optional in-flight edits were discarded.
const sfcArrayLiteral = (name) => {
  const match = sfc.match(new RegExp(`const ${name} = (\\[[^\\]]*\\])`))
  assert.ok(match, `missing SFC array literal ${name}`)
  return vm.runInNewContext(match[1])
}
const sfcObjectLiteral = (name) => {
  const match = sfc.match(new RegExp(`const ${name} = (\\{[\\s\\S]*?\\n    \\})`))
  assert.ok(match, `missing SFC object literal ${name}`)
  return vm.runInNewContext(`(${match[1]})`)
}
const PRESET_FIELDS = sfcArrayLiteral('PRESET_FIELDS')
const FORM_DEFAULTS = sfcObjectLiteral('FORM_DEFAULTS')
const formState = (platform = 'linux') => ({ ...FORM_DEFAULTS, platform })

test('builder tab guardrails cover every form field exactly once', () => {
  const tabNames = BUILDER_TABS.map(tab => tab.name)
  assert.equal(new Set(tabNames).size, tabNames.length, 'tab names must be unique')
  // FIELD_TAB covers FORM_DEFAULTS exactly: no missing field, no unknown field.
  assert.deepEqual(Object.keys(FIELD_TAB).sort(), Object.keys(FORM_DEFAULTS).sort())
  // Each field belongs to exactly one declared tab.
  for (const [field, tab] of Object.entries(FIELD_TAB)) {
    assert.ok(tabNames.includes(tab), `${field} maps to unknown tab ${tab}`)
  }
})

test('the template tab panes match the declared builder tabs', () => {
  const panes = [...sfc.matchAll(/<el-tab-pane\b[^>]*\bname="([^"]+)"/g)].map(match => match[1])
  assert.deepEqual(panes, BUILDER_TABS.map(tab => tab.name))
})

test('every form field renders exactly once inside its declared tab', () => {
  const template = sfc.slice(0, sfc.lastIndexOf('</template>'))
  const start = template.indexOf('<app-tabs')
  const end = template.indexOf('</app-tabs>')
  assert.ok(start >= 0 && end > start, 'the builder form must render app-tabs')
  const tabs = template.slice(start, end)
  const panes = {}
  for (const tab of BUILDER_TABS) {
    const open = tabs.indexOf(`<el-tab-pane name="${tab.name}"`)
    assert.ok(open >= 0, `missing pane ${tab.name}`)
    panes[tab.name] = tabs.slice(open, tabs.indexOf('</el-tab-pane>', open))
  }
  for (const field of Object.keys(FORM_DEFAULTS)) {
    assert.equal([...tabs.matchAll(new RegExp(`v-model="form\\.${field}"`, 'g'))].length, 1,
                 `${field} must render exactly once inside the tabs`)
    // Page-wide: a duplicate render outside the tabs region must fail too.
    assert.equal([...template.matchAll(new RegExp(`v-model="form\\.${field}"`, 'g'))].length, 1,
                 `${field} must render exactly once in the whole template`)
    assert.match(panes[FIELD_TAB[field]], new RegExp(`v-model="form\\.${field}"`), `${field} must render in ${FIELD_TAB[field]}`)
  }
})

function versionsFixture() {
  let resolveVersions, rejectVersions
  const response = new Promise((resolve, reject) => {
    resolveVersions = resolve
    rejectVersions = reject
  })
  const context = {
    ref, computed, form: reactive(formState()), T: value => value,
    getVersions: () => response,
  }
  vm.createContext(context)
  vm.runInContext(ts(between('const extractApiError =', '\nexport default') +
    between('    const versionsState =', '\n    // при silent=true') +
    between('    const loadVersions =', '\n    const loadConfig =') + `
    lifecycleGuard.mounted = true;
    globalThis.api = { loadVersions, versionsState, versionsReady, versions,
      versionsError, lifecycleGuard };
  `), context)
  return { ...context, resolveVersions, rejectVersions }
}

test('Version has a loading-only native prefix without replacing its value or disabling selection', () => {
  const field = formItemFragment('version')
  assert.match(field, /<template v-if="versionsState === 'loading'" #prefix>/)
  assert.match(field, /<el-icon class="is-loading" aria-hidden="true"><Loading \/><\/el-icon>/)
  assert.match(field, /v-model="form.version"/)
  assert.match(field, /:aria-busy="versionsState === 'loading'"/)
  const select = field.slice(field.indexOf('<el-select'), field.indexOf('</el-select>'))
  assert.doesNotMatch(select, /:disabled=|v-loading=/)
})

test('Version stays loading until its own request settles and preserves explicit selection', async () => {
  for (const [data, state, errorMessage] of [
    [{ versions: [{ version: '1.4.8' }] }, 'ready', ''],
    [{ versions: [] }, 'empty', ''],
    [{ versions: [], error: true, message: 'Provider unavailable' }, 'error', 'Provider unavailable'],
    [{ versions: [], error: true }, 'error', 'VersionListError'],
  ]) {
    const ctx = versionsFixture()
    ctx.form.version = 'saved-version'
    const pending = ctx.api.loadVersions()
    await nextTick()
    assert.equal(ctx.api.versionsState.value, 'loading')
    assert.equal(ctx.api.versionsReady.value, false)
    ctx.resolveVersions({ data })
    await pending
    assert.equal(ctx.api.versionsState.value, state)
    assert.equal(ctx.api.versionsReady.value, state === 'ready')
    assert.equal(ctx.form.version, 'saved-version')
    assert.equal(ctx.api.versions.value.length, data.versions.length)
    // The bounded server message is displayed when present; the localized
    // fallback remains for a catalog error without one.
    assert.equal(ctx.api.versionsError.value, errorMessage)
  }
})

test('Version request rejection ends loading without choosing a fallback', async () => {
  const ctx = versionsFixture()
  const pending = ctx.api.loadVersions()
  ctx.rejectVersions(new Error('network failed'))
  await pending
  assert.equal(ctx.api.versionsState.value, 'error')
  assert.equal(ctx.api.versionsReady.value, false)
  assert.equal(ctx.api.versionsError.value, 'VersionListError')
  assert.equal(ctx.api.versions.value.length, 0)
  assert.equal(ctx.form.version, '')
})

test('Version response after unmount cannot update the disposed component', async () => {
  const ctx = versionsFixture()
  const pending = ctx.api.loadVersions()
  ctx.api.lifecycleGuard.mounted = false
  ctx.resolveVersions({ data: { versions: [{ version: '1.4.8' }] } })
  await pending
  assert.equal(ctx.api.versionsState.value, 'loading')
  assert.equal(ctx.api.versions.value.length, 0)
  assert.equal(ctx.form.version, '')
})

function fixture(platform = 'linux') {
  const logs = []
  const context = {
    reactive, ref, computed, nextTick, watch, atob, btoa, URL, T: value => value,
    form: reactive(formState(platform)), formRef: ref(null),
    activeTab: ref('client'), FIELD_TAB,
    serverConfigDefaults: reactive({ key: '' }),
    selectedPresetId: ref(null),
    document: { getElementById: () => null },
    isAdminApiError, console: { error: (...args) => logs.push(args) },
    PRESET_FIELDS,
    // Overridden per test; a plain property so the vm's free-variable lookup
    // picks up the test's stub at call time.
    fetchServerAddresses: async () => ({ data: { addresses: [] } }),
    logs,
  }
  vm.createContext(context)
  vm.runInContext(ts(between('    const requiredFieldNames', '    const useServerKey') +
    between('    const useServerKey', '    const isFieldInvalid') +
    between('    const isFieldInvalid', '    const resetFormFields') +
    // Real lifecycleGuard (house per-key generation pattern) so the picker's
    // race-guard logic is exercised as implemented, not as a copy.
    between('    const requestGenerations: Record<string, number> = Object.create(null)', '    // при silent=true') + `
    lifecycleGuard.mounted = true;
    globalThis.api = { rules, requiredFieldSet, invalidFields, serverFieldErrors,
      serverFieldError, serverFieldMessage, applyServerFieldErrors,
      applyUploadFieldError, validateBuildForm,
      snapshotSubmittedFields, isSubmittedSnapshotCurrent, reportCreateBuildFailure,
      useServerKey, isFieldInvalid, isRequiredField, clearFieldError, syncFieldAria,
      localAddressPicker, openLocalAddressPicker, useLocalAddress, closeLocalAddressPicker,
      localAddressPrefillValue, lifecycleGuard };
    globalThis.logs = logs;
  `), context)
  return context
}
const key = Buffer.alloc(32, 7).toString('base64')

// Exercise the real selection lookup and save handler; only the dialog/API and
// unrelated form-loading effects are stubbed. The prompt spy simulates editing
// the initial value before confirming.
//
// Saving a preset uses the same create-response contract as submitBuild (the
// preset payload is exactly PRESET_FIELDS + platform/version/app_name), so run
// the real snapshot/report/applyServerFieldErrors slices here rather than a
// fixture copy: a rejected save must reach the same inline/ARIA pipeline.
function presetSaveFixture() {
  const calls = { prompts: [], payloads: [], refreshes: 0, focused: [], scrolled: [] }
  const logs = []
  const context = {
    reactive, ref, computed, nextTick, watch, atob, btoa, URL, T: value => value,
    PRESET_FIELDS,
    form: reactive(formState()),
    formRef: ref(null),
    activeTab: ref('client'), FIELD_TAB,
    serverConfigDefaults: reactive({ key: '' }),
    document: { getElementById: () => null },
    isAdminApiError,
    presetPasswordClearIntent: ref(false),
    submitting: ref(false),
    FORM_DEFAULTS,
    preparePresetDraft,
    markDraftClean: () => { calls.clean = (calls.clean || 0) + 1 },
    confirmDraftReplacement: async () => true,
    dirty: ref(false),
    useUnsavedChanges: () => ({ allowLeave: async () => true }),
    onBeforeRouteLeave: () => {},
    ElMessageBox: { confirm: async () => true, prompt: async (message, title, options) => {
      calls.prompts.push({ message, title, options })
      return { value: context.editedName ?? options.inputValue ?? '' }
    } },
    ElMessage: { success: () => {}, error: () => { calls.invalid = (calls.invalid || 0) + 1 } },
    createPreset: async payload => { calls.payloads.push(payload) },
    removePreset: async () => {},
    loadPresets: async () => { calls.refreshes++ },
    loadPresetIntoForm: preset => { context.api.selectedPresetId.value = preset.id; context.api.presetChoice.value = preset.id },
    resetForm: () => { context.api.selectedPresetId.value = null; context.api.presetChoice.value = null },
    fetchServerAddresses: async () => ({ data: { addresses: [] } }),
    console: { error: (...args) => logs.push(args) },
    logs,
  }
  vm.createContext(context)
  vm.runInContext(ts(
    between('    const requiredFieldNames', '    const useServerKey') +
    between('    const useServerKey', '    const isFieldInvalid') +
    between('    const isFieldInvalid', '    const resetFormFields') +
    between('    const requestGenerations: Record<string, number> = Object.create(null)', '    // при silent=true') +
    between('    const presets = ref<PresetRow[]>([])', '    const clearSavedPresetPassword') +
    between('    const onPresetSelect', '    const submitBuild') + `
    lifecycleGuard.mounted = true;
    globalThis.api = { presets, selectedPresetId, presetChoice, onPresetSelect, saveCurrentAsPreset, deletePreset, switchingPreset,
      form, rules, requiredFieldSet, invalidFields, serverFieldErrors,
      serverFieldError, serverFieldMessage, applyServerFieldErrors,
      snapshotSubmittedFields, isSubmittedSnapshotCurrent, reportCreateBuildFailure,
      isFieldInvalid, isRequiredField, clearFieldError, syncFieldAria,
      onApproveModeChange, onHideConnectionManagementChange, onPlatformChange,
      lifecycleGuard };
  `), context)
  context.api.presets.value = [
    { id: 1, name: 'First preset', has_permanent_password: true },
    { id: 2, name: 'Second preset' },
  ]
  context.calls = calls
  return context
}

test('Save preset initially fills the selected preset name', async () => {
  const ctx = presetSaveFixture()
  ctx.api.presetChoice.value = 1
  await ctx.api.onPresetSelect(1)
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.calls.prompts[0].options.inputValue, 'First preset')
  assert.equal(ctx.calls.payloads[0].name, 'First preset')
  assert.equal(ctx.calls.payloads[0].preserve_permanent_password, true)
})

test('Save preset reads the latest selection and clears the initial name after deselection', async () => {
  const ctx = presetSaveFixture()
  for (const id of [1, 2, null]) {
    ctx.api.presetChoice.value = id
    await ctx.api.onPresetSelect(id)
    await ctx.api.saveCurrentAsPreset()
  }
  assert.deepEqual(ctx.calls.prompts.map(call => call.options.inputValue), ['First preset', 'Second preset', ''])
  assert.deepEqual(ctx.calls.payloads.map(payload => payload.name), ['First preset', 'Second preset'])
})

test('the editable prompt result remains the save name and preserves the payload shape', async () => {
  const ctx = presetSaveFixture()
  ctx.api.selectedPresetId.value = 1
  ctx.editedName = 'User edited name'
  await ctx.api.saveCurrentAsPreset()
  const payload = ctx.calls.payloads[0]
  assert.equal(ctx.calls.prompts[0].options.inputValue, 'First preset')
  assert.equal(payload.name, 'User edited name')
  assert.equal(payload.platform, ctx.form.platform)
  assert.equal(payload.version, ctx.form.version)
  assert.equal(payload.app_name, ctx.form.app_name)
  assert.equal(payload.preserve_permanent_password, false, 'password preservation still uses the confirmed name')
  assert.deepEqual(JSON.parse(payload.custom_json), Object.fromEntries(PRESET_FIELDS.map(field => [field, ctx.form[field]])))
  assert.deepEqual(Object.keys(payload).sort(), ['app_name', 'custom_json', 'name', 'platform', 'preserve_permanent_password', 'version'])
  assert.equal(ctx.calls.refreshes, 1)
})

test('without a selection Save preset keeps the blank editable new-preset prompt', async () => {
  const ctx = presetSaveFixture()
  ctx.editedName = 'New preset'
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.calls.prompts[0].options.inputValue ?? '', '')
  assert.equal(ctx.calls.prompts[0].options.inputPlaceholder, 'My Preset')
  assert.equal(ctx.calls.payloads[0].name, 'New preset')
  assert.equal(ctx.calls.payloads[0].preserve_permanent_password, false)
})

test('the custom_preset create wrapper surfaces the bounded server message', () => {
  const api = readFileSync(new URL('../src/api/client.ts', import.meta.url), 'utf8')
  const impl = api.match(/export const customPresetCreate = [\s\S]*?\n\n/)
  assert.ok(impl, 'customPresetCreate must exist in api/client.ts')
  assert.match(impl[0], /'\/admin\/custom_preset\/create'/)
  assert.match(impl[0], /useServerErrorMessage: true/,
    'a rejected preset save must toast the server envelope message, not the raw HTTP text')
})

test('a rejected preset save maps pass_approve_mode/incompatible to the inline/ARIA pipeline', async () => {
  const ctx = presetSaveFixture()
  ctx.editedName = 'Preset with hide_cm'
  ctx.form.hide_cm = true
  ctx.form.permanent_password = 'secret'
  ctx.form.pass_approve_mode = 'password-click' // FORM_DEFAULTS, not the required 'password'
  const attributes = {}
  ctx.document = { getElementById: id => id === 'custom-client-pass_approve_mode-input' ? {
    setAttribute: (name, value) => { attributes[name] = value },
    removeAttribute: name => { delete attributes[name] },
    focus: () => { ctx.calls.focused.push(id) },
  } : null }
  ctx.formRef.value = {
    validate: async () => true,
    fields: [{ prop: 'pass_approve_mode', $el: { querySelector: () => null } }],
    scrollToField: field => { ctx.calls.scrolled.push(field) },
  }
  ctx.createPreset = async payload => {
    ctx.calls.payloads.push(payload)
    throw staleCreateError([{ field: 'pass_approve_mode', code: 'incompatible' }])
  }
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.calls.payloads.length, 1, 'the save must still send the preset payload')
  assert.equal(ctx.logs.length, 0, 'a rejected preset save must not log the raw request error')
  assert.equal(ctx.api.serverFieldError('pass_approve_mode'), 'CustomClientPassApproveModeIncompatible')
  assert.equal(ctx.api.isFieldInvalid('pass_approve_mode'), true)
  await ctx.api.syncFieldAria()
  assert.equal(attributes['aria-invalid'], 'true')
  assert.equal(attributes['aria-describedby'], 'custom-client-pass_approve_mode-error')
  assert.deepEqual(ctx.calls.scrolled, ['pass_approve_mode'])
  assert.deepEqual(ctx.calls.focused, ['custom-client-pass_approve_mode-input'])
})

test('a stale preset-save rejection is not applied after the approve mode is fixed in flight', async () => {
  const ctx = presetSaveFixture()
  ctx.editedName = 'Preset with hide_cm'
  ctx.form.hide_cm = true
  ctx.form.permanent_password = 'secret'
  ctx.form.pass_approve_mode = 'password-click'
  let rejectCreate
  let createStarted
  const started = new Promise(resolve => { createStarted = resolve })
  ctx.createPreset = async payload => {
    ctx.calls.payloads.push(payload)
    createStarted()
    return new Promise((resolve, reject) => { rejectCreate = reject })
  }
  const pending = ctx.api.saveCurrentAsPreset()
  await started
  ctx.form.pass_approve_mode = 'password' // fixed while the save is in flight
  rejectCreate(staleCreateError([{ field: 'pass_approve_mode', code: 'incompatible' }]))
  await pending
  assert.equal(ctx.api.serverFieldError('pass_approve_mode'), '',
    'the stale response must not land on the fixed value')
  assert.equal(ctx.api.isFieldInvalid('pass_approve_mode'), false)
  assert.equal(ctx.logs.length, 0, 'a dropped stale response is expected and must not be logged')
})

test('after the approve mode is fixed the preset save succeeds and refreshes', async () => {
  const ctx = presetSaveFixture()
  ctx.editedName = 'Preset with hide_cm'
  ctx.form.hide_cm = true
  ctx.form.permanent_password = 'secret'
  ctx.form.pass_approve_mode = 'password-click'
  let attempt = 0
  ctx.createPreset = async payload => {
    ctx.calls.payloads.push(payload)
    attempt++
    if (attempt === 1) throw staleCreateError([{ field: 'pass_approve_mode', code: 'incompatible' }])
  }
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.api.isFieldInvalid('pass_approve_mode'), true)
  ctx.form.pass_approve_mode = 'password'
  ctx.api.onApproveModeChange()
  assert.equal(ctx.api.isFieldInvalid('pass_approve_mode'), false,
    'editing the approve mode clears the stale incompatibility')
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.calls.payloads.length, 2)
  assert.equal(ctx.calls.refreshes, 1, 'the successful retry must refresh the preset list')
})

test('cancelling the preset name prompt stays silent', async () => {
  const ctx = presetSaveFixture()
  ctx.ElMessageBox.prompt = async () => { throw 'cancel' }
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.logs.length, 0, 'prompt cancellation is not a failure')
  assert.equal(ctx.calls.payloads.length, 0)
  assert.equal(ctx.calls.refreshes, 0)
  assert.deepEqual(Object.keys(ctx.api.serverFieldErrors.value), [])
})

// Fixture for the create-success path (F-D). It runs the same extracted SFC
// logic as `fixture` (so isSubmittedSnapshotCurrent/snapshotSubmittedFields are
// the real implementation), plus submitBuild's own body, with the request layer
// stubbed so the post-await side effects can be observed via spies.
function successFixture(platform = 'linux') {
  const calls = { resetForm: 0, loadBuilds: 0, success: 0 }
  const context = {
    reactive, ref, computed, nextTick, watch, atob, btoa, URL, T: value => value,
    form: reactive(formState(platform)), formRef: ref(null),
    activeTab: ref('client'), FIELD_TAB,
    serverConfigDefaults: reactive({ key: '' }),
    document: { getElementById: () => null },
    isAdminApiError, console: { error: () => {}, warn: () => {} },
    ElMessage: { success: () => { calls.success++ }, warning: () => {}, error: () => {} },
    create: async () => ({ data: {} }),
    submitting: ref(false),
    savingPreset: ref(false),
    switchingPreset: ref(false),
    selectedPresetId: ref(null),
    versionsState: ref('ready'),
    productionPlatformReady: computed(() => true),
    validateBuildForm: async () => true,
    resetForm: () => { calls.resetForm++ },
    loadBuilds: () => { calls.loadBuilds++ },
    PRESET_FIELDS,
  }
  vm.createContext(context)
  vm.runInContext(ts(between('    const requiredFieldNames', '    const useServerKey') +
    between('    const useServerKey', '    const isFieldInvalid') +
    between('    const isFieldInvalid', '    const validateBuildForm') +
    between('    const submitBuild = async () => {', '\n    const deleteBuild') + `
    globalThis.api = { submitBuild, snapshotSubmittedFields, isSubmittedSnapshotCurrent, form };
  `), context)
  context.calls = calls
  return context
}

test('create success with an in-flight edit keeps the form and still refreshes the list', async () => {
  // F-D race (success path): the form stays editable during the request. If the
  // user changes a field while create is in flight, the success handler must not
  // silently discard those edits, but it must still surface the created build.
  const ctx = successFixture('linux')
  ctx.form.key = 'submitted-key'
  let releaseCreate
  let createStarted
  const started = new Promise((resolve) => { createStarted = resolve })
  ctx.create = () => {
    createStarted() // the snapshot was already captured synchronously before this
    return new Promise((resolve) => { releaseCreate = resolve })
  }
  const pending = ctx.api.submitBuild()
  await started
  ctx.form.key = 'edited-while-in-flight'
  releaseCreate()
  await pending
  assert.equal(ctx.form.key, 'edited-while-in-flight', 'the in-flight edit must be preserved')
  assert.equal(ctx.calls.resetForm, 0, 'resetForm must not run when the submitted snapshot is stale')
  assert.equal(ctx.calls.loadBuilds, 1, 'the created build must still appear in the list')
})

test('create success with an unchanged form resets the form and refreshes the list', async () => {
  const ctx = successFixture('linux')
  ctx.form.key = 'submitted-key'
  await ctx.api.submitBuild()
  assert.equal(ctx.calls.resetForm, 1, 'an unchanged form is reset after a successful create')
  assert.equal(ctx.calls.loadBuilds, 1, 'the created build must appear in the list')
})

test('submitBuild sends preset_id only while a preset is selected', async () => {
  // Source-preset provenance: a loaded preset is submitted as its id so the
  // server can snapshot the preset name onto the build record at create time.
  // Without a selection the field is omitted and the build is a "—" row.
  const payloads = []
  const capture = (ctx) => {
    ctx.create = async (payload) => { payloads.push(payload); return { data: {} } }
  }
  const withPreset = successFixture('linux')
  capture(withPreset)
  withPreset.selectedPresetId.value = 3
  await withPreset.api.submitBuild()
  assert.equal(payloads[0].preset_id, 3, 'a loaded preset id must be sent as source provenance')

  const withoutPreset = successFixture('linux')
  capture(withoutPreset)
  await withoutPreset.api.submitBuild()
  assert.equal('preset_id' in payloads[1], false, 'a preset-less create must omit preset_id')
})

test('Build History shows source-preset provenance with a dash fallback', () => {
  assert.match(sfc, /\{ label: T\('PresetTemplate'\), minWidth: 140, slot: 'preset' \}/)
  const cell = between('        <template #preset="{ row }">', '</template>')
  assert.match(cell, /row\.preset_name \|\| '—'/)
  // The column label is localized in every shipped locale.
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const messages = JSON.parse(readFileSync(new URL(`../src/utils/i18n/${lang}.json`, import.meta.url), 'utf8'))
    assert.equal(typeof messages.PresetTemplate?.One, 'string', `${lang} must define PresetTemplate`)
  }
})

test('a change to a requirement input (platform) also keeps the form on success', () => {
  // isSubmittedSnapshotCurrent reuses the error path's requirement-input rule:
  // platform/hide_cm decide which fields the server requires, so a change to
  // either invalidates the whole snapshot even if the displayable values match.
  const ctx = successFixture('linux')
  ctx.form.key = 'submitted-key'
  const snapshot = ctx.api.snapshotSubmittedFields()
  assert.equal(ctx.api.isSubmittedSnapshotCurrent(snapshot), true)
  ctx.form.platform = 'windows'
  assert.equal(ctx.api.isSubmittedSnapshotCurrent(snapshot), false)
})

test('the stale guard treats a preset switch as an in-flight edit', () => {
  // The preset selection is part of the submitted state: the create carries its
  // preset_id provenance, so a switch must invalidate the guard match even when
  // no form value and no requirement input changed.
  const ctx = successFixture('linux')
  ctx.form.key = 'submitted-key'
  ctx.selectedPresetId.value = 1
  const snapshot = ctx.api.snapshotSubmittedFields()
  assert.equal(snapshot.presetId, 1, 'the snapshot must capture the preset selection')
  assert.equal(ctx.api.isSubmittedSnapshotCurrent(snapshot), true)
  ctx.selectedPresetId.value = 2 // equal-config preset: identical form values
  assert.equal(ctx.api.isSubmittedSnapshotCurrent(snapshot), false)
})

test('switching to an equal-config preset while create is pending keeps the newer selection', async () => {
  // OCR regression: with the guard comparing only PRESET_FIELDS + record fields,
  // a preset switch with identical config passed the guard and resetForm()
  // cleared the NEWER selectedPresetId, so the next build silently lost its
  // preset provenance. The switch is now an in-flight edit like any other.
  const ctx = successFixture('linux')
  ctx.form.key = 'submitted-key'
  ctx.selectedPresetId.value = 1
  let releaseCreate
  let createStarted
  const started = new Promise((resolve) => { createStarted = resolve })
  ctx.create = () => {
    createStarted()
    return new Promise((resolve) => { releaseCreate = resolve })
  }
  const pending = ctx.api.submitBuild()
  await started
  ctx.selectedPresetId.value = 2 // switch to a different preset, same config
  releaseCreate()
  await pending
  assert.equal(ctx.selectedPresetId.value, 2, 'the newer preset selection must survive the create')
  assert.equal(ctx.calls.resetForm, 0, 'resetForm must not clear a selection made in flight')
  assert.equal(ctx.calls.loadBuilds, 1, 'the created build must still appear in the list')
})

test('an unchanged preset selection still resets the form after a successful create', async () => {
  // Positive control for the preset-aware guard: a selection that did not change
  // is not an in-flight edit, so the normal reset still runs.
  const ctx = successFixture('linux')
  ctx.form.key = 'submitted-key'
  ctx.selectedPresetId.value = 1
  let releaseCreate
  let createStarted
  const started = new Promise((resolve) => { createStarted = resolve })
  ctx.create = () => {
    createStarted()
    return new Promise((resolve) => { releaseCreate = resolve })
  }
  const pending = ctx.api.submitBuild()
  await started
  releaseCreate()
  await pending
  assert.equal(ctx.calls.resetForm, 1, 'an unchanged selection still resets after success')
  assert.equal(ctx.calls.loadBuilds, 1, 'the created build must appear in the list')
})

test('an in-flight edit to an optional submitted field keeps the form on success', async () => {
  // F-D regression: submitBuild serializes all of PRESET_FIELDS (not just the
  // required ones), so an edit to ANY sent field during the request must block
  // the success-path resetForm. Sol reproduced company_name/enable_audio/
  // app_icon_url edits being silently discarded. The successFixture now uses the
  // real PRESET_FIELDS so this test would fail against the old narrow guard.
  const cases = [
    ['company_name', 'edited-company'], // string, PRESET_FIELDS, not required
    ['enable_audio', false], // boolean, PRESET_FIELDS, not required
    ['app_icon_url', '/upload/2026/in-flight.png'], // async-upload result field
  ]
  for (const [field, edited] of cases) {
    const ctx = successFixture('linux')
    ctx.form.key = 'submitted-key'
    let releaseCreate
    let createStarted
    const started = new Promise((resolve) => { createStarted = resolve })
    ctx.create = () => {
      createStarted()
      return new Promise((resolve) => { releaseCreate = resolve })
    }
    const pending = ctx.api.submitBuild()
    await started
    ctx.form[field] = edited // edit while create is in flight
    releaseCreate()
    await pending
    assert.equal(ctx.form[field], edited, `${field}: the in-flight edit must be preserved`)
    assert.equal(ctx.calls.resetForm, 0, `${field}: resetForm must not run for an optional submitted edit`)
    assert.equal(ctx.calls.loadBuilds, 1, `${field}: the created build must still appear in the list`)
  }
})

test('a snapshot covers every submitted field, including ones outside requiredFieldNames', () => {
  // The guard must account for the whole create payload. If a future field is
  // added to PRESET_FIELDS or the record columns and not snapshotted, this fails.
  const ctx = successFixture('linux')
  const expected = new Set([...PRESET_FIELDS, 'platform', 'version', 'app_name'])
  const snapshot = ctx.api.snapshotSubmittedFields()
  assert.deepEqual(new Set(Object.keys(snapshot.values)), expected)
  for (const field of ['company_name', 'enable_audio', 'app_icon_url', 'platform', 'version', 'app_name']) {
    assert.ok(field in snapshot.values, `snapshot must capture the submitted ${field}`)
  }
  // Every displayable field the error path reasons about survives the widening.
  for (const field of ['platform', 'version', 'app_name', 'server_ip', 'key', 'api_server', 'relay_server', 'permanent_password']) {
    assert.ok(field in snapshot.values, `required field ${field} must remain in the snapshot`)
  }
})

test('every snapshotted submitted field is a primitive value', () => {
  // The guard compares with strict equality; an object/array field would compare
  // by reference and break the staleness rule. All form fields are primitives.
  const ctx = successFixture('windows')
  for (const [field, value] of Object.entries(ctx.api.snapshotSubmittedFields().values)) {
    assert.equal(
      value === null || ['string', 'boolean', 'number'].includes(typeof value), true,
      `${field} must hold a primitive, got ${typeof value}`,
    )
  }
})

test('the success-path guard actually covers the width of the create payload', () => {
  // Negative control: the old implementation compared only requiredFieldNames,
  // which is narrower than what submitBuild sends. Assert the guard is driven by
  // the submitted payload, not by the required set.
  const guard = between('    const isSubmittedSnapshotCurrent', '    // Classify a build-create or preset-save failure')
  assert.equal(guard.includes('requiredFieldNames.every'), false, 'the guard must not be limited to requiredFieldNames')
  assert.match(guard, /Object\.keys\(snapshot\.values\)\.every/)
  const snapshotFn = between('    const snapshotSubmittedFields', '    // True when the live form')
  assert.equal(snapshotFn.includes('for (const field of requiredFieldNames)'), false)
  assert.match(snapshotFn, /submittedFieldNames\(\)/)
})

test('form has no local IPv4/IPv6/host/URL/key format parsers', () => {
  for (const removed of ['isValidIpv6', 'isValidIpv4', 'isValidHost', 'isValidEndpointFormat',
    'isValidApiServerFormat', 'isValidPublicKeyFormat', 'formatValidators', 'formatCheckedFields',
    'isFieldFormatInvalid']) {
    assert.equal(sfc.includes(removed), false, `stale local validator remains: ${removed}`)
  }
})

test('server field errors map to localized per-field messages and invalidFields', async () => {
  const ctx = fixture('windows')
  const applied = await ctx.api.applyServerFieldErrors([
    { field: 'server_ip', code: 'invalid_endpoint' },
    { field: 'key', code: 'required' },
    { field: 'api_server', code: 'invalid_format' },
    { field: 'download_url', code: 'invalid_format' },
    { field: 'company_name', code: 'invalid_format' },
  ])
  assert.equal(applied, true)
  // `required` reuses the existing per-field required key.
  assert.equal(ctx.api.serverFieldError('key'), 'CustomClientKeyRequired')
  assert.equal(ctx.api.serverFieldError('server_ip'), 'CustomClientHostInvalidFormat')
  assert.equal(ctx.api.serverFieldError('api_server'), 'CustomClientApiServerInvalidFormat')
  assert.equal(ctx.api.serverFieldError('download_url'), 'CustomClientDownloadUrlInvalidFormat')
  // company_name (optional, not locally required) maps its server length-cap code
  // to the same inline error channel as the URL branding fields.
  assert.equal(ctx.api.serverFieldError('company_name'), 'CustomClientCompanyNameInvalidFormat')
  // invalidFields follows the existing highlight/ARIA schema.
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value).sort(), ['api_server', 'company_name', 'download_url', 'key', 'server_ip'])
  assert.equal(ctx.api.isFieldInvalid('server_ip'), true)
})

test('an active image-upload error is preserved by validateBuildForm and blocks submit', async () => {
  // F-1: validateBuildForm wipes serverFieldErrors/invalidFields before
  // formRef.validate, but image fields are optional with no rules and the
  // create response carries no per-field codes for them, so a client-side
  // guard error (e.g. >5 MB / non-PNG / non-square icon) would be dropped at
  // submit and the build would proceed with the rejected/old branding value.
  // The real implementation must keep the inline error visible, block submit,
  // and self-clear once the user fixes or edits the field (applyUploadFieldError
  // consumers clear the error on a new attempt or on input).
  const ctx = fixture('windows')
  ctx.formRef.value = { validate: async () => true, fields: [], scrollToField: () => {} }
  ctx.api.applyUploadFieldError('app_icon_url', 'ImageFieldSizeError')
  const ok = await ctx.api.validateBuildForm()
  assert.equal(ok, false, 'submit must stay blocked while an image-upload error is active')
  assert.equal(ctx.api.serverFieldError('app_icon_url'), 'ImageFieldSizeError', 'inline error must remain displayed at submit')
  assert.equal(ctx.api.isFieldInvalid('app_icon_url'), true, 'ARIA must keep the field marked invalid')
  // Once the field is fixed (uploadImage/input clears the error), submit passes
  // and the plain wipe still clears every remaining error map.
  ctx.api.clearFieldError('app_icon_url')
  assert.equal(await ctx.api.validateBuildForm(), true)
  assert.equal(ctx.api.serverFieldError('app_icon_url'), '')
  assert.deepEqual(Object.keys(ctx.api.serverFieldErrors.value), [])
})

test('a hide_cm/approve-mode conflict blocks submit locally with the inline incompatibility', async () => {
  // The server owns the rule that hide_cm requires pass_approve_mode ===
  // 'password' (ValidateHiddenConnectionManagement). No local rule covers that
  // pair, so without a submit guard formRef.validate passes (the form's default
  // is 'password-click'), the create is sent, and the server rejects it after a
  // wasted round trip while the inline error blips away. Reproduce the exact
  // conflict: the guard must block locally and (re)surface the same inline
  // message the change handlers use, without switching the approve mode.
  const ctx = fixture('linux')
  ctx.formRef.value = { validate: async () => true, fields: [], scrollToField: () => {} }
  ctx.form.hide_cm = true
  ctx.form.pass_approve_mode = 'password-click' // FORM_DEFAULTS value, not 'password'
  const ok = await ctx.api.validateBuildForm()
  assert.equal(ok, false, 'submit must be blocked while hide_cm conflicts with the approve mode')
  assert.equal(ctx.api.serverFieldError('pass_approve_mode'), 'CustomClientPassApproveModeIncompatible',
    'the existing inline incompatibility must be (re)surfaced')
  assert.equal(ctx.api.isFieldInvalid('pass_approve_mode'), true, 'ARIA must mark the field invalid')
  // The guard only blocks; it must never pick a mode for the user.
  assert.equal(ctx.form.pass_approve_mode, 'password-click', 'approve mode must not be switched automatically')
  // No request can be dispatched while validateBuildForm returns false: submitBuild
  // returns before create on a failed validation.
  const submit = between('    const submitBuild = async () => {', '\n    const deleteBuild')
  assert.match(submit, /if \(!await validateBuildForm\(\)\) return/, 'submit must never reach create after a blocked validation')
})

test('submit proceeds when hide_cm is combined with the password approve mode', async () => {
  const ctx = fixture('linux')
  ctx.formRef.value = { validate: async () => true, fields: [], scrollToField: () => {} }
  ctx.form.hide_cm = true
  ctx.form.pass_approve_mode = 'password'
  assert.equal(await ctx.api.validateBuildForm(), true, 'a compatible combination must still submit')
  assert.equal(ctx.api.serverFieldError('pass_approve_mode'), '')
})

test('a non-password approve mode without hide_cm still submits and the wipe clears a stale error', async () => {
  // Negative control: the conflict exists only while hide_cm is set, so the very
  // common 'password-click'/'password' mode with hide_cm off must keep submitting,
  // and the existing plain wipe must still clear a stale incompatibility.
  const ctx = fixture('linux')
  ctx.formRef.value = { validate: async () => true, fields: [], scrollToField: () => {} }
  ctx.form.hide_cm = false
  ctx.form.pass_approve_mode = 'password-click'
  ctx.api.serverFieldErrors.value = { pass_approve_mode: 'CustomClientPassApproveModeIncompatible' }
  ctx.api.invalidFields.value = { pass_approve_mode: ['CustomClientPassApproveModeIncompatible'] }
  assert.equal(await ctx.api.validateBuildForm(), true, 'hide_cm off is not a conflict')
  assert.equal(ctx.api.serverFieldError('pass_approve_mode'), '', 'the plain wipe still clears stale server errors')
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value), [])
})

test('unknown or non-displayable server fields are ignored', async () => {
  const ctx = fixture('windows')
  const applied = await ctx.api.applyServerFieldErrors([
    { field: 'android_app_id', code: 'invalid_format' },
    { field: '__internal', code: 'required' },
  ])
  assert.equal(applied, false)
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value), [])
})

test('stale response after a field edit is not applied to the newer value', async () => {
  // F-B race: the request snapshots the submitted values; the user edits a field
  // while the HTTP request is in flight; the late error must not land on the new
  // value.
  const ctx = fixture('linux')
  ctx.form.key = 'edited-by-user'
  const snapshot = ctx.api.snapshotSubmittedFields() // key = 'edited-by-user'
  ctx.form.key = 'user-typed-something-else' // edit while request is in flight
  const applied = await ctx.api.applyServerFieldErrors([{ field: 'key', code: 'invalid_format' }], snapshot)
  assert.equal(applied, false)
  assert.deepEqual(Object.keys(ctx.api.serverFieldErrors.value), [])
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value), [])
})

test('response with an unchanged field is applied', async () => {
  const ctx = fixture('linux')
  ctx.form.key = 'submitted-value'
  const snapshot = ctx.api.snapshotSubmittedFields()
  const applied = await ctx.api.applyServerFieldErrors([{ field: 'key', code: 'invalid_format' }], snapshot)
  assert.equal(applied, true)
  assert.equal(ctx.api.serverFieldError('key'), 'CustomClientKeyInvalidFormat')
  assert.equal(ctx.api.isFieldInvalid('key'), true)
})

test('platform change invalidates a stale response entirely', async () => {
  const ctx = fixture('linux')
  ctx.form.key = 'submitted-value'
  const snapshot = ctx.api.snapshotSubmittedFields()
  ctx.form.platform = 'windows' // platform rules changed while in flight
  const applied = await ctx.api.applyServerFieldErrors([{ field: 'key', code: 'required' }], snapshot)
  assert.equal(applied, false)
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value), [])
})

test('hide_cm change invalidates a stale response entirely', async () => {
  // F-B (follow-up): the server requirement set also depends on hide_cm
  // (permanent_password is required when hide_cm is true), so toggling it while
  // the create request is in flight must invalidate the response just like a
  // platform change.
  const ctx = fixture('linux')
  ctx.form.hide_cm = false
  const snapshot = ctx.api.snapshotSubmittedFields()
  assert.equal(snapshot.hide_cm, false)
  ctx.form.hide_cm = true // requirement set changed while in flight
  const applied = await ctx.api.applyServerFieldErrors(
    [{ field: 'permanent_password', code: 'required' }], snapshot)
  assert.equal(applied, false)
  assert.deepEqual(Object.keys(ctx.api.serverFieldErrors.value), [])
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value), [])
})

test('a partially-stale response applies only the still-unchanged fields', async () => {
  const ctx = fixture('linux')
  ctx.form.key = 'submitted-key'
  ctx.form.app_name = 'submitted-app'
  const snapshot = ctx.api.snapshotSubmittedFields()
  ctx.form.key = 'edited-key' // only key changed
  const applied = await ctx.api.applyServerFieldErrors([
    { field: 'key', code: 'invalid_format' },
    { field: 'app_name', code: 'required' },
  ], snapshot)
  assert.equal(applied, true)
  assert.equal(ctx.api.isFieldInvalid('key'), false)
  assert.equal(ctx.api.isFieldInvalid('app_name'), true)
})

test('without a snapshot the response is applied to the current state', async () => {
  // Legacy/test callers that do not track submit state keep the previous behavior.
  const ctx = fixture('linux')
  const applied = await ctx.api.applyServerFieldErrors([{ field: 'key', code: 'required' }])
  assert.equal(applied, true)
  assert.equal(ctx.api.serverFieldError('key'), 'CustomClientKeyRequired')
})

test('submitBuild wires the bounded create-failure reporter with the snapshot', () => {
  const submit = between('    const submitBuild = async () => {', '\n    const deleteBuild')
  assert.match(submit, /snapshotSubmittedFields\(\)/, 'submitBuild must snapshot the submitted values')
  assert.match(submit, /reportCreateBuildFailure\(e,\s*submittedSnapshot\)/, 'the catch must delegate to the bounded reporter')
  assert.equal(submit.includes('console.error(e)'), false, 'submitBuild must not log the raw error object')
})

// Build the 400 rejection shape of the admin client while retaining the
// submitted body and the api-token header under config, so a raw-object log
// would leak them.
const staleCreateError = (fields) => Object.assign(
  new Error('Request failed with status code 400'),
  {
    isAdminApiError: true,
    code: 'ERR_BAD_REQUEST',
    response: { status: 400, data: { code: 101, data: { fields } } },
    config: { data: JSON.stringify({ permanent_password: 'DUMMY_PASSWORD', key: 'DUMMY_KEY' }), headers: { 'api-token': 'DUMMY_TOKEN' } },
  },
)
const serializedLogs = (logs) => logs
  .map(args => args.map(value => {
    if (typeof value === 'string') return value
    try { return JSON.stringify(value) } catch { return String(value) }
  }).join(' '))
  .join('\n')

test('a stale create response never logs the raw request error (no secret leak)', async () => {
  const ctx = fixture('linux')
  ctx.form.key = 'submitted-key'
  const snapshot = ctx.api.snapshotSubmittedFields()
  ctx.form.key = 'edited-while-in-flight' // F-B: the response is now stale
  const error = staleCreateError([{ field: 'key', code: 'required' }])
  await ctx.api.reportCreateBuildFailure(error, snapshot)
  assert.equal(ctx.logs.length, 0, 'a stale, already-handled response must not be logged')
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value), [], 'the stale response is dropped')
})

test('a 400 field-error response for the unchanged form is handled, not logged', async () => {
  const ctx = fixture('linux')
  ctx.form.key = 'submitted-key'
  const snapshot = ctx.api.snapshotSubmittedFields()
  const error = staleCreateError([{ field: 'key', code: 'required' }])
  await ctx.api.reportCreateBuildFailure(error, snapshot)
  assert.equal(ctx.logs.length, 0, 'expected per-field validation failures are not logged')
  assert.equal(ctx.api.isFieldInvalid('key'), true, 'the server reason is still rendered')
})

test('a transport/network failure is treated as interceptor-handled and not logged', async () => {
  const ctx = fixture('linux')
  const error = Object.assign(new Error('Network Error'), { isAdminApiError: true, code: 'ERR_NETWORK' })
  await ctx.api.reportCreateBuildFailure(error, ctx.api.snapshotSubmittedFields())
  assert.equal(ctx.logs.length, 0, 'the interceptor already surfaced the transport failure')
})

test('an unexpected error is logged only in a bounded form without the raw error object', async () => {
  const ctx = fixture('linux')
  const error = Object.assign(new Error('kaboom'), {
    config: { data: 'DUMMY_PASSWORD', headers: { 'api-token': 'DUMMY_TOKEN' } },
  })
  await ctx.api.reportCreateBuildFailure(error, ctx.api.snapshotSubmittedFields())
  assert.equal(ctx.logs.length, 1)
  assert.equal(ctx.logs[0][0], 'Custom client build request failed:')
  assert.equal(ctx.logs[0][1], 'kaboom')
  const rendered = serializedLogs(ctx.logs)
  assert.equal(rendered.includes('DUMMY_PASSWORD'), false, 'the request body must never be logged')
  assert.equal(rendered.includes('DUMMY_TOKEN'), false, 'the api-token must never be logged')
})

// A failed envelope is rejected as the raw body object, so an
// envelope create error carries no admin-client marker and may have data: null: the
// controller returns {code:101,message:'OperationFailed',data:null} for an
// expected create failure. The response interceptor has already toasted the
// bounded message, so this must be handled and never logged as unexpected.
// config is attached here only to prove nothing from it can leak.
const envelopeCreateError = (data) => Object.assign(
  { code: 101, message: 'OperationFailed', data },
  { config: { data: JSON.stringify({ permanent_password: 'DUMMY_PASSWORD', key: 'DUMMY_KEY' }), headers: { 'api-token': 'DUMMY_TOKEN' } } },
)

test('an interceptor-handled envelope error without fields is handled, not logged', async () => {
  const ctx = fixture('linux')
  const error = envelopeCreateError(null)
  await ctx.api.reportCreateBuildFailure(error, ctx.api.snapshotSubmittedFields())
  assert.equal(ctx.logs.length, 0, 'the interceptor already toasted the envelope; no extra log')
  const rendered = serializedLogs(ctx.logs)
  assert.equal(rendered.includes('DUMMY_PASSWORD'), false, 'the request body must never be logged')
  assert.equal(rendered.includes('DUMMY_TOKEN'), false, 'the api-token must never be logged')
})

test('an envelope error that carries data.fields still applies the server reasons', async () => {
  const ctx = fixture('linux')
  ctx.form.key = 'submitted-key'
  const snapshot = ctx.api.snapshotSubmittedFields()
  const error = envelopeCreateError({ fields: [{ field: 'key', code: 'required' }] })
  await ctx.api.reportCreateBuildFailure(error, snapshot)
  assert.equal(ctx.logs.length, 0, 'expected per-field envelope failures are not logged')
  assert.equal(ctx.api.isFieldInvalid('key'), true, 'the server reason is still rendered')
})

test('a zero code object is not misread as a handled envelope', async () => {
  const ctx = fixture('linux')
  await ctx.api.reportCreateBuildFailure(
    { code: 0, message: 'not a failure', data: null }, ctx.api.snapshotSubmittedFields())
  assert.equal(ctx.logs.length, 1, 'only a numeric nonzero envelope code counts as handled')
})

test('clearing a field removes both its server and local error state', () => {
  const ctx = fixture('windows')
  ctx.api.invalidFields.value = { key: ['CustomClientKeyRequired'] }
  ctx.api.serverFieldErrors.value = { key: 'CustomClientKeyRequired' }
  ctx.api.clearFieldError('key')
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value), [])
  assert.deepEqual(Object.keys(ctx.api.serverFieldErrors.value), [])
})

test('required policy matches the server contract per platform', () => {
  // platform/app_name/version + key are required everywhere; key is included
  // because this form's submit action dispatches the build and dispatch requires
  // a non-empty key on every platform (RequireDispatchPublicKey).
  for (const platform of ['windows', 'linux', 'android']) {
    const ctx = fixture(platform)
    assert.ok(ctx.api.isRequiredField('platform'), `${platform} platform required`)
    assert.ok(ctx.api.isRequiredField('version'), `${platform} version required`)
    assert.ok(ctx.api.isRequiredField('app_name'), `${platform} app_name required`)
    assert.ok(ctx.api.isRequiredField('key'), `${platform} key required`)
  }
  // Windows-only endpoint fields.
  const windows = fixture('windows')
  for (const field of ['server_ip', 'api_server', 'relay_server']) {
    assert.ok(windows.api.isRequiredField(field), `windows ${field} required`)
  }
  const linux = fixture('linux')
  for (const field of ['server_ip', 'api_server', 'relay_server']) {
    assert.equal(linux.api.isRequiredField(field), false, `linux ${field} optional`)
  }
})

test('rules only encode presence/required, never a local format validator', () => {
  for (const platform of ['windows', 'linux']) {
    const ctx = fixture(platform)
    for (const field of ['platform', 'version', 'app_name', 'key']) {
      const rules = ctx.api.rules.value[field] || []
      assert.ok(rules.some(rule => rule.required), `${platform} ${field} has a required rule`)
      assert.equal(rules.some(rule => rule.validator), false, `${platform} ${field} must not carry a format rule`)
    }
  }
})

test('required rules carry presence-only semantics (required + whitespace)', () => {
  const ctx = fixture('windows')
  const requiredRule = ctx.api.rules.value.key.find(rule => rule.required)
  assert.equal(requiredRule.whitespace, true)
  assert.equal(requiredRule.validator, undefined)
})

test('server-key action still uses exposed defaults and only checks presence', async () => {
  const ctx = fixture()
  ctx.serverConfigDefaults.key = key
  ctx.api.invalidFields.value = { key: ['CustomClientKeyInvalidFormat'] }
  ctx.api.serverFieldErrors.value = { key: 'CustomClientKeyRequired' }
  await ctx.api.useServerKey()
  assert.equal(ctx.form.key, key)
  assert.deepEqual(Object.keys(ctx.api.invalidFields.value), [])
  assert.deepEqual(Object.keys(ctx.api.serverFieldErrors.value), [])
  assert.match(sfc, /v-if="serverConfigDefaults.key"/)
  assert.match(sfc, /@click="useServerKey"/)
  const { descriptor } = parse(sfc)
  const script = compileScript(descriptor, { id: 'custom-client-regression' })
  const template = compileTemplate({ source: descriptor.template.content, filename: 'index.vue', id: 'custom-client-regression', compilerOptions: { bindingMetadata: script.bindings } })
  assert.deepEqual(template.errors, [])
  assert.match(between('    return {\n      form, formRef', '\n  },\n})'), /\bserverConfigDefaults,/) // setup return, not merely declaration
})

test('ARIA reflects server field errors without changing required policy', async () => {
  const ctx = fixture()
  const attributes = {}
  ctx.document = { getElementById: id => id === 'custom-client-server_ip-input' ? {
    setAttribute: (name, value) => { attributes[name] = value },
    removeAttribute: name => { delete attributes[name] },
  } : null }
  ctx.api.invalidFields.value = { server_ip: ['CustomClientHostInvalidFormat'] }
  await ctx.api.syncFieldAria()
  assert.equal(attributes['aria-required'], 'false')
  assert.equal(attributes['aria-invalid'], 'true')
  assert.equal(attributes['aria-describedby'], 'custom-client-server_ip-error')
  ctx.api.invalidFields.value = {}
  await ctx.api.syncFieldAria()
  assert.equal(attributes['aria-invalid'], 'false')
  assert.equal(attributes['aria-describedby'], undefined)
})

test('every displayable field binds the server error to its form item', () => {
  for (const field of ['platform', 'version', 'app_name', 'server_ip', 'key', 'api_server', 'relay_server',
    'permanent_password', 'pass_approve_mode', 'website_url', 'privacy_policy_url', 'download_url', 'company_name']) {
    // Both halves of the contract: `:error` renders the server message via the
    // form item's documented display source, and `prop` registers the item with
    // the form so focusFirstInvalid can reach it.
    assert.ok(
      sfc.includes(`serverFieldError('${field}')`),
      `field ${field} must bind :error to the server message`
    )
    assert.ok(
      sfc.includes(`prop="${field}"`),
      `field ${field} must register prop= on its form item`
    )
  }
})

test('company_name server error renders inline with its own localized message', () => {
  // The create response reports an over-length company_name as
  // {field, code: invalid_format} (api/service/custom_build_spec.go
  // validateCompanyName, exposed via structuredFieldNames). Like the URL
  // branding fields, the form must render it on the field itself, not only via
  // the generic interceptor toast.
  const item = formItemFragment('company_name')
  assert.match(item, /prop="company_name"/)
  assert.match(item, /:error="serverFieldError\('company_name'\) \|\| undefined"/)
  assert.match(item, /:id="fieldInputId\('company_name'\)"/)
  assert.match(item, /:aria-invalid="isFieldInvalid\('company_name'\)"/)
  assert.match(item, /@input="clearFieldError\('company_name'\)"/)
  assert.match(item, /<span :id="fieldErrorId\('company_name'\)" aria-live="polite">\{\{ error \}\}<\/span>/)
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const messages = JSON.parse(readFileSync(new URL(`../src/utils/i18n/${lang}.json`, import.meta.url), 'utf8'))
    assert.equal(typeof messages.CustomClientCompanyNameInvalidFormat?.One, 'string', `${lang} must define CustomClientCompanyNameInvalidFormat`)
  }
})

test('server still rejects/accepts the #69 IPv6 and URL cases (Go authority)', () => {
  const service = readFileSync(new URL('../../api/service/custom_build_spec.go', import.meta.url), 'utf8')
  const endpointService = readFileSync(new URL('../../api/service/endpoint.go', import.meta.url), 'utf8')
  const goFunction = (source, name) => {
    const match = source.match(new RegExp(`func ${name}\\([^]*?\\n\\}`))
    assert.ok(match, `missing Go function ${name}`)
    return match[0]
  }
  const goErrorVar = (source, name) => {
    const match = source.match(new RegExp(`\\b${name}\\s*=\\s*errors\\.New\\([^)]*\\)`))
    assert.ok(match, `missing Go error var ${name}`)
    return `var ${match[0]}`
  }
  const dir = mkdtempSync(join(process.env.TMPDIR || tmpdir(), 'deskforge-validator-'))
  try {
    writeFileSync(join(dir, 'main.go'), `package main
import ("encoding/json"; "errors"; "fmt"; "net"; "net/netip"; "net/url"; "strconv"; "strings"; "unicode"; "os")
${goFunction(service, 'validateEndpoint')}
${goFunction(service, 'validateHost')}
${goFunction(service, 'validateAPIURL')}
${goFunction(endpointService, 'validateEndpointAddress')}
${goFunction(endpointService, 'validateEndpointPort')}
${goFunction(endpointService, 'matchesNativeIPv6Literal')}
${goErrorVar(endpointService, 'errEndpointInvalid')}
${goErrorVar(endpointService, 'errEndpointPort')}
func main() {
  var input map[string][]string
  if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil { panic(err) }
  output := map[string][]bool{}
  for _, value := range input["endpoints"] { output["endpoints"] = append(output["endpoints"], validateEndpoint("server_ip", value) == nil) }
  for _, value := range input["urls"] { output["urls"] = append(output["urls"], validateAPIURL("api_server", value) == nil) }
  _ = fmt.Sprint
  _ = net.ParseIP
  _ = netip.ParseAddr
  _ = url.Parse
  _ = strconv.Itoa
  _ = strings.TrimSpace
  _ = unicode.IsSpace
  if err := json.NewEncoder(os.Stdout).Encode(output); err != nil { panic(err) }
}`)
    const endpoints = ['1:2:3:4:5:6:7::8', '1.2.3.4::1', '1:2:3:4:5:6:1.2.3.4']
    const urls = [
      'http://host\\path', 'http:///host', 'http://ho%41st', 'http://host:65536',
      'http://[fe80::1%25eth0]:80',
      'http://[fe80::1%25eth0]:21114/rustdesk?tenant=one',
      'https://api.example.com:/rustdesk?tenant=one',
    ]
    const result = spawnSync('go', ['run', join(dir, 'main.go')], {
      input: JSON.stringify({ endpoints, urls }), encoding: 'utf8',
      env: { ...process.env, GOWORK: 'off' },
    })
    assert.equal(result.status, 0, result.stderr)
    const go = JSON.parse(result.stdout)
    // These are the exact #69 divergent inputs. The UI no longer produces its own
    // verdict for them; the server (Go) is the contract, and the UI only renders
    // the field it reports.
    assert.deepEqual(go.endpoints, [false, false, true])
    assert.deepEqual(go.urls, [false, false, false, true, true, true, true])
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

// --- issue #82: public_* env prefill precedence + Local-IP picker ---
// The defaults live in serverConfigDefaults and are computed in loadConfig;
// applyServerConfigDefaults stays a "fill only empty, non-explicit fields"
// function. These tests exercise the SFC's real slices, not a copy.

function configDefaultsFixture(cfg) {
  const context = {
    reactive, ref, T: value => value,
    form: reactive(formState()),
    serverConfigDefaults: reactive({ server_ip: '', key: '', api_server: '', relay_server: '' }),
    explicitPresetFields: ref(new Set()),
    draftBaseline: ref({ values: formState() }),
    fetchConfig: async () => ({ data: cfg }),
    lifecycleGuard: { mounted: true, start: () => 1, isCurrent: () => true },
    console,
  }
  vm.createContext(context)
  vm.runInContext(ts(
    between('    const applyServerConfigDefaults =', '    const loadPresetIntoForm') +
    between('    const loadConfig =', '    onMounted') + `
    globalThis.api = { applyServerConfigDefaults, loadConfig, serverConfigDefaults, explicitPresetFields };
  `), context)
  return context
}

test('builder defaults prefer the env-configured public_* addresses over operational ones', async () => {
  const ctx = configDefaultsFixture({
    id_server: 'id-internal:21116',
    key: 'server-key',
    api_server: 'http://api-internal:21114',
    relay_server: 'relay-internal:21117',
    public_id_server: 'id.example.com:21116',
    public_api_server: 'https://api.example.com',
    public_relay_server: 'relay.example.com:21117',
  })
  await ctx.api.loadConfig()
  assert.equal(ctx.api.serverConfigDefaults.server_ip, 'id.example.com:21116')
  assert.equal(ctx.api.serverConfigDefaults.api_server, 'https://api.example.com')
  assert.equal(ctx.api.serverConfigDefaults.relay_server, 'relay.example.com:21117')
  // key stays operational-only.
  assert.equal(ctx.api.serverConfigDefaults.key, 'server-key')
  // The computed defaults are the values that fill the form.
  assert.equal(ctx.form.server_ip, 'id.example.com:21116')
  assert.equal(ctx.form.api_server, 'https://api.example.com')
  assert.equal(ctx.form.relay_server, 'relay.example.com:21117')
})

test('builder defaults fall back to operational values when public_* are absent', async () => {
  const ctx = configDefaultsFixture({
    id_server: 'id-internal:21116',
    key: 'server-key',
    api_server: 'http://api-internal:21114',
    relay_server: 'relay-internal:21117',
  })
  await ctx.api.loadConfig()
  assert.equal(ctx.api.serverConfigDefaults.server_ip, 'id-internal:21116')
  assert.equal(ctx.api.serverConfigDefaults.api_server, 'http://api-internal:21114')
  assert.equal(ctx.api.serverConfigDefaults.relay_server, 'relay-internal:21117')
  assert.equal(ctx.form.server_ip, 'id-internal:21116')
})

test('each builder default falls back independently on a mixed config', async () => {
  const ctx = configDefaultsFixture({
    id_server: 'id-internal:21116',
    key: 'server-key',
    api_server: 'http://api-internal:21114',
    relay_server: 'relay-internal:21117',
    public_id_server: 'id.example.com:21116',
    public_api_server: '',
  })
  await ctx.api.loadConfig()
  assert.equal(ctx.api.serverConfigDefaults.server_ip, 'id.example.com:21116')
  assert.equal(ctx.api.serverConfigDefaults.api_server, 'http://api-internal:21114')
  assert.equal(ctx.api.serverConfigDefaults.relay_server, 'relay-internal:21117')
})

test('public_* precedence never overwrites an explicit preset field', async () => {
  const ctx = configDefaultsFixture({
    id_server: 'id-internal:21116',
    key: 'server-key',
    api_server: 'http://api-internal:21114',
    relay_server: 'relay-internal:21117',
    public_id_server: 'id.example.com:21116',
    public_api_server: 'https://api.example.com',
    public_relay_server: 'relay.example.com:21117',
  })
  // A loaded preset stored server_ip explicitly; it must survive defaults.
  ctx.form.server_ip = 'preset-host'
  ctx.api.explicitPresetFields.value = new Set(['server_ip'])
  await ctx.api.loadConfig()
  assert.equal(ctx.form.server_ip, 'preset-host')
  // Empty non-explicit fields are still filled (preserved semantics).
  assert.equal(ctx.form.api_server, 'https://api.example.com')
  assert.equal(ctx.form.relay_server, 'relay.example.com:21117')
})

test('the Local IP button targets Host, Relay and API server and the dialog is bound', () => {
  for (const field of ['server_ip', 'api_server', 'relay_server']) {
    assert.ok(
      sfc.includes(`@click="openLocalAddressPicker('${field}')"`),
      `field ${field} must expose the Local IP picker button`
    )
  }
  assert.match(sfc, /v-model="localAddressPicker\.visible"/)
  // The dialog must say where the addresses came from (Docker bridge caveat).
  assert.match(sfc, /candidate\.interface/)
  assert.match(sfc, /CustomClientLocalIpSource/)
  assert.match(sfc, /CustomClientLocalIpNote/)
})

test('opening the Local IP picker loads the server-resolved candidates', async () => {
  const ctx = fixture()
  const calls = []
  ctx.fetchServerAddresses = async () => {
    calls.push(true)
    return { data: { addresses: [{ interface: 'eth0', address: '172.17.0.1', family: 'ipv4' }] } }
  }
  await ctx.api.openLocalAddressPicker('server_ip')
  assert.equal(calls.length, 1) // resolution is the server-side endpoint's job
  assert.equal(ctx.api.localAddressPicker.visible, true)
  assert.equal(ctx.api.localAddressPicker.field, 'server_ip')
  assert.equal(ctx.api.localAddressPicker.loading, false)
  assert.equal(ctx.api.localAddressPicker.error, '')
  assert.deepEqual(ctx.api.localAddressPicker.addresses, [
    { interface: 'eth0', address: '172.17.0.1', family: 'ipv4' },
  ])
})

test('a picker failure reports one bounded localized message and leaves the field untouched', async () => {
  const ctx = fixture()
  ctx.fetchServerAddresses = async () => { throw new Error('boom') }
  await ctx.api.openLocalAddressPicker('server_ip')
  assert.equal(ctx.api.localAddressPicker.error, 'CustomClientLocalIpLoadError')
  assert.equal(ctx.api.localAddressPicker.addresses.length, 0)
  assert.equal(ctx.form.server_ip, '')
  // Exactly one indication: the request suppresses the shared interceptor toast
  // (house style, same as getVersions) and the dialog shows the localized
  // alert — the raw server string is never toasted for this call.
  const configApi = readFileSync(new URL('../src/api/client.ts', import.meta.url), 'utf8')
  const impl = configApi.match(/export const serverAddresses = [\s\S]*?\n\n/)
  assert.ok(impl, 'serverAddresses must exist in api/client.ts')
  assert.match(impl[0], /skipErrorMessage: true/)
})

test('selecting a candidate prefills only its field and the field stays editable', async () => {
  const ctx = fixture()
  ctx.fetchServerAddresses = async () => ({
    data: { addresses: [{ interface: 'eth0', address: '172.17.0.1', family: 'ipv4' }] },
  })
  await ctx.api.openLocalAddressPicker('relay_server')
  await ctx.api.useLocalAddress(ctx.api.localAddressPicker.addresses[0])
  assert.equal(ctx.form.relay_server, '172.17.0.1')
  assert.equal(ctx.form.server_ip, '') // other fields untouched
  assert.equal(ctx.form.api_server, '')
  assert.equal(ctx.api.localAddressPicker.visible, false)
  // Prefill only: the value is a plain assignment and remains editable.
  ctx.form.relay_server = 'edited.example.com:21117'
  assert.equal(ctx.form.relay_server, 'edited.example.com:21117')
})

test('api_server prefill replaces only the host of a valid endpoint URL', async () => {
  const ctx = fixture()
  ctx.fetchServerAddresses = async () => ({
    data: { addresses: [{ interface: 'eth0', address: '10.0.0.5', family: 'ipv4' }] },
  })
  const candidate = { interface: 'eth0', address: '10.0.0.5', family: 'ipv4' }
  const cases = [
    ['', 'https://10.0.0.5'],
    ['http://127.0.0.1:21114', 'http://10.0.0.5:21114'],
    ['https://api.example.com:8443/rustdesk?tenant=one#api', 'https://10.0.0.5:8443/rustdesk?tenant=one#api'],
    ['https://api.example.com:/rustdesk?tenant=one', 'https://10.0.0.5:/rustdesk?tenant=one'],
    ['http://[fe80::1%25eth0]:21114/rustdesk?tenant=one', 'http://10.0.0.5:21114/rustdesk?tenant=one'],
  ]
  for (const [existing, expected] of cases) {
    ctx.form.api_server = existing
    await ctx.api.openLocalAddressPicker('api_server')
    await ctx.api.useLocalAddress(candidate)
    assert.equal(ctx.form.api_server, expected)
  }
  // Host/Relay fields get the bare address, never a URL wrapper.
  await ctx.api.openLocalAddressPicker('server_ip')
  await ctx.api.useLocalAddress(ctx.api.localAddressPicker.addresses[0])
  assert.equal(ctx.form.server_ip, '10.0.0.5')
  await ctx.api.openLocalAddressPicker('relay_server')
  await ctx.api.useLocalAddress(ctx.api.localAddressPicker.addresses[0])
  assert.equal(ctx.form.relay_server, '10.0.0.5')
  // The picker replaces the scoped IPv6 hostname with a bracketed IPv6
  // candidate, removing the old host's zone but keeping port, path, and query.
  ctx.fetchServerAddresses = async () => ({
    data: { addresses: [{ interface: 'eth0', address: 'fd00::5', family: 'ipv6' }] },
  })
  ctx.form.api_server = 'http://[fe80::1%25eth0]:21114/rustdesk?tenant=one'
  await ctx.api.openLocalAddressPicker('api_server')
  await ctx.api.useLocalAddress(ctx.api.localAddressPicker.addresses[0])
  assert.equal(ctx.form.api_server, 'http://[fd00::5]:21114/rustdesk?tenant=one')
})

test('Host and Relay Local-IP replacement preserves valid custom ports', () => {
  const ctx = fixture()
  const fields = ['server_ip', 'relay_server']
  const cases = []
  const withPort = [
    ['relay.example.com:21116', '21116'],
    ['192.0.2.10:21117', '21117'],
    ['[2001:db8::1]:8443', '8443'],
  ]
  const withoutPort = ['relay.example.com', '192.0.2.10', '2001:db8::1']
  const candidates = ['10.0.0.5', 'fd00::5']

  for (const field of fields) {
    for (const [original, port] of withPort) {
      for (const address of candidates) {
        ctx.form[field] = original
        const actual = ctx.api.localAddressPrefillValue(field, { address })
        const host = address.includes(':') ? `[${address}]` : address
        const expected = `${host}:${port}`
        assert.equal(actual, expected, `${field}: ${original} -> ${address}`)
        cases.push({ field, original, actual })
      }
    }

    for (const original of withoutPort) {
      for (const address of candidates) {
        ctx.form[field] = original
        const actual = ctx.api.localAddressPrefillValue(field, { address })
        assert.equal(actual, address, `${field}: no port in ${original} must stay bare`)
        cases.push({ field, original, actual })
      }
    }
  }

  // Use the production Go endpoint validator as the oracle for both the
  // existing values and their replacements; the Local-IP helper must not turn
  // valid Host/Relay endpoint shapes into invalid values.
  const service = readFileSync(new URL('../../api/service/custom_build_spec.go', import.meta.url), 'utf8')
  const endpointService = readFileSync(new URL('../../api/service/endpoint.go', import.meta.url), 'utf8')
  const endpoint = service.match(/func validateEndpoint\([^]*?\n\}/)
  const hostValidator = service.match(/func validateHost\([^]*?\n\}/)
  const endpointAddress = endpointService.match(/func validateEndpointAddress\([^]*?\n\}/)
  const endpointPort = endpointService.match(/func validateEndpointPort\([^]*?\n\}/)
  const nativeIPv6Literal = endpointService.match(/func matchesNativeIPv6Literal\([^]*?\n\}/)
  const endpointInvalid = endpointService.match(/\berrEndpointInvalid\s*=\s*errors\.New\([^)]*\)/)
  const endpointPortError = endpointService.match(/\berrEndpointPort\s*=\s*errors\.New\([^)]*\)/)
  assert.ok(endpoint, 'actual server endpoint validator must be extracted')
  assert.ok(hostValidator, 'actual server host validator must be extracted')
  assert.ok(endpointAddress, 'actual server endpoint address validator must be extracted')
  assert.ok(endpointPort, 'actual server endpoint port validator must be extracted')
  assert.ok(nativeIPv6Literal, 'actual server native IPv6 literal matcher must be extracted')
  assert.ok(endpointInvalid, 'actual server invalid-endpoint error must be extracted')
  assert.ok(endpointPortError, 'actual server invalid-port error must be extracted')
  const dir = mkdtempSync(join(process.env.TMPDIR || tmpdir(), 'deskforge-endpoint-prefill-'))
  try {
    writeFileSync(join(dir, 'main.go'), `package main
import ("encoding/json"; "errors"; "fmt"; "net"; "net/netip"; "net/url"; "os"; "strconv"; "strings"; "unicode")
${endpoint[0]}
${hostValidator[0]}
${endpointAddress[0]}
${endpointPort[0]}
${nativeIPv6Literal[0]}
var ${endpointInvalid[0]}
var ${endpointPortError[0]}
type Input struct { Field string; Value string }
func main() {
  var input []Input
  if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil { panic(err) }
  output := []bool{}
  for _, value := range input { output = append(output, validateEndpoint(value.Field, value.Value) == nil) }
  if err := json.NewEncoder(os.Stdout).Encode(output); err != nil { panic(err) }
  _ = fmt.Sprint
  _ = net.ParseIP
  _ = netip.ParseAddr
  _ = url.Parse
  _ = strconv.Itoa
  _ = strings.TrimSpace
  _ = unicode.IsSpace
}`)
    const inputs = cases.flatMap(({ field, original, actual }) => [
      { field, value: original },
      { field, value: actual },
    ])
    const result = spawnSync('go', ['run', join(dir, 'main.go')], {
      cwd: new URL('../../api/', import.meta.url),
      input: JSON.stringify(inputs),
      encoding: 'utf8',
      env: { ...process.env, GOWORK: 'off' },
    })
    assert.equal(result.status, 0, result.stderr)
    const validity = JSON.parse(result.stdout)
    for (const [index, item] of cases.entries()) {
      assert.equal(validity[index * 2], true, `server acceptance precondition: ${item.original}`)
      assert.equal(validity[index * 2 + 1], true, `server must accept replacement: ${item.actual}`)
    }
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('Local-IP replacement preserves components across the real server accepted URL domain', () => {
  const ctx = fixture()
  const originals = [
    ['', 'https://', ''],
    ['http://api.example.com:21114/rustdesk?tenant=one#api', 'http://', ':21114/rustdesk?tenant=one#api'],
    ['https://127.0.0.1:8443/path%2Fpart?q=%23#fragment', 'https://', ':8443/path%2Fpart?q=%23#fragment'],
    ['HTTPS://api.example.com/path?q=one#fragment', 'HTTPS://', '/path?q=one#fragment'],
    ['https://api.example.com:/rustdesk?tenant=one#api', 'https://', ':/rustdesk?tenant=one#api'],
    ['http://[2001:db8::1]:21114/rustdesk?tenant=one#api', 'http://', ':21114/rustdesk?tenant=one#api'],
    ['https://[fe80::1%25eth0]:/path?q=one#fragment', 'https://', ':/path?q=one#fragment'],
    ['http://[fe80::1%25eth0]/path?q=one#fragment', 'http://', '/path?q=one#fragment'],
    ['http://[2001:db8::1]:21114/rustdesk?tenant=one', 'http://', ':21114/rustdesk?tenant=one'],
    ['https://[2001:db8::1]/path?q=one#fragment', 'https://', '/path?q=one#fragment'],
    ['http://[2001:db8::]:/path?q=one#fragment', 'http://', ':/path?q=one#fragment'],
  ]
  // Current Go rejects unbracketed IPv6 in HTTP(S) URL authorities.
  const invalidOriginals = [
    'http://2001:db8::1:21114/rustdesk?tenant=one',
    'https://2001:db8::1/path?q=one#fragment',
    'http://2001:db8::/path?q=one#fragment',
  ]
  const cases = originals.flatMap(([original, scheme, suffix]) =>
    ['10.0.0.5', 'fd00::5'].map(address => {
      ctx.form.api_server = original
      const actual = ctx.api.localAddressPrefillValue('api_server', { address })
      const host = address.includes(':') ? `[${address}]` : address
      return { original, address, actual, expected: scheme + host + suffix }
    }))
  const service = readFileSync(new URL('../../api/service/custom_build_spec.go', import.meta.url), 'utf8')
  const validator = service.match(/func validateAPIURL\([^]*?\n\}/)
  assert.ok(validator, 'actual server validator must be extracted')
  const dir = mkdtempSync(join(process.env.TMPDIR || tmpdir(), 'deskforge-prefill-'))
  try {
    writeFileSync(join(dir, 'main.go'), `package main
import ("encoding/json"; "fmt"; "net/url"; "strings"; "os")
${validator[0]}
type Result struct { Valid bool; Hostname string; Port string }
func main() {
  var input []string
  if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil { panic(err) }
  output := []Result{}
  for _, value := range input {
    r := Result{Valid: validateAPIURL("api_server", value) == nil}
    if parsed, err := url.ParseRequestURI(value); err == nil { r.Hostname = parsed.Hostname(); r.Port = parsed.Port() }
    output = append(output, r)
  }
  if err := json.NewEncoder(os.Stdout).Encode(output); err != nil { panic(err) }
}`)
    // Use the API module's Go-version defaults, not standalone-toolchain defaults.
    // No production validator copy.
    const result = spawnSync('go', ['run', join(dir, 'main.go')], {
      cwd: new URL('../../api/', import.meta.url),
      input: JSON.stringify([...cases.flatMap(c => [c.original, c.actual, c.expected]), ...invalidOriginals]),
      encoding: 'utf8', env: { ...process.env, GOWORK: 'off' },
    })
    assert.equal(result.status, 0, result.stderr)
    const oracle = JSON.parse(result.stdout)
    assert.equal(oracle.length, cases.length * 3 + invalidOriginals.length)
    for (const [index, original] of invalidOriginals.entries()) {
      assert.equal(oracle[cases.length * 3 + index].Valid, false, `server must reject: ${original}`)
    }
    for (const [index, c] of cases.entries()) {
      const [before, after, expected] = oracle.slice(index * 3, index * 3 + 3)
      assert.equal(before.Valid, true, `server acceptance precondition: ${c.original}`)
      assert.equal(expected.Valid, true, `expected URL must remain server-valid: ${c.expected}`)
      assert.equal(c.actual, c.expected, `${c.original} -> ${c.address}`)
      assert.equal(after.Valid, true)
      assert.equal(after.Hostname, c.address)
      assert.equal(after.Port, before.Port)
      for (const field of ['server_ip', 'relay_server']) {
        assert.equal(ctx.api.localAddressPrefillValue(field, { address: c.address }), c.address)
      }
    }
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
})

test('api_server prefill brackets IPv6 literals so the composed URL passes server validation', async () => {
  const ctx = fixture()
  ctx.fetchServerAddresses = async () => ({
    data: { addresses: [{ interface: 'eth0', address: 'fd00::1', family: 'ipv6' }] },
  })
  const candidate = { interface: 'eth0', address: 'fd00::1', family: 'ipv6' }
  await ctx.api.openLocalAddressPicker('api_server')
  await ctx.api.useLocalAddress(candidate)
  // Bracketed literal: https://fd00::1 is deterministically rejected by
  // validateAPIURL (url.ParseRequestURI "invalid port"), https://[fd00::1] is not.
  assert.equal(ctx.form.api_server, 'https://[fd00::1]')
  // Bracketing also preserves scheme, port, and path.
  ctx.form.api_server = 'http://old-internal:21114/rustdesk'
  await ctx.api.openLocalAddressPicker('api_server')
  await ctx.api.useLocalAddress(candidate)
  assert.equal(ctx.form.api_server, 'http://[fd00::1]:21114/rustdesk')
  // Host/Relay keep the bare address contract for the same IPv6 candidate.
  await ctx.api.openLocalAddressPicker('server_ip')
  await ctx.api.useLocalAddress(ctx.api.localAddressPicker.addresses[0])
  assert.equal(ctx.form.server_ip, 'fd00::1')
})

test('overlapping picker opens: the newest request wins and stale responses are ignored', async () => {
  const ctx = fixture()
  const pending = []
  ctx.fetchServerAddresses = () => new Promise((resolve, reject) => { pending.push({ resolve, reject }) })
  const first = ctx.api.openLocalAddressPicker('server_ip')
  const second = ctx.api.openLocalAddressPicker('relay_server')
  assert.equal(ctx.api.localAddressPicker.loading, true)
  // The first request settles late: it must not overwrite the newer state.
  pending[0].resolve({ data: { addresses: [{ interface: 'eth0', address: '10.0.0.1', family: 'ipv4' }] } })
  await first
  assert.equal(ctx.api.localAddressPicker.loading, true) // newest request still pending
  assert.equal(ctx.api.localAddressPicker.addresses.length, 0) // stale response ignored
  assert.equal(ctx.api.localAddressPicker.field, 'relay_server')
  // The newest request's result wins and clears loading.
  pending[1].resolve({ data: { addresses: [{ interface: 'eth1', address: '10.0.0.2', family: 'ipv4' }] } })
  await second
  assert.equal(ctx.api.localAddressPicker.loading, false)
  assert.equal(ctx.api.localAddressPicker.addresses.length, 1)
  assert.equal(ctx.api.localAddressPicker.addresses[0].address, '10.0.0.2')
})

test('a stale picker failure never surfaces over a newer pending request', async () => {
  const ctx = fixture()
  const pending = []
  ctx.fetchServerAddresses = () => new Promise((resolve, reject) => { pending.push({ resolve, reject }) })
  const first = ctx.api.openLocalAddressPicker('server_ip')
  const second = ctx.api.openLocalAddressPicker('api_server')
  pending[0].reject(new Error('stale failure'))
  await first
  assert.equal(ctx.api.localAddressPicker.error, '') // stale failure ignored
  assert.equal(ctx.api.localAddressPicker.loading, true) // newest request still pending
  pending[1].resolve({ data: { addresses: [] } })
  await second
  assert.equal(ctx.api.localAddressPicker.error, '')
  assert.equal(ctx.api.localAddressPicker.loading, false)
})

test('closing the picker invalidates its in-flight request', async () => {
  // The dialog's close action is wired to the same invalidation path.
  assert.match(sfc, /@close="closeLocalAddressPicker"/)
  const ctx = fixture()
  const pending = []
  ctx.fetchServerAddresses = () => new Promise((resolve, reject) => { pending.push({ resolve, reject }) })
  const request = ctx.api.openLocalAddressPicker('server_ip')
  ctx.api.closeLocalAddressPicker()
  assert.equal(ctx.api.localAddressPicker.visible, false)
  pending[0].resolve({ data: { addresses: [{ interface: 'eth0', address: '10.0.0.1', family: 'ipv4' }] } })
  await request
  // The late response for the closed dialog is ignored entirely.
  assert.equal(ctx.api.localAddressPicker.addresses.length, 0)
  assert.equal(ctx.api.localAddressPicker.error, '')
})

test('unmount invalidates the picker request through the shared lifecycleGuard', async () => {
  const ctx = fixture()
  const pending = []
  ctx.fetchServerAddresses = () => new Promise((resolve, reject) => { pending.push({ resolve, reject }) })
  const request = ctx.api.openLocalAddressPicker('server_ip')
  ctx.api.lifecycleGuard.mounted = false // onUnmounted semantics
  pending[0].resolve({ data: { addresses: [{ interface: 'eth0', address: '10.0.0.1', family: 'ipv4' }] } })
  await request
  assert.equal(ctx.api.localAddressPicker.addresses.length, 0)
  assert.equal(ctx.api.localAddressPicker.loading, true) // nothing may write for a disposed component
})

// --- ImageAttachField preview label ---
test('ImageAttachField preview label names the failed load via the local ref', () => {
  // Regression: previewAriaLabel read props.previewFailed (never a declared
  // prop, so always undefined) instead of the local ref, so the preview
  // wrapper kept no aria-label in the failed state; the inner chip's own label
  // only partly masked it. Exercise the component's real script slice.
  const fieldSfc = readFileSync(new URL('../src/components/ui/ImageAttachField.vue', import.meta.url), 'utf8')
  assert.equal(fieldSfc.includes('props.previewFailed ?'), false,
    'the computed must read the local previewFailed ref, not a nonexistent prop')
  const slice = (start, end) => {
    assert.ok(fieldSfc.includes(start) && fieldSfc.includes(end), `missing ImageAttachField boundary: ${start}`)
    return fieldSfc.slice(fieldSfc.indexOf(start), fieldSfc.indexOf(end, fieldSfc.indexOf(start)))
  }
  const props = reactive({ modelValue: '/upload/old.png', previewEmptyLabel: 'NoPreview', unavailableLabel: 'Unavailable' })
  const context = { ref, computed, watch, props }
  vm.createContext(context)
  vm.runInContext(slice('const previewFailed = ref(false)', '\nconst clear =') + `
    globalThis.api = { previewAriaLabel, previewFailed };
  `, context)
  const { api } = context
  // A loaded preview carries no wrapper label; the img itself renders the value.
  assert.equal(api.previewAriaLabel.value, undefined)
  // A failed load must name the unavailable state on the wrapper itself.
  api.previewFailed.value = true
  assert.equal(api.previewAriaLabel.value, 'Unavailable')
  // An empty field returns to the neutral no-preview label.
  props.modelValue = ''
  assert.equal(api.previewAriaLabel.value, 'NoPreview')
})


test('build submission locks before asynchronous validation and unlocks after rejection', async () => {
  const ctx = successFixture()
  let resolveValidation
  let validations = 0
  let creates = 0
  ctx.validateBuildForm = () => {
    validations++
    return new Promise(resolve => { resolveValidation = resolve })
  }
  ctx.create = async () => { creates++ }
  const first = ctx.api.submitBuild()
  await ctx.api.submitBuild()
  assert.equal(validations, 1)
  assert.equal(ctx.submitting.value, true)
  resolveValidation(false)
  await first
  assert.equal(creates, 0)
  assert.equal(ctx.submitting.value, false)
  ctx.validateBuildForm = async () => true
  await ctx.api.submitBuild()
  assert.equal(creates, 1)
  assert.equal(ctx.submitting.value, false)
})

test('preset save locks before opening the prompt and unlocks on cancellation', async () => {
  const ctx = presetSaveFixture()
  let rejectPrompt
  let prompts = 0
  ctx.ElMessageBox.prompt = () => {
    prompts++
    return new Promise((resolve, reject) => { rejectPrompt = reject })
  }
  const first = ctx.api.saveCurrentAsPreset()
  await ctx.api.saveCurrentAsPreset()
  assert.equal(prompts, 1)
  rejectPrompt('cancel')
  await first
  ctx.ElMessageBox.prompt = async () => ({ value: 'New preset' })
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.calls.payloads.length, 1)
})


test('invalid or cancelled preset selection cannot change committed provenance', async () => {
  const ctx = presetSaveFixture()
  ctx.api.selectedPresetId.value = 1
  ctx.api.presetChoice.value = 1
  ctx.api.presets.value.push({ id: 3, name: 'Broken', custom_json: '{bad' })
  ctx.api.presetChoice.value = 3
  await ctx.api.onPresetSelect(3)
  assert.equal(ctx.api.selectedPresetId.value, 1)
  assert.equal(ctx.api.presetChoice.value, 1)
  assert.equal(ctx.calls.invalid, 1)
  ctx.confirmDraftReplacement = async () => false
  ctx.api.presetChoice.value = 2
  await ctx.api.onPresetSelect(2)
  assert.equal(ctx.api.selectedPresetId.value, 1)
  assert.equal(ctx.api.presetChoice.value, 1)
})

test('preset save only marks unchanged submitted values clean', async () => {
  const ctx = presetSaveFixture()
  ctx.editedName = 'New preset'
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.calls.clean, 1)
  let release
  ctx.createPreset = () => new Promise(resolve => { release = resolve })
  const pending = ctx.api.saveCurrentAsPreset()
  while (!release) await Promise.resolve()
  ctx.form.company_name = 'new edit'
  release({})
  await pending
  assert.equal(ctx.calls.clean, 1)
})

test('late server defaults do not mark a changed field clean or overwrite a cleared baseline field', async () => {
  const ctx = configDefaultsFixture({ id_server: 'new-host', key: 'new-key' })
  ctx.draftBaseline.value.values.server_ip = 'old-host'
  ctx.form.server_ip = ''
  ctx.form.company_name = 'edited'
  await ctx.api.loadConfig()
  assert.equal(ctx.form.server_ip, '')
  assert.equal(ctx.form.key, 'new-key')
  assert.equal(ctx.draftBaseline.value.values.key, 'new-key')
  assert.notEqual(ctx.draftBaseline.value.values.company_name, ctx.form.company_name)
})


test('preset deletion prevents concurrent selection or save and releases the lock', async () => {
  const ctx = presetSaveFixture()
  ctx.api.selectedPresetId.value = 1
  ctx.api.presetChoice.value = 1
  let release
  ctx.removePreset = () => new Promise(resolve => { release = resolve })
  const pending = ctx.api.deletePreset(ctx.api.presets.value[0])
  while (!release) await Promise.resolve()
  assert.equal(ctx.api.switchingPreset.value, true)
  ctx.api.presetChoice.value = 2
  await ctx.api.onPresetSelect(2)
  await ctx.api.saveCurrentAsPreset()
  assert.equal(ctx.api.selectedPresetId.value, 1)
  assert.equal(ctx.api.presetChoice.value, 1)
  assert.equal(ctx.calls.payloads.length, 0)
  release({})
  await pending
  assert.equal(ctx.api.selectedPresetId.value, null)
  assert.equal(ctx.api.presetChoice.value, null)
  assert.equal(ctx.api.switchingPreset.value, false)
})

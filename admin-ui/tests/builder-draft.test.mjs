import test from 'node:test'
import assert from 'node:assert/strict'
import { preparePresetDraft, builderDraftSnapshot, builderDraftEqual } from '../src/views/custom-client/builderDraft.mjs'

const defaults = { app_name: '', platform: '', key: '', enable_audio: true }
const fields = ['key','enable_audio'], record = ['app_name','platform']
test('candidate parsing is atomic and only copies known fields', () => {
  for (const custom_json of ['{broken', '[]', 'null', '{"key":{"secret":1}}']) {
    assert.throws(() => preparePresetDraft({ id: 1, custom_json }, defaults, fields, record))
  }
  const result = preparePresetDraft({ id: 1, platform:'linux', custom_json:'{"enable_audio":false,"unknown":true}' }, defaults, fields, record)
  assert.deepEqual(result.values, { ...defaults, platform:'linux', enable_audio:false })
  assert.deepEqual(result.explicitFields, ['enable_audio','platform'])
  assert.deepEqual(defaults, { app_name:'', platform:'', key:'', enable_audio:true })
})
test('draft comparison includes provenance and password clear intent', () => {
  const keys = Object.keys(defaults)
  const base = builderDraftSnapshot(defaults, keys, 1, false)
  assert.equal(builderDraftEqual(base, builderDraftSnapshot(defaults, keys, 1, false)), true)
  assert.equal(builderDraftEqual(base, builderDraftSnapshot(defaults, keys, 2, false)), false)
  assert.equal(builderDraftEqual(base, builderDraftSnapshot(defaults, keys, 1, true)), false)
  assert.equal(builderDraftEqual(base, builderDraftSnapshot({ ...defaults, key:'changed' }, keys, 1, false)), false)
})

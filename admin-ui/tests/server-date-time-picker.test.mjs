import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const locales = Object.fromEntries(['en', 'ru', 'zh_CN'].map(name => [
  name,
  JSON.parse(src('utils/i18n/' + name + '.json')),
]))

test('ServerDateTimePicker edits exact naive server wall-clock strings and disables until ready', () => {
  const picker = src('components/ui/ServerDateTimePicker.vue')
  assert.match(picker, /defineOptions\(\{ inheritAttrs: false \}\)/)
  assert.match(picker, /v-bind="\$attrs"/)
  assert.match(picker, /<el-input/)
  assert.match(picker, /:model-value="rangeValues\[0\]"/)
  assert.match(picker, /:model-value="rangeValues\[1\]"/)
  assert.match(picker, /:model-value="singleValue"/)
  assert.match(picker, /@update:model-value="updateRange\(0, \$event\)"/)
  assert.match(picker, /@update:model-value="updateRange\(1, \$event\)"/)
  assert.match(picker, /@update:model-value="updateSingle\(\$event\)"/)
  assert.match(picker, /const isRange = computed\(\(\) => props\.type === 'datetimerange'\)/)
  assert.match(picker, /const \{ state, ready \} = useServerTime\(\)/)
  assert.match(picker, /const pickerDisabled = computed\(\(\) => props\.disabled \|\| !ready\.value\)/)
  assert.match(picker, /if \(typeof value === 'string'\) return value/)
  assert.match(picker, /emit\('update:modelValue', next\[0\] \|\| next\[1\] \? next : null\)/)
  assert.match(picker, /emit\('update:modelValue', typeof value === 'string' \? value : ''\)/)
  assert.match(picker, /placeholder[\s\S]*ServerDateTimePlaceholder/)
  assert.match(picker, /:aria-label="singleAccessibleLabel"/)
  assert.match(picker, /:aria-label="startAccessibleLabel"/)
  assert.match(picker, /:aria-label="endAccessibleLabel"/)
  assert.match(picker, /:aria-describedby="ready \? undefined : statusId"/)
  assert.match(picker, /role="status"/)
  assert.doesNotMatch(picker, /el-date-picker|serverWallDate|el-date-editor/)
  assert.doesNotMatch(picker, /new Date\(|Date\.parse|dayjs|toLocaleString|Intl\.DateTimeFormat/)
  assert.match(picker, /import \{ serverTimeStateKey \} from '@\/utils\/serverTime\.mjs'/)
  assert.match(picker, /const unavailableLabel = computed\(\(\) => T\(serverTimeStateKey\(state\.value\)\)\)/)
  assert.doesNotMatch(picker, /switch \(state\.value\)|ServerTimeZoneUnset|ServerTimeZoneInvalid|ServerTimeZoneUnsupported|ServerTimeLoadError|ServerTimeUnavailable/)
  for (const key of ['ServerDateTimePlaceholder', 'HistoryRangeFrom', 'HistoryRangeTo']) {
    assert.match(picker, new RegExp(`T\\('${key}'\\)`), key)
  }
  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = locales[lang]
    for (const key of [
      'ServerTimeLoading',
      'ServerTimeZoneUnset',
      'ServerTimeZoneInvalid',
      'ServerTimeZoneUnsupported',
      'ServerTimeLoadError',
      'ServerTimeUnavailable',
      'ServerDateTimePlaceholder',
      'HistoryRangeFrom',
      'HistoryRangeTo',
    ]) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
  }
})

test('FilterBar resolves the shared server picker and exposes field-level errors', () => {
  const bar = src('components/ui/FilterBar.vue')
  assert.match(bar, /import ServerDateTimePicker from '\.\/ServerDateTimePicker\.vue'/)
  assert.match(bar, /const resolveFieldComponent = field => field\.component === 'ServerDateTimePicker'/)
  assert.match(bar, /\? ServerDateTimePicker/)
  assert.match(bar, /: \(field\.component \|\| 'el-input'\)/)
  assert.match(bar, /:is="resolveFieldComponent\(field\)"/)
  assert.match(bar, /v-model="filters\[field\.key\]"/)
  assert.match(bar, /v-bind="field\.props \|\| \{\}"/)
  assert.match(bar, /:error="fieldError\(field\)"/)
  assert.match(bar, /const fieldError = field => typeof field\?\.error === 'string' \? field\.error : ''/)
  assert.match(bar, /\.filter-bar__field :deep\(\.el-form-item__error\)\s*\{[^}]*position:\s*static/)
})

test('history filter consumers share historyRangeField without per-view picker forks', () => {
  for (const file of [
    'views/audit/connList.vue',
    'views/audit/fileList.vue',
    'views/login/log.vue',
    'views/share_record/index.vue',
  ]) {
    const view = src(file)
    assert.match(view, /import \{ historyRangeField \} from '@\/utils\/historyRange\.mjs'/, file)
    assert.match(view, /historyRangeField\(T\)/, file)
    assert.match(view, /get error\(\) \{ return rangeError\.value \? T\(rangeError\.value\) : '' \}/, file)
    assert.doesNotMatch(view, /<el-date-picker[^>]*createdRange|ServerDateTimePicker/, file)
  }
})

test('history API wrappers pass the ready server time zone and reject conversion errors', () => {
  for (const [file, urls] of [
    ['api/audit.js', ['/audit_conn/list', '/audit_file/list']],
    ['api/login_log.js', ['/login_log/list']],
    ['api/share_record.js', ['/share_record/list']],
  ]) {
    const api = src(file)
    assert.match(api, /import \{ pinia \} from '@\/store'/, file)
    assert.match(api, /import \{ useAppStore \} from '@\/store\/app'/, file)
    assert.match(api, /useAppStore\(pinia\)\.setting\.serverTime/, file)
    assert.match(api, /serverTime\?\.state === 'ready' \? serverTime\.zone : null/, file)
    assert.match(api, /historyRangeParams\(params, serverTimeZone\(\)\)/, file)
    assert.match(api, /catch \(error\) \{\s*return Promise\.reject\(error\)/, file)
    for (const url of urls) assert.match(api, new RegExp(`'${url}'`), `${file} ${url}`)
  }
})

test('server-time labels and validation copy are localized in every catalog', () => {
  const serverWord = { en: 'server', ru: 'сервер', zh_CN: '服务器' }
  for (const [lang, catalog] of Object.entries(locales)) {
    assert.match(catalog.HistoryCreatedRange.One.toLowerCase(), new RegExp(serverWord[lang]), `${lang} HistoryCreatedRange`)
    assert.doesNotMatch(catalog.HistoryCreatedRange.One.toLowerCase(), /local|местн|本地/, `${lang} stale local label`)
    assert.match(catalog.DeviceTokenExpiryHelp.One.toLowerCase(), new RegExp(serverWord[lang]), `${lang} DeviceTokenExpiryHelp`)
    assert.ok(catalog.DeviceTokenExpiryInvalid?.One?.trim(), `${lang} missing DeviceTokenExpiryInvalid`)
    for (const key of [
      'HistoryRangeInvalid',
      'HistoryRangeOrder',
      'HistoryRangeNonexistent',
      'HistoryRangeTimezoneUnavailable',
    ]) {
      assert.ok(catalog[key]?.One?.trim(), `${lang} missing ${key}`)
    }
    assert.match(catalog.HistoryRangeNonexistent.One, /daylight|летн|夏令时|летн/i, `${lang} DST explanation`)
  }
  const enKeys = Object.keys(locales.en).sort()
  assert.deepEqual(Object.keys(locales.ru).sort(), enKeys)
  assert.deepEqual(Object.keys(locales.zh_CN).sort(), enKeys)
})

import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dateCellProps, getColumnProps, resolveColumnType } from '../src/components/ui/dataTableColumns.mjs'
import {
  formatServerFull,
  formatServerLegacy,
  formatServerShort,
} from '../src/utils/serverTime.mjs'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const iso = value => Date.parse(value)

test('date columns bind server instants from Unix seconds, additive _unix fields and zoned ISO', () => {
  for (const column of [
    { prop: 'created_at', type: 'date' },
    { prop: 'updated_at', type: 'date' },
    { prop: 'last_online_time', type: 'date' },
    { prop: 'expires_at', type: 'date' },
    { prop: 'expired_at', type: 'date' },
    { prop: 'close_time', type: 'date' },
  ]) {
    assert.equal(resolveColumnType(column), 'date', column.prop)
    const props = getColumnProps(column)
    assert.equal(props.width, 156, column.prop)
    assert.ok(String(props.className).split(' ').includes('data-table__cell--date'), column.prop)
    assert.equal('showOverflowTooltip' in props, false, column.prop)
  }

  const created = iso('2026-01-10T09:00:00Z')
  assert.deepEqual(
    dateCellProps({ created_at: '1999-01-01 00:00:00', created_at_unix: created / 1000 }, { prop: 'created_at' }),
    { value: created, unit: 'milliseconds', legacy: false },
  )
  assert.deepEqual(
    dateCellProps({ updated_at: '2026-01-10 09:00:00', updated_at_unix: created / 1000 + 1 }, { prop: 'updated_at' }),
    { value: created + 1000, unit: 'milliseconds', legacy: false },
  )
  assert.deepEqual(
    dateCellProps({ close_time: created / 1000 }, { prop: 'close_time' }),
    { value: created, unit: 'milliseconds', legacy: false },
  )
  for (const prop of ['last_online_time', 'expires_at', 'expired_at']) {
    assert.deepEqual(
      dateCellProps({ [prop]: created / 1000 }, { prop }),
      { value: created, unit: 'milliseconds', legacy: false },
      prop,
    )
  }
  assert.equal(
    dateCellProps({ close_time: '2026-01-10T09:00:00Z' }, { prop: 'close_time' }).value,
    created,
  )
  assert.equal(
    dateCellProps({ expires_at: '2026-01-10T12:00:00+03:00' }, { prop: 'expires_at' }).value,
    created,
  )
  assert.equal(
    dateCellProps({ close_time: new Date(created) }, { prop: 'close_time' }).value,
    created,
  )
  const nested = dateCellProps({ user: { created_at: created / 1000 } }, { prop: 'user.created_at' })
  assert.equal(formatServerShort(nested.value, 'UTC', { unit: nested.unit }), '2026-01-10 09:00')
})

test('offset-less date strings stay legacy and empty values stay empty', () => {
  const created = iso('2026-01-10T09:00:00Z')
  const legacy = dateCellProps({ created_at: '2026-01-10 09:00:00' }, { prop: 'created_at', type: 'date' })
  assert.deepEqual(legacy, { value: '2026-01-10 09:00:00', unit: 'seconds', legacy: true })
  assert.equal(formatServerLegacy(legacy.value, 'timezone unknown'), '2026-01-10 09:00:00 (timezone unknown)')
  assert.equal(formatServerShort(legacy.value, 'UTC'), null)
  assert.equal(formatServerFull(legacy.value, 'UTC'), null)

  const numeric = dateCellProps({ last_online_time: created / 1000 }, { prop: 'last_online_time', type: 'date' })
  assert.equal(formatServerShort(numeric.value, 'Europe/Moscow', { unit: numeric.unit }), '2026-01-10 12:00')
  assert.equal(
    formatServerFull(numeric.value, 'Europe/Moscow', { unit: numeric.unit }),
    '2026-01-10 12:00:00 (Europe/Moscow, UTC+03:00)',
  )

  for (const row of [{ created_at: 0 }, { created_at: '' }, { created_at: null }, { created_at: false }, {}, null]) {
    assert.deepEqual(dateCellProps(row, { prop: 'created_at', type: 'date' }), {
      value: null, unit: 'seconds', legacy: false,
    })
  }
  assert.deepEqual(
    dateCellProps({ created_at: '2026-01-10T09:00:00Z', created_at_unix: 0 }, { prop: 'created_at' }),
    { value: null, unit: 'seconds', legacy: false },
  )
})

test('ServerDate renders short time in CellText and full zoned detail in the shared disclosure', () => {
  const date = src('components/ui/ServerDate.vue')
  assert.match(date, /import CellText from '\.\/CellText\.vue'/)
  assert.match(date, /import \{ useServerTime \} from '@\/composables\/useServerTime'/)
  assert.match(date, /import \{[^}]*\bisBlankServerDate\b[^}]*\breadLegacyWallTime\b[^}]*\bserverTimeStateKey\b[^}]*\} from '@\/utils\/serverTime\.mjs'/)
  assert.match(date, /useServerTime\(\)/)
  assert.match(date, /formatShort: formatServerShort/)
  assert.match(date, /formatFull: formatServerFull/)
  assert.match(date, /formatLegacy: formatServerLegacy/)
  assert.match(date, /formatServerShort\(props\.value, \{ unit: props\.unit \}\)/)
  assert.match(date, /formatServerFull\(props\.value, \{ unit: props\.unit \}\)/)
  assert.match(date, /v-if="ready && shortText && fullText"/)
  assert.match(date, /:text="shortText"/)
  assert.match(date, /:detail="fullText"/)
  assert.match(date, /always-hint/)
  assert.match(date, /v-else-if="legacyText"/)
  assert.doesNotMatch(date, /if \(!ready\.value \|\| !props\.legacy/)
  assert.match(date, /formatServerLegacy\(text, unknown\)/)
  assert.match(date, /AuditUnknownTimezone/)
  assert.match(date, /legacy:\s*\{\s*type:\s*Boolean,\s*default:\s*false/)
  assert.match(date, /unit:\s*\{\s*type:\s*String,\s*default:\s*'seconds'/)
  assert.match(date, /empty:\s*\{\s*type:\s*String,\s*default:\s*'—'/)
  assert.doesNotMatch(date, /\btitle=/)
  assert.doesNotMatch(date, /formatServerCsv/)
  assert.doesNotMatch(date, /LEGACY_WALL_TIME|isBlankValue|legacyWallClock/)
  assert.doesNotMatch(date, /toLocaleString|Intl\.DateTimeFormat|new Date\(/)
  assert.doesNotMatch(date, /<el-tooltip|<DisclosureTooltip/)
})

test('ServerDate loading, unavailable and empty states are explicit and do not add empty tab stops', () => {
  const date = src('components/ui/ServerDate.vue')
  assert.match(date, /v-else-if="loading" class="server-date__state server-date__state--loading"/)
  assert.match(date, /<span aria-hidden="true">…<\/span>/)
  assert.match(date, /T\('ServerTimeLoading'\)/)
  assert.match(date, /v-else-if="unavailable" class="server-date__state server-date__state--unavailable"/)
  assert.match(date, /<CellText :text="unavailableLabel" :label="unavailableLabel" \/>/)
  assert.doesNotMatch(date, /<span aria-hidden="true">\{\{ empty \}\}<\/span>/)
  assert.doesNotMatch(date, /visually-hidden">\{\{ unavailableLabel \}\}<\/span>/)
  const loadingAt = date.indexOf('v-else-if="loading"')
  const legacyAt = date.indexOf('v-else-if="legacyText"')
  const unavailableAt = date.indexOf('v-else-if="unavailable"')
  assert.ok(loadingAt > 0 && legacyAt > loadingAt && unavailableAt > legacyAt)
  assert.match(date, /T\(serverTimeStateKey\(state\.value\)\)/)
  assert.doesNotMatch(date, /switch \(state\.value\)|case 'unset'|case 'invalid'|case 'unsupported'|case 'error'/)
  assert.match(date, /<CellText v-else :text="''" :empty="empty" :label="label" \/>/)
  const style = date.slice(date.indexOf('<style'), date.indexOf('</style>'))
  assert.match(date, /<style scoped>/)
  for (const rule of [
    /display:\s*block/,
    /min-width:\s*0/,
    /max-width:\s*100%/,
    /overflow:\s*hidden/,
    /text-overflow:\s*ellipsis/,
    /white-space:\s*nowrap/,
    /text-align:\s*inherit/,
  ]) {
    assert.match(style, rule)
  }
  assert.match(style, /var\(--color-muted\)/)
  for (const key of [
    'AuditUnknownTimezone',
    'ServerTimeLoading',
    'ServerTimeUnavailable',
    'ServerTimeZoneUnset',
    'ServerTimeZoneInvalid',
    'ServerTimeZoneUnsupported',
    'ServerTimeLoadError',
  ]) {
    for (const lang of ['en', 'ru', 'zh_CN']) {
      const catalog = JSON.parse(src(`utils/i18n/${lang}.json`))
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} missing ${key}`)
    }
  }
})

test('DataTable renders ServerDate for default date columns without replacing slots, wrap or built-ins', () => {
  const table = src('components/ui/DataTable.vue')
  assert.match(table, /import ServerDate from '\.\/ServerDate\.vue'/)
  assert.match(table, /import \{[^}]*\bdateCellProps\b[^}]*\bgetColumnProps\b[^}]*\bisBuiltinColumn\b[^}]*\bresolveColumnType\b[^}]*\} from '\.\/dataTableColumns\.mjs'/)
  assert.match(table, /<template v-if="!isBuiltinColumn\(column\)">/)
  assert.match(table, /<slot[\s\S]*?v-if="column\.slot && \$slots\[column\.slot\]"/)
  const slotAt = table.indexOf('<slot\n')
  const dateAt = table.indexOf('<server-date')
  const cellAt = table.indexOf('<cell-text\n')
  assert.ok(slotAt >= 0 && dateAt > slotAt && cellAt > dateAt)
  assert.match(table, /<server-date[\s\S]*?v-else-if="!column\.wrap && resolveColumnType\(column\) === 'date'"[\s\S]*?v-bind="dateCellProps\(scope\.row, column\)"/)
  assert.match(table, /<cell-text[\s\S]*?v-else-if="!column\.wrap"[\s\S]*?:text="getCell\(scope\.row, column\.prop\)"/)
  assert.doesNotMatch(table, /showOverflowTooltip|show-overflow-tooltip/)
  assert.equal('showOverflowTooltip' in getColumnProps({ prop: 'created_at', type: 'date', showOverflowTooltip: true }), false)
})

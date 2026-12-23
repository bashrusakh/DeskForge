import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { getColumnProps } from '../src/components/ui/dataTableColumns.ts'
import { shareExpiry } from '../src/utils/shareExpiry.ts'

const src = path => readFileSync(new URL('../src/' + path, import.meta.url), 'utf8')
const slotText = (text, slot) => {
  const start = text.indexOf(`#${slot}=`)
  assert.ok(start >= 0, slot)
  return text.slice(start, text.indexOf('</template>', start))
}

test('API sessions use CellText, displayTime dates and keep live expiry status', () => {
  const view = src('views/user/token.vue')
  assert.match(view, /import CellText from '@\/components\/ui\/CellText\.vue'/)
  assert.match(view, /import RowActions from '@\/components\/ui\/RowActions\.vue'/)
  assert.doesNotMatch(view, /toLocaleString|formatTime|ServerDate|serverTime/)
  assert.match(view, /\{ prop: 'created_at', label: T\('CreatedAt'\), type: 'date' \}/)
  assert.match(view, /prop: 'expired_at'[^\n]*minWidth: 200/)
  assert.match(view, /\{ label: T\('Actions'\), type: 'actions', slot: 'actions' \}/)

  const expire = slotText(view, 'expire')
  assert.match(expire, /class="data-table__cell-stack"/)
  assert.match(expire, /<cell-text :text="display\.formatDateTime\(sessionExpiry\(row\.expired_at, now\)\.date, \{ fallback: '—' \}\)" \/>/)
  assert.match(expire, /<el-tag :type="expiryTagType\(row\)">\{\{ T\(expiryLabelKey\(row\)\) \}\}<\/el-tag>/)
  assert.doesNotMatch(expire, /\btitle=/)

  const owner = slotText(view, 'owner')
  assert.match(owner, /class="data-table__cell-inline"/)
  assert.match(owner, /<cell-text :text="allUsers\?\.find\(u => u\.id === row\.user_id\)\?\.username \|\| '#' \+ row\.user_id" \/>/)
  assert.match(owner, /data-table__cell-meta">—<\/span>/)

  const token = slotText(view, 'token')
  assert.match(token, /<cell-text :text="row\.token \|\| '—'" \/>/)

  const actions = slotText(view, 'actions')
  assert.match(actions, /<row-actions :actions="\[/)
  assert.match(actions, /\{ id: 'revoke', label: T\('RevokeSession'\), danger: true, run: \(\) => del\(row\) \}/)
  assert.doesNotMatch(actions, /<el-button/)

  assert.match(view, /sessionExpiry\(row\.expired_at, now\.value\)/)
  assert.match(view, /useReactiveNow\(\)/)
  assert.match(view, /useDisplayTime\(\)/)
})

test('share record views render displayTime dates, duration detail and preserve expiry kinds', () => {
  for (const path of ['views/share_record/index.vue', 'views/my/share_record/index.vue']) {
    const view = src(path)
    assert.match(view, /import CellText from '@\/components\/ui\/CellText\.vue'/, path)
    assert.doesNotMatch(view, /toLocaleString|formatTime|ServerDate|serverTime/, path)
    assert.match(view, /\{ prop: 'created_at', label: T\('CreatedAt'\), type: 'date' \}/, path)

    const expire = slotText(view, 'expire')
    assert.match(expire, /class="data-table__cell-stack"/, path)
    assert.match(expire, /<cell-text :text="expiryLabel\(row\)" \/>/, path)
    assert.match(expire, /<el-tag :type="expiryTagType\(row\)">\{\{ T\(expiryStatusKey\(row\)\) \}\}<\/el-tag>/, path)
    assert.doesNotMatch(expire, /\btitle=/, path)

    const duration = slotText(view, 'duration')
    assert.match(duration, /<cell-text :text="durationLabel\(row\)" :detail="durationDetail\(row\)" \/>/, path)
    assert.doesNotMatch(duration, /\btitle=/, path)
  }

  const admin = src('views/share_record/index.vue')
  const user = slotText(admin, 'user')
  assert.match(user, /class="data-table__cell-inline"/)
  assert.match(user, /<cell-text :text="allUsers\?\.find\(u => u\.id === row\.user_id\)\?\.username \|\| '—'" \/>/)
  assert.match(user, /data-table__cell-meta">—<\/span>/)

  const repo = src('views/share_record/index.ts')
  assert.match(repo, /shareExpiry\(row, now\.value, \{/)
  assert.match(repo, /withTimeZone: true/)
  assert.match(repo, /forever: 'Forever', active: 'SessionNotExpired',/)
  assert.match(repo, /expired: 'SessionExpired', unknown: 'SessionExpiryUnknown',/)
  assert.match(repo, /formatShareDuration\(row\.expire!, appStore\.setting\.lang\) \?\? '—'/)
  assert.equal(shareExpiry({ expire: 0, expires_at: null }).kind, 'forever')
  assert.equal(shareExpiry({ expire: 60, expires_at: 1700000000 }, 1700000000000).kind, 'active')
  assert.equal(shareExpiry({ expire: 60, expires_at: 1700000000 }, 1700000001000).kind, 'expired')
  assert.equal(shareExpiry({ expire: 60, expires_at: null }).kind, 'unknown')
})

test('device tokens use shared tags, RowActions and displayTime dates', () => {
  const view = src('views/device-token/index.vue')
  assert.match(view, /import CellText from '@\/components\/ui\/CellText\.vue'/)
  assert.match(view, /import RowActions from '@\/components\/ui\/RowActions\.vue'/)
  assert.match(view, /useDisplayTime\(\)/)
  assert.match(view, /display\.formatDateTime\(value, \{ fallback: '—' \}\)/)
  assert.doesNotMatch(view, /ServerDate|ServerDateTimePicker|useServerTime|serverTime|formatTime|@\/utils\/time|\.scope-tags|class="scope-tags"/)
  assert.doesNotMatch(view, /size="small"/)

  const columns = view.slice(view.indexOf('const columns'), view.indexOf('const createDialog'))
  assert.match(columns, /\{ label: T\('DeviceTokenScopes'\), slot: 'scopes', wrap: true, minWidth: 180 \}/)
  assert.match(columns, /\{ label: T\('DeviceTokenExpiresAt'\), type: 'date', slot: 'expiresAt', minWidth: 170 \}/)
  assert.match(columns, /\{ label: T\('Status'\), type: 'status', slot: 'state', width: 120 \}/)
  assert.match(columns, /\{ label: T\('DeviceTokenLastUsed'\), type: 'date', slot: 'lastUsed', minWidth: 170 \}/)
  const statusProps = getColumnProps({ label: 'Status', type: 'status', slot: 'state', width: 120 })
  assert.equal(statusProps.align, 'left')
  assert.ok(String(statusProps.className).split(' ').includes('data-table__cell--status'))
  assert.ok(Number(statusProps.width) >= 110)

  const scopes = slotText(view, 'scopes')
  assert.match(scopes, /class="data-table__cell-tags"/)
  assert.match(scopes, /<el-tag v-for="scope in scopesOf\(row\.scopes\)" :key="scope" effect="plain">/)
  assert.match(scopes, /<cell-text :text="T\(scopeLabelKey\(scope\), \{ scope \}\)" \/>/)
  assert.match(scopes, /data-table__cell-meta">—<\/span>/)

  const createdBy = slotText(view, 'createdBy')
  assert.match(createdBy, /<cell-text :text="userName\(row\.created_by_user_id\)" \/>/)

  const expiresAt = slotText(view, 'expiresAt')
  assert.match(expiresAt, /<cell-text v-if="row\.expires_at > 0" :text="formatUnix\(row\.expires_at\)" \/>/)
  assert.match(expiresAt, /<cell-text v-else :text="T\('DeviceTokenNever'\)" \/>/)

  const state = slotText(view, 'state')
  assert.match(state, /<el-tag :type="tokenStateTagType\(stateOf\(row\)\)">\{\{ T\(tokenStateKey\(stateOf\(row\)\)\) \}\}<\/el-tag>/)

  const lastUsed = slotText(view, 'lastUsed')
  assert.match(lastUsed, /<cell-text v-if="row\.last_used_at > 0" :text="formatUnix\(row\.last_used_at\)" \/>/)
  assert.match(lastUsed, /<cell-text v-else :text="T\('DeviceTokenNever'\)" \/>/)
  // The create picker and validation stay on the current browser-local input model.
  assert.match(view, /<el-date-picker v-model="createDialog\.expiresAt" type="datetime" style="width: 100%"\/>/)
  assert.match(view, /validateTokenForm\(createDialog\)/)
  assert.match(view, /buildTokenPayload\(createDialog\)/)

  for (const lang of ['en', 'ru', 'zh_CN']) {
    const catalog = JSON.parse(src(`utils/i18n/${lang}.json`))
    for (const key of [
      'DeviceTokenNever', 'SessionExpired', 'SessionNotExpired', 'SessionExpiryUnknown', 'Forever',
    ]) {
      assert.ok(typeof catalog[key]?.One === 'string' && catalog[key].One.trim(), `${lang} ${key}`)
    }
  }
})

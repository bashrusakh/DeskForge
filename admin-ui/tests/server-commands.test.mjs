import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { parseUsage, usageColumns } from '../src/views/rustdesk/usage.mjs'
import { parseIpList, listActionsDisabled, ipListOption } from '../src/views/rustdesk/ipList.mjs'
import { parseRelayConfig, relayOption } from '../src/views/rustdesk/relayConfig.mjs'
import {
  COMMAND_AVAILABLE,
  COMMAND_HELP_MISSING,
  COMMAND_PROBE_FAILED,
  commandHelpStatus,
  mustLoginSupported,
  classifyCommandHelp,
} from '../src/views/rustdesk/commandCapabilities.mjs'
import { getColumnProps } from '../src/components/ui/dataTableColumns.mjs'

const catalogs = Object.fromEntries(['en', 'ru', 'zh_CN'].map(lang => [
  lang,
  JSON.parse(readFileSync(new URL('../src/utils/i18n/' + lang + '.json', import.meta.url), 'utf8')),
]))
const translate = (lang, key) => catalogs[lang][key]?.One

test('parseUsage splits lines on CRLF, trims each line and splits columns on whitespace', () => {
  for (const raw of [null, undefined, 42, {}, ['1 2']]) {
    assert.deepEqual(parseUsage(raw), [])
  }
  assert.deepEqual(parseUsage(''), [])
  assert.deepEqual(parseUsage(' \r\n\t\n'), [])
  assert.deepEqual(
    parseUsage('  192.0.2.10\t1   2 3  4 5 \r\n\r\n 198.51.100.27 6 7 8 9 10\n  '),
    [
      ['192.0.2.10', '1', '2', '3', '4', '5'],
      ['198.51.100.27', '6', '7', '8', '9', '10'],
    ],
  )
  assert.deepEqual(parseUsage('192.0.2.10: 30s 12.50MB 128kb/s 41kb/s 52kb/s\n2001:db8::1: 60s 840.00MB 96kb/s 28kb/s 31kb/s\n'), [
    ['192.0.2.10:', '30s', '12.50MB', '128kb/s', '41kb/s', '52kb/s'],
    ['2001:db8::1:', '60s', '840.00MB', '96kb/s', '28kb/s', '31kb/s'],
  ])
  assert.deepEqual(parseUsage('single'), [['single']])
})

test('usageColumns keeps localized descriptors and aligns numeric and date columns through DataTable sizing', () => {
  const columns = usageColumns(key => translate('en', key))
  assert.deepEqual(columns, [
    { prop: '0', label: 'IP', type: 'text' },
    { prop: '1', label: 'Time', type: 'date' },
    { prop: '2', label: 'Total', type: 'number' },
    { prop: '3', label: 'Highest', type: 'number' },
    { prop: '4', label: 'Average', type: 'number' },
    { prop: '5', label: 'Speed', type: 'number' },
  ])
  assert.deepEqual(columns.map(column => column.prop), ['0', '1', '2', '3', '4', '5'])

  const props = columns.map(column => getColumnProps(column))
  assert.equal(props[0].align, 'left')
  assert.equal(props[0].headerAlign, 'left')
  assert.equal(props[0].minWidth, 150)
  assert.equal(props[0].width, undefined)
  assert.equal(props[1].align, 'left')
  assert.equal(props[1].width, 156)
  assert.equal(props[1].minWidth, undefined)
  for (const numeric of props.slice(2)) {
    assert.equal(numeric.align, 'right')
    assert.equal(numeric.headerAlign, 'right')
    assert.equal(numeric.minWidth, 120)
    assert.equal(numeric.width, undefined)
  }
  for (const column of props) {
    assert.equal('type' in column, false)
  }

  for (const lang of ['en', 'ru', 'zh_CN']) {
    const localized = usageColumns(key => translate(lang, key))
    assert.deepEqual(localized.map(column => column.prop), ['0', '1', '2', '3', '4', '5'])
    assert.deepEqual(localized.map(column => column.type), ['text', 'date', 'number', 'number', 'number', 'number'])
    for (const column of localized) {
      assert.equal(typeof column.label, 'string', `${lang} column ${column.prop} label`)
      assert.ok(column.label.trim().length > 0, `${lang} column ${column.prop} label is empty`)
    }
  }
  for (const key of ['CommandUsageIp', 'CommandUsageTime', 'CommandUsageTotal', 'CommandUsageHighest', 'CommandUsageAvg', 'CommandUsageSpeed']) {
    for (const lang of ['en', 'ru', 'zh_CN']) {
      assert.ok(typeof translate(lang, key) === 'string' && translate(lang, key).trim(), `${lang} missing ${key}`)
    }
  }
})

test('parseIpList preserves the current newline filtering behavior', () => {
  for (const raw of [null, undefined, 7, {}, []]) {
    assert.deepEqual(parseIpList(raw), [])
  }
  assert.deepEqual(parseIpList(''), [])
  assert.deepEqual(parseIpList('\n\n'), [])
  assert.deepEqual(parseIpList('192.0.2.10\r\n192.0.2.11'), ['192.0.2.10', '192.0.2.11'])
  assert.deepEqual(parseIpList('\n192.0.2.10\n\n192.0.2.11\n'), ['192.0.2.10', '192.0.2.11'])
  assert.deepEqual(parseIpList('192.0.2.10\n  \n\t\n192.0.2.11'), ['192.0.2.10', '  ', '\t', '192.0.2.11'])
  assert.deepEqual(parseIpList(' 192.0.2.10 \r\n192.0.2.11'), [' 192.0.2.10 ', '192.0.2.11'])
})

test('listActionsDisabled disables every flag combination until all conditions are clear', () => {
  const flags = ['canSend', 'loading', 'busy', 'loaded', 'failed']
  for (let mask = 0; mask < 32; mask++) {
    const state = {}
    flags.forEach((flag, index) => {
      const bit = !!(mask & (1 << index))
      state[flag] = flag === 'canSend' || flag === 'loaded' ? !bit : bit
    })
    const expected = !state.canSend || state.loading || state.busy || !state.loaded || state.failed
    assert.equal(listActionsDisabled(state), expected, JSON.stringify(state))
  }
  assert.equal(listActionsDisabled({ canSend: true, loading: false, busy: false, loaded: true, failed: false }), false)
  assert.equal(listActionsDisabled({ canSend: false, loading: false, busy: false, loaded: true, failed: false }), true)
  assert.equal(listActionsDisabled({ canSend: true, loading: true, busy: false, loaded: true, failed: false }), true)
  assert.equal(listActionsDisabled({ canSend: true, loading: false, busy: true, loaded: true, failed: false }), true)
  assert.equal(listActionsDisabled({ canSend: true, loading: false, busy: false, loaded: false, failed: false }), true)
  assert.equal(listActionsDisabled({ canSend: true, loading: false, busy: false, loaded: true, failed: true }), true)
})

test('ipListOption trims input and rejects empty values and the all sentinel', () => {
  for (const input of [null, undefined, 9, {}, ['a'], []]) {
    assert.equal(ipListOption(input), '')
  }
  assert.equal(ipListOption(''), '')
  assert.equal(ipListOption('   '), '')
  assert.equal(ipListOption('all'), '')
  assert.equal(ipListOption('  all  '), '')
  assert.equal(ipListOption('ALL'), 'ALL')
  assert.equal(ipListOption(' 192.0.2.10 '), '192.0.2.10')
  assert.equal(ipListOption(' 192.0.2.10|192.0.2.11 '), '192.0.2.10|192.0.2.11')
  assert.equal(ipListOption('192.0.2.10,192.0.2.11'), '192.0.2.10,192.0.2.11')
  assert.equal(ipListOption(' not-all '), 'not-all')
})

test('parseRelayConfig accepts only a successful envelope with valid servers and locked fields', () => {
  assert.equal(parseRelayConfig(null), null)
  assert.equal(parseRelayConfig(undefined), null)
  assert.equal(parseRelayConfig(false), null)
  assert.equal(parseRelayConfig({ code: 101, data: '{"servers":[],"locked":false}' }), null)
  assert.equal(parseRelayConfig({ code: '0', data: '{"servers":[],"locked":false}' }), null)
  for (const data of [null, undefined, 42, {}, [], true]) {
    assert.equal(parseRelayConfig({ code: 0, data }), null)
  }
  assert.equal(parseRelayConfig({ code: 0, data: 'not json' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: 'null' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: '[]' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: '"str"' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: '{"locked":false}' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: '{"servers":"x","locked":false}' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: '{"servers":["a",1],"locked":false}' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: '{"servers":["a"]}' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: '{"servers":["a"],"locked":"false"}' }), null)
  assert.equal(parseRelayConfig({ code: 0, data: '{"servers":["a"],"locked":0}' }), null)

  assert.deepEqual(parseRelayConfig({ code: 0, data: '{"servers":["relay.example:21117"],"locked":false}' }),
    { servers: ['relay.example:21117'], locked: false })
  assert.deepEqual(parseRelayConfig({ code: 0, data: '{"servers":[],"locked":true}' }),
    { servers: [], locked: true })
  assert.deepEqual(parseRelayConfig({ code: 0, data: '{"servers":["a","b"],"locked":true,"extra":1}' }),
    { servers: ['a', 'b'], locked: true, extra: 1 })
})

test('relayOption normalizes comma-separated lists and rejects empty segments or non-strings', () => {
  for (const input of [null, undefined, 5, {}, []]) {
    assert.equal(relayOption(input), '')
  }
  assert.equal(relayOption(''), '')
  assert.equal(relayOption('   '), '')
  assert.equal(relayOption(' relay.example:21117 '), 'relay.example:21117')
  assert.equal(relayOption(' relay1:21117 , relay2:21117 '), 'relay1:21117,relay2:21117')
  assert.equal(relayOption('relay1:21117, relay2:21117'), 'relay1:21117,relay2:21117')
  assert.equal(relayOption('relay1:21117,,relay2:21117'), '')
  assert.equal(relayOption('relay1:21117,   ,relay2:21117'), '')
  assert.equal(relayOption('relay1:21117,'), '')
  assert.equal(relayOption(',relay1:21117'), '')
  assert.equal(relayOption(' , '), '')
})

test('commandHelpStatus distinguishes available help, missing help and probe failures', () => {
  assert.equal(commandHelpStatus({ code: 0, data: 'usage' }), COMMAND_AVAILABLE)
  assert.equal(commandHelpStatus({ code: 0, data: '  must-login  ' }), COMMAND_AVAILABLE)
  assert.equal(commandHelpStatus({ code: 0, data: '' }), COMMAND_HELP_MISSING)
  assert.equal(commandHelpStatus({ code: 0, data: '   \n\t ' }), COMMAND_HELP_MISSING)
  assert.equal(commandHelpStatus({ code: 0 }), COMMAND_HELP_MISSING)
  assert.equal(commandHelpStatus({ code: 0, data: null }), COMMAND_HELP_MISSING)
  assert.equal(commandHelpStatus({ code: 0, data: {} }), COMMAND_HELP_MISSING)
  assert.equal(commandHelpStatus({ code: 0, data: 12 }), COMMAND_HELP_MISSING)
  assert.equal(commandHelpStatus({ code: 101, message: 'failed' }), COMMAND_PROBE_FAILED)
  assert.equal(commandHelpStatus({ code: 101, data: 'usage' }), COMMAND_PROBE_FAILED)
  assert.equal(commandHelpStatus({ code: -1, data: 'usage' }), COMMAND_PROBE_FAILED)
  assert.equal(commandHelpStatus(null), COMMAND_PROBE_FAILED)
  assert.equal(commandHelpStatus(undefined), COMMAND_PROBE_FAILED)
  assert.equal(commandHelpStatus(false), COMMAND_PROBE_FAILED)
})

test('mustLoginSupported requires available help that mentions the must-login line', () => {
  assert.equal(mustLoginSupported({ code: 0, data: 'must-login\nalways-use-relay' }), true)
  assert.equal(mustLoginSupported({ code: 0, data: 'always-use-relay\nmust-login' }), true)
  assert.equal(mustLoginSupported({ code: 0, data: 'prefix must-login suffix' }), true)
  assert.equal(mustLoginSupported({ code: 0, data: 'always-use-relay' }), false)
  assert.equal(mustLoginSupported({ code: 0, data: 'MUST_LOGIN: true' }), false)
  assert.equal(mustLoginSupported({ code: 0, data: '' }), false)
  assert.equal(mustLoginSupported({ code: 0, data: '   ' }), false)
  assert.equal(mustLoginSupported({ code: 0, data: 42 }), false)
  assert.equal(mustLoginSupported({ code: 101, data: 'must-login' }), false)
  assert.equal(mustLoginSupported(null), false)
})

test('classifyCommandHelp only accepts must-login support for the ID target', () => {
  const idTarget = '21115'
  const relayTarget = '21117'
  const supported = { code: 0, data: 'must-login\nalways-use-relay' }
  assert.deepEqual(classifyCommandHelp(supported, idTarget, idTarget), {
    status: COMMAND_AVAILABLE,
    mustLoginSupported: true,
  })
  assert.deepEqual(classifyCommandHelp(supported, relayTarget, idTarget), {
    status: COMMAND_AVAILABLE,
    mustLoginSupported: false,
  })
  assert.deepEqual(classifyCommandHelp(supported, 'unknown', idTarget), {
    status: COMMAND_AVAILABLE,
    mustLoginSupported: false,
  })
  assert.deepEqual(classifyCommandHelp({ code: 0, data: 'always-use-relay' }, idTarget, idTarget), {
    status: COMMAND_AVAILABLE,
    mustLoginSupported: false,
  })
  assert.deepEqual(classifyCommandHelp({ code: 0, data: '' }, idTarget, idTarget), {
    status: COMMAND_HELP_MISSING,
    mustLoginSupported: false,
  })
  assert.deepEqual(classifyCommandHelp({ code: 101, data: 'must-login' }, idTarget, idTarget), {
    status: COMMAND_PROBE_FAILED,
    mustLoginSupported: false,
  })
  assert.deepEqual(classifyCommandHelp(null, relayTarget, idTarget), {
    status: COMMAND_PROBE_FAILED,
    mustLoginSupported: false,
  })
})

test('localized command titles contain no parenthesized aliases in every locale', () => {
  const titles = ['CommandRelayServers', 'CommandMustLogin', 'CommandAlwaysRelay', 'CommandBlocklist', 'CommandBlacklist', 'CommandUsage']
  for (const lang of ['en', 'ru', 'zh_CN']) {
    for (const key of titles) {
      const value = translate(lang, key)
      assert.equal(typeof value, 'string', `${lang} ${key}`)
      assert.ok(value.trim().length > 0, `${lang} ${key} is empty`)
      assert.doesNotMatch(value, /[()]/, `${lang} ${key}`)
    }
  }
})

import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import vm from 'node:vm'

const source = readFileSync(new URL('../src/utils/i18n.ts', import.meta.url), 'utf8')
const trans = Object.fromEntries([['ru','ru'],['en','en'],['zh-CN','zh_CN']].map(([lang, file]) => [lang, JSON.parse(readFileSync(new URL('../src/utils/i18n/' + file + '.json', import.meta.url), 'utf8'))]))
const setting = { lang: 'ru' }
const context = vm.createContext({ trans, useAppStore: () => ({ setting }) })
const script = new Bun.Transpiler({ loader: 'ts' }).transformSync(source.slice(source.indexOf('export function T')))
vm.runInContext(script.replace(/^export /gm, ''), context)
const T = context.T

test('Russian relative time uses correct one/few/many endings', () => {
  const counts = [0, 1, 2, 5, 11, 21, 22, 25, 101]
  for (const [key, one, few, many] of [
    ['MinutesAgo', 'минуту', 'минуты', 'минут'],
    ['HoursAgo', 'час', 'часа', 'часов'],
    ['DaysAgo', 'день', 'дня', 'дней'],
    ['MonthsAgo', 'месяц', 'месяца', 'месяцев'],
    ['YearsAgo', 'год', 'года', 'лет'],
  ]) {
    const expected = [many, one, few, many, many, one, few, many, one]
    counts.forEach((n, i) => assert.equal(T(key, { param: n }, n), n + ' ' + expected[i] + ' назад'))
  }
})

test('Russian durations and less-than filters use their own grammatical case', () => {
  for (const [key, one, few, many] of [
    ['Minutes', 'минута', 'минуты', 'минут'],
    ['Hours', 'час', 'часа', 'часов'],
    ['Days', 'день', 'дня', 'дней'],
    ['Weeks', 'неделя', 'недели', 'недель'],
    ['Months', 'месяц', 'месяца', 'месяцев'],
  ]) {
    for (const [n, ending] of [[1, one], [2, few], [5, many], [21, one], [22, few], [25, many]]) {
      assert.equal(T(key, { param: n }, n), n + ' ' + ending)
    }
  }
  assert.equal(T('MinutesLess', { param: 21 }, 21), 'Менее 21 минуты')
  assert.equal(T('HoursLess', { param: 22 }, 22), 'Менее 22 часов')
  assert.equal(T('DaysLess', { param: 5 }, 5), 'Менее 5 дней')
})

test('English, Chinese and ordinary labels retain existing behavior', () => {
  for (const lang of ['en', 'zh-CN']) {
    setting.lang = lang
    for (const n of [0, 1, 2, 5, 11, 21, 22, 25, 101]) {
      const entry = trans[lang].MinutesAgo
      assert.equal(T('MinutesAgo', { param: n }, n), (n > 1 ? entry.Other || entry.One : entry.One).replace('{param}', n))
    }
  }
  setting.lang = 'ru'
  assert.equal(T('Peer'), trans.ru.Peer.One)
  assert.equal(T('Peer', undefined, 2), trans.ru.Peer.Other)
  assert.equal(T('RecordCount', { count: 0 }), 'Записей: 0')
  assert.equal(T('RecordCount', null), 'Записей: {count}')
  assert.equal(T('unknown-test-key'), 'unknown-test-key')
})

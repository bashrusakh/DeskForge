import test from 'node:test'
import assert from 'node:assert/strict'
import { createPinia, setActivePinia } from 'pinia'
import en from '../src/i18n/en.json' with { type: 'json' }
import ru from '../src/i18n/ru.json' with { type: 'json' }
import zh from '../src/i18n/zh.json' with { type: 'json' }
import { normalizeLang, persistLang, resolveLang, storageCode } from '../src/i18n/lang.ts'
import { translate, useI18n } from '../src/i18n/index.ts'
import { useSessionStore } from '../src/store/session.ts'

const catalogs = { en, ru, zh }

test('every locale has exactly the English key set', () => {
  const keys = Object.keys(en).sort()
  assert.ok(keys.length > 0)
  for (const [lang, catalog] of Object.entries(catalogs)) {
    assert.deepEqual(Object.keys(catalog).sort(), keys, `${lang} keys differ from en`)
  }
})

test('every entry has a non-empty One and an optional non-empty Other', () => {
  for (const [lang, catalog] of Object.entries(catalogs)) {
    for (const [key, entry] of Object.entries(catalog)) {
      assert.equal(typeof entry.One, 'string', `${lang}.${key}.One`)
      assert.ok(entry.One.length > 0, `${lang}.${key}.One is empty`)
      if ('Other' in entry) {
        assert.equal(typeof entry.Other, 'string', `${lang}.${key}.Other`)
        assert.ok(entry.Other.length > 0, `${lang}.${key}.Other is empty`)
      }
    }
  }
})

test('translations keep the placeholders of their English source', () => {
  const tokens = (value) => [...value.matchAll(/{(\w+)}/g)].map((match) => match[1]).sort()
  for (const [key, source] of Object.entries(en)) {
    for (const lang of ['ru', 'zh']) {
      assert.deepEqual(tokens(catalogs[lang][key].One), tokens(source.One), `${lang}.${key}.One`)
      if (source.Other) {
        const other = catalogs[lang][key].Other
        assert.equal(typeof other, 'string', `${lang}.${key}.Other is missing`)
        assert.deepEqual(tokens(other), tokens(source.Other), `${lang}.${key}.Other`)
      }
    }
  }
})

test('translate falls back from a missing locale key to English, then to the key', () => {
  assert.equal(translate('ru', 'Connect'), 'Подключиться')
  assert.equal(translate('en', 'Connect'), 'Connect')
  const saved = ru.Connect
  delete ru.Connect
  try {
    assert.equal(translate('ru', 'Connect'), 'Connect')
  } finally {
    ru.Connect = saved
  }
  assert.equal(translate('ru', 'NoSuchKey'), 'NoSuchKey')
})

test('translate interpolates params and picks Other for plurals', () => {
  assert.equal(
    translate('en', 'GuestSessionDescription', { id: '42' }),
    'Connected through a share link to 42.'
  )
  assert.equal(translate('en', 'ChatUnread', { count: 1 }, 1), 'Chat, 1 unread message')
  assert.equal(translate('en', 'ChatUnread', { count: 3 }, 3), 'Chat, 3 unread messages')
  // Unknown placeholders stay literal instead of being dropped.
  assert.equal(
    translate('en', 'GuestSessionDescription', {}),
    'Connected through a share link to {id}.'
  )
})

test('language tags map to the three catalogs', () => {
  assert.equal(normalizeLang('zh-CN'), 'zh')
  assert.equal(normalizeLang('zh-cn'), 'zh')
  assert.equal(normalizeLang('ru-RU'), 'ru')
  assert.equal(normalizeLang('en-US'), 'en')
  assert.equal(normalizeLang('de-DE'), null)
  assert.equal(normalizeLang(null), null)

  assert.equal(resolveLang('zh-CN', 'en-US'), 'zh')
  assert.equal(resolveLang(null, 'ru-RU'), 'ru')
  assert.equal(resolveLang('', 'de-DE'), 'en')

  // The admin panel keys its catalogs by zh-CN, so the shared entry keeps it.
  assert.equal(storageCode('zh'), 'zh-CN')
  assert.equal(storageCode('ru'), 'ru')
})

test('the store persists the selected language and t() follows it', () => {
  const written = []
  const previous = globalThis.localStorage
  globalThis.localStorage = {
    getItem: () => null,
    setItem: (key, value) => written.push([key, value]),
    removeItem: () => {},
  }
  try {
    setActivePinia(createPinia())
    const store = useSessionStore()
    assert.equal(store.lang, 'en')

    const { t } = useI18n()
    assert.equal(t('Connect'), 'Connect')

    store.setLang('zh')
    assert.equal(store.lang, 'zh')
    assert.deepEqual(written, [['lang', 'zh-CN']])
    assert.equal(t('Connect'), '连接')

    persistLang('ru')
    assert.deepEqual(written.at(-1), ['lang', 'ru'])
  } finally {
    if (previous === undefined) delete globalThis.localStorage
    else globalThis.localStorage = previous
  }
})

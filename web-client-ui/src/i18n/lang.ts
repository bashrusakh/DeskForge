// Language resolution shared by the session store and the i18n catalog.
// Codes stay short (en/ru/zh) inside the UI; the admin panel's zh-CN form is
// accepted on read and written back on save so both UIs share localStorage.
export type Lang = 'en' | 'ru' | 'zh'

export const LANGS: readonly Lang[] = ['en', 'ru', 'zh']

export function normalizeLang(value: string | null | undefined): Lang | null {
  if (!value) return null
  const tag = value.toLowerCase()
  if (tag === 'en' || tag.startsWith('en-')) return 'en'
  if (tag === 'ru' || tag.startsWith('ru-')) return 'ru'
  if (tag === 'zh' || tag.startsWith('zh-')) return 'zh'
  return null
}

export function readStoredLang(): string | null {
  try {
    return typeof localStorage !== 'undefined' ? localStorage.getItem('lang') : null
  } catch {
    return null
  }
}

export function readNavigatorLanguage(): string {
  return typeof navigator !== 'undefined' ? navigator.language : ''
}

// localStorage 'lang' -> navigator.language -> 'en'.
export function resolveLang(
  stored: string | null = readStoredLang(),
  navigatorLanguage: string = readNavigatorLanguage()
): Lang {
  return normalizeLang(stored) ?? normalizeLang(navigatorLanguage) ?? 'en'
}

// The admin panel keys its catalogs and Element Plus packs by zh-CN, so the
// shared 'lang' entry keeps that spelling even though this UI uses 'zh'.
export function storageCode(lang: Lang): string {
  return lang === 'zh' ? 'zh-CN' : lang
}

export function persistLang(lang: Lang): void {
  try {
    if (typeof localStorage !== 'undefined') localStorage.setItem('lang', storageCode(lang))
  } catch {
    // Storage unavailable: the in-memory language still applies.
  }
}

import en from '@/utils/i18n/en.json'
import zhCN from '@/utils/i18n/zh_CN.json'
import ru from '@/utils/i18n/ru.json'
import { useAppStore } from '@/store/app'

// A locale entry is a form map: One/Other, plus Few/Many for Russian plurals.
export type TranslationEntry = Record<string, string | undefined>
type TranslationTable = Record<string, TranslationEntry>

const trans: Record<string, TranslationTable> = {
  'en': en,
  'zh-CN': zhCN,
  'ru': ru,
}

export function T (key: string, params?: unknown, num?: number): string
export function T (key: string | undefined, params?: unknown, num?: number): string | undefined
export function T (key: string | undefined, params?: unknown, num?: number): string | undefined {
  const appStore = useAppStore()
  const lang = appStore.setting.lang
  const tran = key === undefined ? undefined : trans[lang]?.[key]
  if (!tran) {
    return key
  }
  // Only entries with explicit cardinal forms use Russian plural rules.
  // Calls without a count and legacy two-form labels keep their old semantics.
  let msg = (num ?? 0) > 1 ? (tran.Other || tran.One) : tran.One
  if (lang === 'ru' && Number.isFinite(num) && tran.Few && tran.Many) {
    const category = new Intl.PluralRules('ru').select(num as number)
    const form = category[0].toUpperCase() + category.slice(1)
    msg = tran[form] || msg
  }
  // Guard: missing translation form (e.g. no .One in a locale) — don't crash callers.
  if (typeof msg !== 'string') {
    return key
  }
  //msg 是这样 {name} is name
  //params 是这样 {name: 'zhangsan'}
  //替换. params may be undefined/null/primitive (callers like T('Confirm?') or
  //a typo'd T('X', 'foo')). `k in primitive` throws TypeError, so coerce to {}
  //unless it's actually an object. Use `k in` (not `||`) once we have an object,
  //so valid falsy values (0, false, "") aren't dropped back to the literal
  //placeholder.
  const safeParams: Record<string, unknown> = (params && typeof params === 'object') ? params as Record<string, unknown> : {}
  return msg.replace(/{(\w+)}/g, function (match: string, k: string): string {
    return k in safeParams ? String(safeParams[k]) : match
  })
}

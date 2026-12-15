// Element Plus locale packs for the installed on-demand subset. The admin
// panel wraps its layout in ElConfigProvider with the same packs, so both UIs
// switch component copy (pagination, selects, dialogs) in lockstep with the
// app language.
import en from 'element-plus/es/locale/lang/en'
import ru from 'element-plus/es/locale/lang/ru'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import type { Lang } from './lang.ts'

export const elementLocales: Record<Lang, typeof en> = { en, ru, zh: zhCn }

export function elementLocale(lang: Lang) {
  return elementLocales[lang] ?? elementLocales.en
}

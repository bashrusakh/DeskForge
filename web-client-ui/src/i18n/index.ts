// Message catalog lookup for the web client. The shape matches the admin
// panel's custom {Key:{One,Other}} JSON so translators see one convention;
// there is no vue-i18n dependency.
import en from './en.json' with { type: 'json' }
import ru from './ru.json' with { type: 'json' }
import zh from './zh.json' with { type: 'json' }
import { useSessionStore } from '../store/session.ts'
import type { Lang } from './lang.ts'

export interface MessageEntry {
  One?: string
  Other?: string
}

export type MessageParams = Record<string, string | number>

export const catalogs: Record<Lang, Record<string, MessageEntry>> = { en, ru, zh }

export function interpolate(message: string, params?: MessageParams): string {
  if (!params) return message
  return message.replace(/{(\w+)}/g, (match, key: string) =>
    Object.prototype.hasOwnProperty.call(params, key) ? String(params[key]) : match
  )
}

function pick(entry: MessageEntry | undefined, count: number): string | undefined {
  if (!entry) return undefined
  const message = count > 1 ? entry.Other ?? entry.One : entry.One
  return typeof message === 'string' ? message : undefined
}

// Missing key -> English -> the key itself, mirroring the admin T() fallback.
export function translate(
  lang: Lang,
  key: string,
  params?: MessageParams,
  count = 0
): string {
  const message = pick(catalogs[lang]?.[key], count) ?? pick(catalogs.en[key], count)
  return message === undefined ? key : interpolate(message, params)
}

// Composable: the language lives in the session store, so every component
// that calls t() re-renders when the selector changes it.
export function useI18n() {
  const store = useSessionStore()
  function t(key: string, params?: MessageParams, count = 0): string {
    return translate(store.lang, key, params, count)
  }
  return { t }
}

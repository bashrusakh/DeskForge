import { computed } from 'vue'
import { useAppStore } from '@/store/app'
import {
  appLocaleTag,
  formatDateTime as formatDisplayDateTime,
  resolveEffectiveTimeZone,
  timeZoneLabel,
  type DisplayTimeFormatOptions,
} from '@/utils/displayTime.ts'

// Reactive bridge between the app preference store and the pure formatters.
// Every helper reads computed refs, so templates and computed values update
// immediately when the language or display time zone changes.
export function useDisplayTime () {
  const appStore = useAppStore()
  const locale = computed(() => appLocaleTag(appStore.setting.lang))
  const preference = computed(() => appStore.setting.displayTimezone)
  const timeZone = computed(() => resolveEffectiveTimeZone(preference.value))
  const effectiveTimeZoneLabel = computed(() => timeZoneLabel(timeZone.value, locale.value))

  const formatDateTime = (value: unknown, options: DisplayTimeFormatOptions = {}): string =>
    formatDisplayDateTime(value, {
      ...options,
      locale: options.locale ?? locale.value,
      timeZone: options.timeZone ?? timeZone.value,
    })

  return {
    locale,
    preference,
    timeZone,
    effectiveTimeZoneLabel,
    formatDateTime,
  }
}

<template>
  <el-popover
      v-model:visible="open"
      trigger="click"
      role="dialog"
      :title="T('Timezone')"
      placement="bottom-end"
      :width="360"
      popper-class="timezone-popover"
      :show-arrow="false"
      @show="focusSelect"
  >
    <template #reference>
      <button
          ref="triggerRef"
          type="button"
          class="timezone-trigger"
          :aria-label="triggerLabel"
          aria-haspopup="dialog"
          :aria-expanded="open"
      >
        <el-icon aria-hidden="true"><Clock /></el-icon>
        <span class="timezone-trigger__zone">{{ shortZone }}</span>
      </button>
    </template>
    <div
        ref="panelRef"
        class="timezone-panel"
        @keydown.esc.stop.prevent="closeAndFocus"
    >
      <label :id="labelId" class="timezone-label" :for="selectId">{{ T('Timezone') }}</label>
      <p :id="helpId" class="timezone-help">{{ T('TimezoneHelp') }}</p>
      <el-select
          :id="selectId"
          ref="selectRef"
          v-model="selectedPreference"
          class="timezone-select"
          filterable
          :no-match-text="T('TimezoneNoMatch')"
          :no-data-text="T('TimezoneNoMatch')"
          :aria-describedby="`${helpId} ${effectiveId}`"
          popper-class="timezone-select-popper"
      >
        <el-option
            v-for="option in zoneChoices"
            :key="option.value"
            :label="option.label"
            :value="option.value"
        />
      </el-select>
      <p :id="effectiveId" class="timezone-effective" role="status">
        {{ T('TimezoneEffective', { zone: display.effectiveTimeZoneLabel.value }) }}
      </p>
      <p class="timezone-note">{{ T('TimezoneFilterNote') }}</p>
    </div>
  </el-popover>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { Clock } from '@element-plus/icons-vue'
import { T } from '@/utils/i18n'
import { useAppStore } from '@/store/app'
import { useDisplayTime } from '@/composables/useDisplayTime.ts'
import {
  BROWSER_TIMEZONE,
  isValidTimeZone,
  timeZoneLabel,
  timeZoneOffsetLabel,
  timeZoneOptions,
} from '@/utils/displayTime.ts'

interface TimeZoneOption {
  value: string
  label: string
}

interface SelectControl {
  focus: () => void
}

const appStore = useAppStore()
const display = useDisplayTime()
const labelId = 'timezone-label'
const selectId = 'timezone-select'
const helpId = 'timezone-help'
const effectiveId = 'timezone-effective'

const triggerRef = ref<HTMLButtonElement | null>(null)
const panelRef = ref<HTMLElement | null>(null)
const selectRef = ref<SelectControl | null>(null)
const open = ref(false)
const choicesLoaded = ref(false)

const selectedPreference = computed({
  get: () => appStore.setting.displayTimezone,
  set: (value: string) => appStore.setDisplayTimezone(value),
})

const shortZone = computed(() => timeZoneOffsetLabel(display.timeZone.value, display.locale.value))
const triggerLabel = computed(() => T('TimezoneTriggerLabel', { zone: display.effectiveTimeZoneLabel.value }))

const zoneChoices = computed<TimeZoneOption[]>(() => {
  if (!choicesLoaded.value) return []
  const locale = display.locale.value
  const now = new Date()
  const manual = display.preference.value
  let zones = timeZoneOptions()
  if (manual !== BROWSER_TIMEZONE && isValidTimeZone(manual) && !zones.includes(manual)) {
    const rest = zones.filter(zone => zone !== 'UTC')
    rest.push(manual)
    rest.sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
    zones = ['UTC', ...rest]
  }
  return [
    { value: BROWSER_TIMEZONE, label: T('TimezoneBrowserLocal') },
    ...zones.map(zone => ({ value: zone, label: timeZoneLabel(zone, locale, now) })),
  ]
})

const focusSelect = (): void => {
  nextTick(() => {
    const input = panelRef.value?.querySelector<HTMLElement>('#' + selectId)
    input?.setAttribute('aria-describedby', `${helpId} ${effectiveId}`)
    selectRef.value?.focus()
  })
}

const close = (): void => {
  open.value = false
}

const closeAndFocus = (): void => {
  close()
  nextTick(() => triggerRef.value?.focus())
}

const onDocumentPointerDown = (event: PointerEvent): void => {
  if (!open.value) return
  const target = event.target
  if (!(target instanceof Node)) return
  if (triggerRef.value?.contains(target) || panelRef.value?.contains(target)) return
  if (target instanceof Element && target.closest('.timezone-select-popper')) return
  close()
}

const onDocumentKeydown = (event: KeyboardEvent): void => {
  if (!open.value || event.key !== 'Escape' || event.isComposing) return
  event.preventDefault()
  event.stopPropagation()
  closeAndFocus()
}

const attachListeners = (): void => {
  document.addEventListener('pointerdown', onDocumentPointerDown, true)
  document.addEventListener('keydown', onDocumentKeydown, true)
}

const detachListeners = (): void => {
  document.removeEventListener('pointerdown', onDocumentPointerDown, true)
  document.removeEventListener('keydown', onDocumentKeydown, true)
}

watch(open, visible => {
  if (visible) {
    choicesLoaded.value = true
    attachListeners()
    focusSelect()
  } else {
    detachListeners()
  }
})

onBeforeUnmount(detachListeners)
</script>

<style scoped lang="scss">
.timezone-trigger {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-height: 36px;
  max-width: 120px;
  padding: 0 10px;
  border: 1px solid var(--color-border);
  border-radius: 12px;
  background: var(--color-surface);
  color: var(--color-text);
  font: inherit;
  white-space: nowrap;
  cursor: pointer;
}

@media (max-width: 640px) {
  .timezone-trigger {
    max-width: 92px;
    padding: 0 8px;
  }
}

@media (max-width: 480px) {
  .timezone-trigger {
    width: 36px;
    max-width: 36px;
    padding: 0;
    justify-content: center;
  }

  .timezone-trigger__zone {
    display: none;
  }
}

.timezone-trigger:hover {
  border-color: var(--color-border-strong);
}

.timezone-trigger:focus-visible {
  outline: 2px solid var(--focus-ring-color);
  outline-offset: 2px;
}

.timezone-trigger__zone {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  font-size: var(--font-size-secondary);
  font-weight: 600;
}

.timezone-panel {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  min-width: 0;
}

.timezone-label {
  color: var(--color-text);
  font-weight: 600;
}

.timezone-help,
.timezone-note,
.timezone-effective {
  margin: 0;
  font-size: 12px;
  line-height: 1.4;
  overflow-wrap: anywhere;
}

.timezone-help,
.timezone-note {
  color: var(--color-muted);
}

.timezone-effective {
  color: var(--color-text);
}

.timezone-select {
  width: 100%;
  max-width: 100%;
}

.timezone-select :deep(.el-select__selected-item) {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>

<style lang="scss">
.el-popper.timezone-popover {
  max-width: calc(100vw - 24px);
}

.el-popper.timezone-popover .el-popover__title {
  display: none;
}

.timezone-select-popper .el-select-dropdown__item {
  height: auto;
  min-height: 34px;
  padding-top: 6px;
  padding-bottom: 6px;
  line-height: 1.35;
  white-space: normal;
  overflow-wrap: anywhere;
}
</style>

<template>
  <div class="filter-bar">
    <div v-if="title || subtitle" class="filter-bar__header">
      <div v-if="title" class="filter-bar__title">{{ title }}</div>
      <div v-if="subtitle" class="filter-bar__subtitle">{{ subtitle }}</div>
    </div>
    <el-form
      v-if="fields.length"
      class="filter-bar__form"
      label-position="top"
      :model="filters"
      size="small"
      @submit.prevent="$emit('filter')"
    >
      <div class="filter-bar__row">
        <div class="filter-bar__fields">
          <el-form-item
            v-for="field in visibleFields"
            :key="field.key"
            :label="field.label"
            :error="fieldError(field)"
            :class="['filter-bar__field', { 'filter-bar__field--span-2': field.span === 2 }]"
          >
            <div class="filter-bar__control">
              <component
                :is="resolveFieldComponent(field)"
                v-model="filters[field.key]"
                :clearable="field.clearable !== false"
                :placeholder="field.placeholder"
                v-bind="field.props || {}"
              >
                <template v-if="field.options" #default>
                  <el-option
                    v-for="opt in field.options"
                    :key="opt.value"
                    :label="opt.label"
                    :value="opt.value"
                    :disabled="opt.disabled"
                  />
                </template>
              </component>
              <slot :name="`field-${field.key}`" :field="field" :filters="filters" />
            </div>
          </el-form-item>
        </div>
        <div class="filter-bar__buttons">
          <el-button
            v-if="hasAdvanced"
            class="filter-bar__more"
            text
            type="primary"
            :aria-expanded="showAdvanced"
            @click="showAdvanced = !showAdvanced"
          >
            {{ T(showAdvanced ? 'FewerFilters' : 'MoreFilters') }}
            <template v-if="!showAdvanced && activeAdvancedCount"> ({{ activeAdvancedCount }})</template>
          </el-button>
          <el-button v-if="showReset" :disabled="!activeFilterCount" @click="resetFilters">{{ T('Reset') }}</el-button>
          <el-button type="primary" native-type="submit">{{ T('Filter') }}</el-button>
          <div v-if="$slots.actions" class="filter-bar__actions">
            <slot name="actions" />
          </div>
        </div>
      </div>
    </el-form>
    <div v-else class="filter-bar__empty">
      <el-button @click="$emit('filter')">{{ T('Refresh') }}</el-button>
      <div v-if="$slots.actions" class="filter-bar__actions">
        <slot name="actions" />
      </div>
    </div>
  </div>
</template>

<script setup>
import { computed, ref } from 'vue'
import { T } from '@/utils/i18n'
import ServerDateTimePicker from './ServerDateTimePicker.vue'
import { countActiveFilters, resetDeclaredFilters } from './filterState.mjs'

const resolveFieldComponent = field => field.component === 'ServerDateTimePicker'
  ? ServerDateTimePicker
  : (field.component || 'el-input')

const props = defineProps({
  title: { type: String, default: '' },
  subtitle: { type: String, default: '' },
  fields: { type: Array, required: true },
  filters: { type: Object, required: true },
  showReset: { type: Boolean, default: true },
})
const emit = defineEmits(['filter'])
const fieldError = field => typeof field?.error === 'string' ? field.error : ''
const showAdvanced = ref(false)
const advancedFields = computed(() => props.fields.filter(field => field.advanced))
const visibleFields = computed(() => props.fields.filter(field => !field.advanced || showAdvanced.value))
const hasAdvanced = computed(() => advancedFields.value.length > 0)
const activeFilterCount = computed(() => countActiveFilters(props.filters, props.fields))
const activeAdvancedCount = computed(() => countActiveFilters(props.filters, advancedFields.value))
const invokeResetHandler = field => {
  const handler = typeof field.props?.onChange === 'function' ? field.props.onChange : field.onChange
  if (typeof handler !== 'function') return
  try {
    Promise.resolve(handler(props.filters[field.key])).catch(() => {})
  } catch (_) {
    // A failed reset hook must not block refreshing the filtered list.
  }
}
const resetFilters = () => {
  resetDeclaredFilters(props.filters, props.fields)
  for (const field of props.fields) invokeResetHandler(field)
  emit('filter')
}
</script>

<style scoped lang="scss">
.filter-bar {
  margin-bottom: 16px;
}

.filter-bar__header {
  margin-bottom: 10px;
}

.filter-bar__title {
  color: var(--color-text);
  font-size: var(--font-size-section);
  font-weight: 700;
  line-height: var(--line-height-section);
}

.filter-bar__subtitle {
  margin-top: 4px;
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
}

.filter-bar__form {
  display: block;
}

.filter-bar__row {
  display: flex;
  align-items: flex-end;
  flex-wrap: wrap;
  gap: var(--space-3);
}

.filter-bar__fields {
  display: grid;
  flex: 1 1 520px;
  grid-template-columns: repeat(auto-fit, minmax(180px, 1fr));
  align-items: start;
  gap: var(--space-3) var(--space-4);
  min-width: 0;
}

.filter-bar__field {
  margin-bottom: 0;
  min-width: 0;
}

.filter-bar__field--span-2 {
  grid-column: span 2;
}

.filter-bar__field :deep(.el-form-item__label) {
  margin-bottom: 4px;
  line-height: var(--line-height-secondary);
}

.filter-bar__field :deep(.el-form-item__content) {
  margin-left: 0;
  min-width: 0;
}

.filter-bar__field :deep(.el-form-item__error) {
  position: static;
  flex-basis: 100%;
  width: 100%;
  padding-top: var(--space-1);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.filter-bar__control {
  width: 100%;
  min-width: 0;
}

.filter-bar__control :deep(.el-input),
.filter-bar__control :deep(.el-select),
.filter-bar__control :deep(.el-date-editor) {
  width: 100%;
  --el-select-width: 100%;
}

.filter-bar__control :deep(.el-textarea) {
  width: 100%;
}

.filter-bar__buttons {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: var(--space-2);
  margin-left: auto;
}

.filter-bar__buttons :deep(.el-button + .el-button),
.filter-bar__actions :deep(.el-button + .el-button) {
  margin-left: 0;
}

.filter-bar__actions,
.filter-bar__empty {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
}

@media (max-width: 720px) {
  .filter-bar__fields {
    flex-basis: 100%;
  }

  .filter-bar__field--span-2 {
    grid-column: span 1;
  }

  .filter-bar__buttons {
    width: 100%;
    justify-content: flex-start;
    margin-left: 0;
  }
}
</style>

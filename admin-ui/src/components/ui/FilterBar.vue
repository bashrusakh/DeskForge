<template>
  <page-section class="filter-bar" :title="fields.length ? (title || T('Filters')) : ''" :subtitle="subtitle">
    <el-form v-if="fields.length && !isCollapsed" inline :label-width="labelWidth"
             :model="filters" size="small" @submit.prevent="$emit('filter')">
      <el-form-item v-for="field in fields" :key="field.key" :label="field.label">
        <component :is="field.component || 'el-input'" v-model="filters[field.key]"
                   :clearable="field.clearable !== false" :placeholder="field.placeholder"
                   :style="field.style || 'width: 200px'" v-bind="field.props || {}">
          <template v-if="field.options" #default>
            <el-option v-for="opt in field.options" :key="opt.value" :label="opt.label" :value="opt.value" />
          </template>
        </component>
      </el-form-item>
      <el-form-item>
        <el-button type="primary" native-type="submit">{{ T('Filter') }}</el-button>
        <el-button v-if="showReset && activeFilterCount" @click="resetFilters">{{ T('Reset') }}</el-button>
      </el-form-item>
    </el-form>
    <div class="filter-bar__controls">
      <el-button v-if="!fields.length" @click="$emit('filter')">{{ T('Refresh') }}</el-button>
      <template v-else>
        <span v-if="isCollapsed" class="filter-bar__collapsed-text">
          {{ activeFilterCount }} {{ activeFilterCount === 1 ? T('FilterActive') : T('FiltersActive') }}
        </span>
        <el-button v-if="isCollapsed && showReset && activeFilterCount" @click="resetFilters">{{ T('ClearFilters') }}</el-button>
        <el-button class="filter-bar__toggle" text :aria-expanded="!isCollapsed" @click="toggleFilters">
          <el-icon :class="{ 'is-active': !isCollapsed }"><ArrowDown /></el-icon>
          {{ isCollapsed ? T('ShowFilters') : T('HideFilters') }}
        </el-button>
      </template>
      <div v-if="$slots.actions" class="filter-bar__actions"><slot name="actions" /></div>
    </div>
  </page-section>
</template>

<script setup>
import { ref, computed, watch } from 'vue'
import { T } from '@/utils/i18n'
import { ArrowDown } from '@element-plus/icons-vue'
import PageSection from './PageSection.vue'
import { countActiveFilters, resetDeclaredFilters } from './filterState.mjs'

const props = defineProps({
  title: { type: String, default: '' },
  subtitle: { type: String, default: '' },
  fields: { type: Array, required: true },
  filters: { type: Object, required: true },
  labelWidth: { type: [String, Number], default: '80px' },
  collapsed: { type: Boolean, default: false },
  showReset: { type: Boolean, default: true },
})
const emit = defineEmits(['filter', 'update:collapsed'])
const isCollapsed = ref(props.collapsed)
watch(() => props.collapsed, value => { isCollapsed.value = value })
const activeFilterCount = computed(() => countActiveFilters(props.filters, props.fields))
const toggleFilters = () => {
  isCollapsed.value = !isCollapsed.value
  emit('update:collapsed', isCollapsed.value)
}
const resetFilters = () => {
  resetDeclaredFilters(props.filters, props.fields)
  emit('filter')
}
</script>

<style scoped lang="scss">
.filter-bar :deep(.el-form-item) { margin-bottom: 12px; }
.filter-bar__controls, .filter-bar__actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
}
.filter-bar__actions { margin-left: auto; }
.filter-bar__controls :deep(.el-button + .el-button) { margin-left: 0; }
.filter-bar__collapsed-text { font-size: 13px; color: var(--color-muted); }
.filter-bar__toggle .is-active { transform: rotate(180deg); }
</style>

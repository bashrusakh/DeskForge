<template>
  <div class="row-actions" @click.stop>
    <el-button v-for="action in groups.direct.filter(item => !item.icon)" :key="action.id" link
               :type="action.danger ? 'danger' : 'primary'" :disabled="busy || action.disabled"
               :loading="action.loading"
               @click="invokeRowAction(actions, action.id, busy)">
      {{ action.label }}
    </el-button>
    <disclosure-tooltip v-for="action in groups.direct.filter(item => item.icon)" :key="`icon-${action.id}`"
                        :content="contextualLabel(action)" :label="contextualLabel(action)"
                        trigger-class="row-actions__icon-tooltip">
      <template #trigger>
        <el-button link class="row-actions__icon-action"
                   :type="action.danger ? 'danger' : 'primary'"
                   :disabled="busy || action.disabled" :loading="action.loading"
                   :aria-label="contextualLabel(action)"
                   @click="invokeRowAction(actions, action.id, busy)">
          <el-icon><component :is="action.icon" /></el-icon>
        </el-button>
      </template>
    </disclosure-tooltip>
    <el-dropdown v-if="groups.overflow.length" trigger="click"
                 popper-class="row-actions-menu" :disabled="busy"
                 @command="invokeOverflowAction">
      <el-button ref="triggerRef" link class="row-actions__trigger" :disabled="busy" :aria-label="T('Actions')" :title="T('Actions')">
        <el-icon><MoreFilled /></el-icon>
      </el-button>
      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item v-for="action in groups.overflow" :key="action.id"
                            :command="action.id" :disabled="busy || action.disabled || action.loading"
                            :divided="action.divided === true || (action.danger === true && action.id !== groups.overflow[0]?.id)"
                            :class="{ 'row-actions__item--danger': action.danger }">
            {{ action.label }}
          </el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
  </div>
</template>

<script setup lang="ts">
import { computed, inject, ref, unref, type Component, type ComponentPublicInstance, type Ref } from 'vue'
import { MoreFilled } from '@element-plus/icons-vue'
import { T } from '@/utils/i18n'
import { focusElement } from '@/utils/focus.ts'
import { partitionRowActions, invokeRowAction, tableActionBusyKey, type RowAction } from './rowActions.ts'
import DisclosureTooltip from './DisclosureTooltip.vue'

interface RowActionItem extends RowAction {
  label?: string
  divided?: boolean
  icon?: Component
}

const props = defineProps<{ actions: RowActionItem[] }>()
const tableBusy = inject<boolean | Ref<boolean>>(tableActionBusyKey, false)
const busy = computed(() => unref(tableBusy))
const groups = computed(() => partitionRowActions(props.actions))
const triggerRef = ref<ComponentPublicInstance | null>(null)
const contextualLabel = (action: RowActionItem): string =>
  action.context ? `${action.label || ''} — ${action.context}` : action.label || ''
// Overflow commands run from a teleported menu item that unmounts; restore the
// surviving row trigger first so dialogs and message boxes return focus to it.
const invokeOverflowAction = (id: string) => {
  const trigger = triggerRef.value?.$el
  if (trigger) focusElement(trigger)
  return invokeRowAction(props.actions, id, busy.value)
}
</script>

<style scoped>
.row-actions {
  display: flex;
  flex-wrap: nowrap;
  align-items: center;
  justify-content: flex-end;
  gap: var(--space-1);
  min-width: 0;
  white-space: nowrap;
}
.row-actions :deep(.el-button) {
  padding: 0 2px;
  font-size: var(--font-size-secondary);
  font-weight: 500;
  white-space: nowrap;
  flex: 0 0 auto;
}
.row-actions :deep(.el-button + .el-button) { margin-left: 0; }
.row-actions__trigger { flex: 0 0 auto; }
.row-actions :deep(.el-button.row-actions__trigger) { padding: 2px; min-width: var(--control-size-small); min-height: var(--control-size-small); }
.row-actions :deep(.el-button.row-actions__icon-action) { padding: 2px; min-width: var(--control-size-small); min-height: var(--control-size-small); }
.row-actions__icon-action :deep(.el-icon) { font-size: var(--control-icon-size); }
.row-actions__trigger :deep(.el-icon) { font-size: var(--control-icon-size); }
</style>

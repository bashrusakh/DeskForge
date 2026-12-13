<template>
  <div class="row-actions" @click.stop>
    <el-button v-for="action in groups.direct" :key="action.id" link
               :type="action.danger ? 'danger' : 'primary'" :disabled="action.disabled"
               @click="invokeRowAction(actions, action.id)">
      {{ action.label }}
    </el-button>
    <el-dropdown v-if="groups.overflow.length" trigger="click" @command="id => invokeRowAction(actions, id)">
      <el-button link :aria-label="T('Actions')">
        <el-icon><MoreFilled /></el-icon>
      </el-button>
      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item v-for="action in groups.overflow" :key="action.id"
                            :command="action.id" :disabled="action.disabled"
                            :divided="action.danger">
            {{ action.label }}
          </el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
  </div>
</template>

<script setup>
import { computed } from 'vue'
import { MoreFilled } from '@element-plus/icons-vue'
import { T } from '@/utils/i18n'
import { partitionRowActions, invokeRowAction } from './rowActions.mjs'

const props = defineProps({ actions: { type: Array, required: true } })
const groups = computed(() => partitionRowActions(props.actions))
</script>

<style scoped>
.row-actions { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.row-actions :deep(.el-button + .el-button) { margin-left: 0; }
</style>

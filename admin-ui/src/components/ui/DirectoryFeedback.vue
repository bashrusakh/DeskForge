<template>
  <div class="directory-feedback">
    <span v-if="state.loading" role="status">{{ T('TableLoading') }}</span>
    <div v-else-if="state.error" role="alert">
      {{ T('FailedToLoad') }}
      <el-button text native-type="button" @click="$emit('retry')">{{ T('Refresh') }}</el-button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { T } from '@/utils/i18n'

interface DirectoryState {
  loading?: boolean
  error?: boolean
}

defineProps<{ state: DirectoryState }>()
defineEmits<{ retry: [] }>()
</script>

<style scoped>
.directory-feedback { width: 100%; min-height: 1.5em; line-height: 1.5; color: var(--color-muted); font-size: 13px; overflow-wrap: anywhere; }
.directory-feedback [role="alert"] { color: var(--color-danger); }
</style>

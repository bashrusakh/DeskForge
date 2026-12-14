<template>
  <div v-if="state.loading" class="directory-feedback" role="status">{{ T('TableLoading') }}</div>
  <div v-else-if="state.error" class="directory-feedback" role="alert">
    {{ T('FailedToLoad') }}
    <el-button text native-type="button" @click="$emit('retry')">{{ T('Refresh') }}</el-button>
  </div>
</template>

<script setup>
import { T } from '@/utils/i18n'
defineProps({ state: { type: Object, required: true } })
defineEmits(['retry'])
</script>

<style scoped>
.directory-feedback { width: 100%; color: var(--color-muted); font-size: 13px; overflow-wrap: anywhere; }
.directory-feedback[role="alert"] { color: var(--color-danger); }
</style>

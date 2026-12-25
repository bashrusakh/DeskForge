<template>
  <span class="peer-presence" :class="{ 'is-online': status === 'online' }">
    <connection-pulse :status="status" :animated="false"/>
    <span>{{ T(status === 'online' ? 'DeviceOnline' : status === 'offline' ? 'DeviceOffline' : 'DashboardUnknown') }}</span>
  </span>
</template>

<script setup lang="ts">
import ConnectionPulse from './ConnectionPulse.vue'
import { T } from '@/utils/i18n'

withDefaults(defineProps<{ status?: string }>(), { status: 'unknown' })
</script>

<style scoped>
.peer-presence { display: inline-flex; align-items: center; gap: var(--space-1); white-space: nowrap; color: var(--color-muted); }
.peer-presence.is-online { color: var(--semantic-success-ink); }
</style>

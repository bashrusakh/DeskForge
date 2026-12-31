<template>
  <div class="org-context-state" :data-state="state">
    <div v-if="state === 'idle' || state === 'loading'" class="org-context-state__loading" role="status" aria-live="polite">
      <loading-state :title="T('OrgContextLoading')" :description="T('OrgContextLoadingHelp')" />
    </div>
    <page-section v-else :title="T(titleKey)">
      <p
        class="org-context-state__help"
        :role="state === 'error' || state === 'forbidden' ? 'alert' : undefined"
      >
        {{ T(helpKey) }}
      </p>
      <div v-if="isGlobalAdmin" class="org-context-state__switcher">
        <org-context-control />
      </div>
      <div class="org-context-state__actions">
        <el-button @click="emit('retry')">{{ T('Retry') }}</el-button>
        <el-button @click="emit('signout')">{{ T('Logout') }}</el-button>
      </div>
    </page-section>
  </div>
</template>

<script setup lang="ts">
  import { computed } from 'vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import LoadingState from '@/components/ui/LoadingState.vue'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import OrgContextControl from '@/views/org/components/OrgContextControl.vue'

  const emit = defineEmits<{
    (event: 'retry'): void
    (event: 'signout'): void
  }>()

  const orgStore = useOrgStore()
  const state = computed(() => orgStore.contextState)
  const isGlobalAdmin = computed(() => orgStore.isGlobalAdmin)

  const titleKey = computed(() => {
    switch (state.value) {
      case 'select': return 'OrgContextSelectTitle'
      case 'invalid': return 'OrgContextInvalidTitle'
      case 'forbidden': return 'OrgContextForbiddenTitle'
      case 'error': return 'OrgContextErrorTitle'
      default: return 'OrgContextTitle'
    }
  })

  const helpKey = computed(() => {
    if (orgStore.contextError) return orgStore.contextError
    switch (state.value) {
      case 'select': return 'OrgContextSelectHelp'
      case 'invalid': return 'OrgContextInvalidHelp'
      case 'forbidden': return 'OrgContextForbiddenHelp'
      case 'error': return 'OrgContextErrorHelp'
      default: return 'OrgContextTitle'
    }
  })
</script>

<style scoped lang="scss">
.org-context-state {
  display: flex;
  flex-direction: column;
  gap: 16px;
  min-width: 0;
}

.org-context-state__help {
  margin: 0 0 16px;
  color: var(--color-muted);
  line-height: var(--line-height-body);
}

.org-context-state__switcher {
  margin-bottom: 16px;
}

.org-context-state__actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
</style>

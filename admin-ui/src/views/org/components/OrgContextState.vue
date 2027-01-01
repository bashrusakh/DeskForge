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
      <div class="org-context-state__actions">
        <el-button
            v-if="managementLocation"
            type="primary"
            @click="openOrganizationsManagement"
        >
          {{ T('OrgContextManageOrganizations') }}
        </el-button>
        <el-button @click="emit('retry')">{{ T('Retry') }}</el-button>
        <el-button @click="emit('signout')">{{ T('Logout') }}</el-button>
      </div>
    </page-section>
  </div>
</template>

<script setup lang="ts">
  import { computed } from 'vue'
  import { useRouter } from 'vue-router'
  import PageSection from '@/components/ui/PageSection.vue'
  import LoadingState from '@/components/ui/LoadingState.vue'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { useUserStore } from '@/store/user'
  import { canAccessRoute } from '@/layout/components/menu/sidebarRoutes'
  import { organizationsManagementLocation } from '@/utils/orgContext'

  const emit = defineEmits<{
    (event: 'retry'): void
    (event: 'signout'): void
  }>()

  const router = useRouter()
  const orgStore = useOrgStore()
  const userStore = useUserStore()
  const state = computed(() => orgStore.contextState)

  const managementLocation = computed(() => {
    if (!orgStore.isGlobalAdmin || orgStore.contextState !== 'invalid' ||
        orgStore.contextError !== 'OrgContextDisabledHelp') return null
    return organizationsManagementLocation(
      router.hasRoute('AdminOrganizations'),
      router.hasRoute('OrganizationList'),
      canAccessRoute(userStore.route_names, 'AdminOrganizations'),
    )
  })

  const openOrganizationsManagement = () => {
    if (!managementLocation.value) return
    void router.push(managementLocation.value)
  }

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

.org-context-state__actions {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
}
</style>

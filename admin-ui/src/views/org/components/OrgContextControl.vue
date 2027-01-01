<template>
  <div v-if="visible" class="org-context-control">
    <template v-if="isGlobalAdmin">
      <label class="org-switcher__label" :for="switcherId">{{ T('OrgSwitcherLabel') }}</label>
      <el-select
        :id="switcherId"
        class="org-switcher"
        :model-value="selectedValue"
        filterable
        :loading="orgStore.organizationsLoading"
        :placeholder="T('OrgSwitcherLabel')"
        :aria-label="T('OrgSwitcherLabel')"
        :title="T('OrgSwitcherLabel')"
        :disabled="orgStore.organizationsLoading && !enabledOrganizations.length"
        @change="handleSelect"
      >
        <el-option
          v-for="org in enabledOrganizations"
          :key="org.id"
          :value="org.id"
          :label="orgOptionLabel(org)"
          :disabled="org.status !== 1"
        >
          <span class="org-option">
            <span v-if="org.name" class="org-option__name">{{ org.name }}</span>
            <span class="org-option__id">#{{ org.id }}</span>
          </span>
        </el-option>
      </el-select>
      <span v-if="orgStore.organizationsLoading" class="org-switcher__status" role="status">
        {{ T('OrgSwitcherLoading') }}
      </span>
      <template v-else-if="orgStore.organizationsError">
        <span class="org-switcher__error" role="alert">{{ T('OrgSwitcherLoadFailed') }}</span>
        <el-button text size="small" @click="retryOrganizations">{{ T('Retry') }}</el-button>
        <span v-if="orgStore.organizationsStale || enabledOrganizations.length" class="org-switcher__stale">
          {{ T('OrgSwitcherStale') }}
        </span>
      </template>
      <span v-else-if="orgStore.organizationsLoaded && !enabledOrganizations.length" class="org-switcher__status" role="status">
        {{ T('OrgSwitcherEmpty') }}
      </span>
    </template>
    <div
      v-else-if="isOrgPrincipal && orgStore.currentOrg"
      class="org-badge"
      :aria-label="T('OrgCurrentOrganization') + ': ' + (orgStore.currentOrg.name || '')"
    >
      <el-icon aria-hidden="true"><OfficeBuilding /></el-icon>
      <span class="org-badge__name">{{ orgStore.currentOrg.name }}</span>
    </div>
  </div>
</template>

<script lang="ts">
  let switcherSequence = 0
  const nextSwitcherId = (): string => `org-context-switcher-${++switcherSequence}`
</script>

<script setup lang="ts">
  import { computed, watch } from 'vue'
  import { useRoute, useRouter } from 'vue-router'
  import { OfficeBuilding } from '@element-plus/icons-vue'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { isOrgRoute, parseOrgId } from '@/utils/orgContext'
  import { loadOrganizations, syncOrgContext } from '@/views/org/composables/useOrgContextSync'
  import type { Organization } from '@/types/api'

  type EnabledOrganization = Organization & { id: number }

  const switcherId = nextSwitcherId()

  const orgStore = useOrgStore()
  const route = useRoute()
  const router = useRouter()

  const isGlobalAdmin = computed(() => orgStore.isGlobalAdmin)
  const isOrgPrincipal = computed(() => orgStore.isOrgPrincipal)
  const visible = computed(() => isGlobalAdmin.value || (isOrgPrincipal.value && Boolean(orgStore.currentOrg)))
  const enabledOrganizations = computed<EnabledOrganization[]>(() =>
    orgStore.enabledOrganizations.filter((org): org is EnabledOrganization =>
      parseOrgId(org.id) !== null))
  const selectedValue = computed<number | undefined>(() => {
    const selected = orgStore.selectedOrgId
    if (selected === null) return undefined
    return enabledOrganizations.value.some(org => org.id === selected) ? selected : undefined
  })

  const orgOptionLabel = (org: EnabledOrganization): string => {
    const name = typeof org.name === 'string' ? org.name.trim() : ''
    return name ? `${name} #${org.id}` : `#${org.id}`
  }

  const handleSelect = (value: unknown) => {
    const orgId = parseOrgId(value)
    if (orgId === null) return
    if (orgId === orgStore.selectedOrgId && isOrgRoute(route)) return
    void router.replace({ name: 'OrgHome', query: { org_id: orgId } })
  }

  const retryOrganizations = async () => {
    const loaded = await loadOrganizations(true)
    if (!loaded || !isOrgRoute(route) || orgStore.contextState === 'ready') return
    await syncOrgContext()
  }

  watch(isGlobalAdmin, (active) => {
    if (active) void loadOrganizations(false)
  }, { immediate: true })
</script>

<style scoped lang="scss">
.org-context-control {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.org-switcher__label {
  position: absolute;
  width: 1px;
  height: 1px;
  padding: 0;
  margin: -1px;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
  border: 0;
}

.org-switcher {
  width: 220px;
  max-width: 100%;
}

.org-option {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  gap: 12px;
}

.org-option__name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
}

.org-option__id {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  font-variant-numeric: tabular-nums;
}

.org-switcher__status,
.org-switcher__stale {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  white-space: nowrap;
}

.org-switcher__error {
  color: var(--color-danger);
  font-size: var(--font-size-secondary);
  white-space: nowrap;
}

.org-badge {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  min-width: 0;
  padding: 6px 10px;
  border: 1px solid var(--color-border);
  border-radius: 12px;
  background: var(--color-surface);
  color: var(--color-text);
}

.org-badge__name {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  font-size: var(--font-size-secondary);
  font-weight: 600;
}

.org-context-control :deep(.el-select__wrapper:focus-visible) {
  outline: 2px solid var(--focus-ring-color);
  outline-offset: 2px;
}

@media (max-width: 720px) {
  .org-switcher {
    width: 150px;
  }

  .org-switcher__status,
  .org-switcher__stale {
    display: none;
  }
}
</style>

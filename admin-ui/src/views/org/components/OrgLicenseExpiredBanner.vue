<template>
  <el-alert
      v-if="visible"
      class="org-license-banner"
      type="error"
      role="alert"
      :closable="false"
      show-icon
      :title="T('OrgHomeLicenseExpiredAlert')"
  >
    <router-link :to="licenseLocation" class="org-license-banner__link">
      {{ T('OrgHomeOpenLicense') }}
    </router-link>
  </el-alert>
</template>

<script setup lang="ts">
  import { computed } from 'vue'
  import { useRoute } from 'vue-router'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { orgLocation } from '@/utils/orgContext'
  import { showsOrgLicenseExpiredBanner } from '../orgView'

  const route = useRoute()
  const orgStore = useOrgStore()

  const visible = computed(() =>
    showsOrgLicenseExpiredBanner(route, orgStore.mutationBlockedByLicense))

  const licenseLocation = computed(() =>
    orgLocation('OrgLicense', orgStore.isGlobalAdmin, orgStore.selectedOrgId))
</script>

<style scoped lang="scss">
.org-license-banner {
  margin-bottom: var(--space-4);
}

.org-license-banner__link {
  color: var(--color-primary);
  font-weight: 500;
  text-decoration: none;
  overflow-wrap: anywhere;
}

.org-license-banner__link:hover {
  text-decoration: underline;
}
</style>

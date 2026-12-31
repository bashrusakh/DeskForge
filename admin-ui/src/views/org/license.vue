<template>
  <div class="org-stub">
    <page-header :title="T('OrgLicense')" :subtitle="T('OrgLicenseHelp')" />
    <page-section>
      <p class="org-stub__placeholder" role="status">{{ T('OrgLicensePlaceholder') }}</p>
    </page-section>
  </div>
</template>

<script setup lang="ts">
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import { T } from '@/utils/i18n'
</script>

<style scoped lang="scss">
.org-stub__placeholder {
  margin: 0;
  color: var(--color-muted);
  line-height: var(--line-height-body);
}
</style>

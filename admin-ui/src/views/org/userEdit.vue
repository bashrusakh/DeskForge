<template>
  <div class="org-stub">
    <page-header :title="title" :subtitle="T('OrgUserFormHelp')" />
    <page-section>
      <p class="org-stub__placeholder" role="status">{{ T('OrgUserFormPlaceholder') }}</p>
    </page-section>
  </div>
</template>

<script setup lang="ts">
  import { computed } from 'vue'
  import { useRoute } from 'vue-router'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import { T } from '@/utils/i18n'

  const route = useRoute()
  const title = computed(() => T(route.name === 'OrgUserAdd' ? 'OrgUserAdd' : 'OrgUserEdit'))
</script>

<style scoped lang="scss">
.org-stub__placeholder {
  margin: 0;
  color: var(--color-muted);
  line-height: var(--line-height-body);
}
</style>

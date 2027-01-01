<template>
  <el-tag v-for="(t, i) in tags"
          :key="t.name"
          class="tag"
          :closable="t.closeable"
          @close="close(t)"
          @click="toTag(t)"
          :type="t.active?'primary':'info'"
          :effect="t.active?'dark':'plain'">
    {{ T(t.title) }}
  </el-tag>
</template>

<script lang="ts">
  import { defineComponent, computed, onMounted, watch } from 'vue'
  import { useTagsStore } from '@/store/tags'
  import { useUserStore } from '@/store/user'
  import { useOrgStore } from '@/store/org'
  import { canAccessRoute } from '@/layout/components/menu/sidebarRoutes'
  import { accessibleLandingRoute, isOrgRoute, orgLocation, safeInternalRedirect, type OrgLocation } from '@/utils/orgContext'
  import { useRoute, useRouter, type RouteLocationNormalizedLoaded } from 'vue-router'
  import { T } from '@/utils/i18n'
  import type { Tag } from '@/store/tags'

  export default defineComponent({
    name: 'Index',
    setup () {
      const tagsStore = useTagsStore()
      const tags = computed<Tag[]>(() => tagsStore.tags)
      const userStore = useUserStore()
      const orgStore = useOrgStore()
      const route = useRoute()
      const router = useRouter()

      const principal = () => ({
        role: userStore.role,
        orgRole: userStore.org_role,
        organizationsEnabled: userStore.organizations_enabled,
        routeNames: userStore.route_names,
      })

      const tagTarget = (tag: Tag): string | OrgLocation => {
        if (!canAccessRoute(userStore.route_names, tag.name)) {
          return accessibleLandingRoute(principal())
        }
        const fullPath = safeInternalRedirect(tag.fullPath) ?? safeInternalRedirect(tag.path)
        if (fullPath) return fullPath
        return orgLocation(tag.name, orgStore.isGlobalAdmin, orgStore.selectedOrgId, tag.query)
      }

      const navigateTag = (tag: Tag) => {
        void router.push(tagTarget(tag))
      }

      const addTag = (current: RouteLocationNormalizedLoaded) => {
        if (!current.meta?.hide && current.name) {
          tagsStore.addTag(current)
        }
      }
      const close = (tag: Tag) => {
        const wasActive = tag.active
        tagsStore.removeTag(tag)
        if (!wasActive) return
        const next = tags.value[tags.value.length - 1]
        if (next) {
          navigateTag(next)
          return
        }
        const landing = accessibleLandingRoute(principal())
        if (router.resolve(landing).fullPath === route.fullPath) {
          addTag(route)
          return
        }
        void router.push(landing)
      }
      const toLastTag = () => {
        const last = tags.value[tags.value.length - 1]
        if (last) navigateTag(last)
        else void router.push(accessibleLandingRoute(principal()))
      }
      const init = () => {
        if (!tagsStore.tags.length) {
          tagsStore.initTags()
        }
        addTag(route)
      }

      const toTag = (tag: Tag) => {
        if (tag.name === route.name && tag.fullPath === route.fullPath) return
        navigateTag(tag)
      }

      onMounted(init)
      watch(() => route.fullPath, () => {
        addTag(route)
      })
      watch(() => [orgStore.contextState, orgStore.contextEpoch], () => {
        if (orgStore.contextState === 'ready' && isOrgRoute(route) && userStore.organizations_enabled) {
          addTag(route)
        }
      })
      return {
        tags,
        addTag,
        close,
        toLastTag,
        toTag,
        T,
      }
    },
  })
</script>

<style lang="scss" scoped>

.tag {
  border-radius: 0;
  cursor: pointer;

  &.active {
  }
}
</style>

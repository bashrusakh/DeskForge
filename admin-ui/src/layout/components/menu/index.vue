<template>
  <div ref="menuHost">
    <el-menu
             :key="isCollapse"
             ref="menu"
             class="menus"
             :collapse="isCollapse"
             :default-active="activeIndex"
             unique-opened
             @select="handleSelect"
    >
      <menu-item v-for="route in routes" :key="route.name" :route="route" />
    </el-menu>
  </div>
</template>

<script lang="ts">
  import { defineComponent, computed, ref, watch, nextTick, onMounted, onBeforeUnmount } from 'vue'
  import { buildSidebarRoutes } from './sidebarRoutes.ts'
  import { useRouteStore } from '@/store/router'
  import { useOrgStore } from '@/store/org'
  import MenuItem from '@/layout/components/menu/item.vue'
  import { useRoute, useRouter } from 'vue-router'
  import { useAppStore } from '@/store/app'
  import { orgLocation, parseOrgId } from '@/utils/orgContext'

  export default defineComponent({
    name: 'Menu',
    created () {
    },
    components: { MenuItem },
    setup () {
      const routeStore = useRouteStore()
      const orgStore = useOrgStore()
      const routes = computed(() => buildSidebarRoutes(routeStore.routes))
      const route = useRoute()
      const router = useRouter()
      const app = useAppStore()
      const handleSelect = (index: string) => {
        if (!index) return
        const contextOrgId = orgStore.selectedOrgId ?? parseOrgId(route.query.org_id)
        void router.push(orgLocation(index, orgStore.isGlobalAdmin, contextOrgId))
      }
      const isCollapse = computed(() => app.setting.sideIsCollapse && !app.setting.isMobile)
      const activeIndex = computed<string | undefined>(() => {
        const activeMenu = route.meta?.activeMenu
        if (typeof activeMenu === 'string' && activeMenu) return activeMenu
        return typeof route.name === 'string' ? route.name : undefined
      })
      const menu = ref<{ open: (name: string) => void } | null>(null)
      const menuHost = ref<HTMLElement | null>(null)
      const activeGroup = computed(() => routes.value.find(section => {
        const children = (section.children || []).filter(child => !child.meta?.hide)
        return children.length > 1 && children.some(child => child.name === activeIndex.value)
      }))
      const groupElement = () => [...(menuHost.value?.querySelectorAll<HTMLElement>('[data-menu-group]') || [])]
        .find(el => el.dataset.menuGroup === activeGroup.value?.name)

      const revealVisibleItem = () => {
        const host = menuHost.value
        const wrap = host?.closest<HTMLElement>('.scroll-sidebar')
        if (!wrap?.clientHeight) return

        // The native host survives Element Plus's keyed menu replacements.
        // Match the current route, not a possibly stale .is-active marker.
        const item = [...host!.querySelectorAll<HTMLElement>('[data-menu-route]')]
          .find(el => el.dataset.menuRoute === activeIndex.value && el.getClientRects().length)
        const active = item || groupElement()?.querySelector('.el-sub-menu__title')
        if (!active?.getClientRects().length) return

        const bounds = wrap.getBoundingClientRect()
        const rect = active.getBoundingClientRect()
        if (rect.top < bounds.top) wrap.scrollTop -= Math.ceil(bounds.top - rect.top)
        else if (rect.bottom > bounds.bottom) wrap.scrollTop += Math.ceil(rect.bottom - bounds.bottom)
      }
      const revealActive = async () => {
        await nextTick()
        // A keyed remount finishes before this post-render reveal; never
        // open a submenu which has not mounted in the current menu.
        if (!isCollapse.value && activeGroup.value && groupElement()) {
          menu.value?.open(activeGroup.value.name)
        }
        await nextTick()
        revealVisibleItem()
      }
      watch([activeIndex, routes, isCollapse], revealActive, { flush: 'post' })

      let contentObserver: ResizeObserver | undefined
      onMounted(() => {
        // Submenu expansion animates max-height, so the active item keeps
        // moving after the reveal triggered by open(); a transitionend guard
        // is unreliable. Observe the menu content box itself and re-reveal
        // whenever its layout changes (expansion, fonts, locale, permissions).
        contentObserver = new ResizeObserver(() => revealVisibleItem())
        contentObserver.observe(menuHost.value!)
        revealActive()
      })
      onBeforeUnmount(() => contentObserver?.disconnect())
      return {
        menu,
        menuHost,
        revealActive,
        revealVisibleItem,
        routes,
        activeIndex,
        isCollapse,
        handleSelect,
      }
    },

  })
</script>

<style lang="scss" scoped>
  .menus {
    border-right: none;
    background: var(--color-sidebar);
    --el-menu-bg-color: var(--color-sidebar);
    --el-menu-text-color: var(--color-sidebar-text);
    --el-menu-active-color: var(--color-primary);
    --el-menu-hover-bg-color: var(--color-sidebar-hover);
    --el-menu-base-level-padding: 14px;
    --el-menu-level-padding: 10px;

    &:not(.el-menu--collapse) {
      width: 100%;
    }

    :deep(.el-menu-item),
    :deep(.el-sub-menu__title) {
      height: 44px;
      margin: 4px 10px;
      border-radius: 12px;
      font-weight: 600;
    }

    :deep(.el-menu-item.is-active) {
      background: var(--color-primary-soft);
    }

    &.el-menu--collapse {
      width: 64px;

      :deep(.el-menu-item),
      :deep(.el-sub-menu__title) {
        width: 64px;
        margin-left: 0;
        margin-right: 0;
        padding: 0 !important;
        justify-content: center;
      }

      :deep(.el-menu-item .el-icon),
      :deep(.el-sub-menu__title .el-icon) {
        margin: 0 !important;
      }

      :deep(.el-menu-item > span),
      :deep(.el-sub-menu__title > span),
      :deep(.el-sub-menu__icon-arrow) {
        display: none;
      }
    }
  }
</style>
<style>
</style>

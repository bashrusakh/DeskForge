<template>
  <div ref="menuHost" @transitionend="revealAfterExpansion">
    <el-menu
             :key="isCollapse"
             ref="menu"
             class="menus"
             :collapse="isCollapse"
             :default-active="activeIndex"
             router
    >
      <menu-item v-for="route in routes" :key="route.name" :route="route" />
    </el-menu>
  </div>
</template>

<script>
  import { defineComponent, computed, ref, watch, nextTick, onMounted, onBeforeUnmount } from 'vue'
  import { buildSidebarRoutes } from './sidebarRoutes.mjs'
  import { useRouteStore } from '@/store/router'
  import MenuItem from '@/layout/components/menu/item.vue'
  import { useRoute } from 'vue-router'
  import { useAppStore } from '@/store/app'

  export default defineComponent({
    name: 'Menu',
    created () {
    },
    components: { MenuItem },
    setup () {
      const routeStore = useRouteStore()
      const routes = computed(() => buildSidebarRoutes(routeStore.routes))
      const route = useRoute()
      const app = useAppStore()
      const isCollapse = computed(() => app.setting.sideIsCollapse && !app.setting.isMobile)
      const activeIndex = computed(() => route.meta?.activeMenu || route.name)
      const menu = ref(null)
      const menuHost = ref(null)
      const activeGroup = computed(() => routes.value.find(section => {
        const children = (section.children || []).filter(child => !child.meta?.hide)
        return children.length > 1 && children.some(child => child.name === activeIndex.value)
      }))
      const groupElement = () => [...(menuHost.value?.querySelectorAll('[data-menu-group]') || [])]
        .find(el => el.dataset.menuGroup === activeGroup.value?.name)

      const revealVisibleItem = () => {
        const host = menuHost.value
        const wrap = host?.closest('.el-scrollbar__wrap')
        if (!wrap?.clientHeight) return

        // The native host survives Element Plus's keyed menu replacements.
        // Match the current route, not a possibly stale .is-active marker.
        const item = [...host.querySelectorAll('[data-menu-route]')]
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
      const revealAfterExpansion = event => {
        if (event.propertyName === 'height' &&
            event.target instanceof Element &&
            event.target.matches('.el-menu--inline') &&
            event.target.querySelector('.el-menu-item.is-active')) {
          revealVisibleItem()
        }
      }
      watch([activeIndex, routes, isCollapse], revealActive, { flush: 'post' })
      let resizeObserver
      onMounted(() => {
        // Observe the actual available menu space, even across route changes
        // and internal menu transitions. ResizeObserver runs after layout.
        const wrap = menuHost.value?.closest('.el-scrollbar__wrap')
        if (wrap) {
          resizeObserver = new ResizeObserver(revealVisibleItem)
          resizeObserver.observe(wrap)
        }
        revealActive()
      })
      onBeforeUnmount(() => resizeObserver?.disconnect())
      return {
        menu,
        menuHost,
        revealActive,
        revealAfterExpansion,
        routes,
        activeIndex,
        isCollapse,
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

  }
</style>
<style>
</style>

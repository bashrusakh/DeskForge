<template>
  <el-menu
           :key="isCollapse"
           ref="menu"
           class="menus"
           :collapse="isCollapse"
           :default-active="activeIndex"
           @transitionend="revealAfterExpansion"
           router
  >
    <menu-item v-for="(route,index) in routes" :key="route.name" :route="route"></menu-item>
  </el-menu>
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
      const revealVisibleItem = async () => {
        await nextTick()
        const root = menu.value?.$el
        if (!(root instanceof HTMLElement)) return
        const wrap = root.closest('.el-scrollbar__wrap')
        if (!wrap?.clientHeight) return

        // Reveal the active item, or its visible group in collapsed mode.
        // Adjust only the menu scroll position, never the document.
        const items = [...root.querySelectorAll('.el-menu-item.is-active')]
        const groups = [...root.querySelectorAll('.el-sub-menu.is-active > .el-sub-menu__title')].reverse()
        const active = [...items, ...groups].find(el => el.getClientRects().length)
        if (!active) return
        const bounds = wrap.getBoundingClientRect()
        const item = active.getBoundingClientRect()
        if (item.top < bounds.top) wrap.scrollTop -= Math.ceil(bounds.top - item.top)
        else if (item.bottom > bounds.bottom) wrap.scrollTop += Math.ceil(item.bottom - bounds.bottom)
      }
      const revealActive = async () => {
        await nextTick()
        if (!(menu.value?.$el instanceof HTMLElement)) return
        if (!isCollapse.value) {
          const group = routes.value.find(section => {
            const children = (section.children || []).filter(child => !child.meta?.hide)
            return children.length > 1 && children.some(child => child.name === activeIndex.value)
          })
          if (group && [...menu.value.$el.querySelectorAll('[data-menu-group]')].some(el => el.dataset.menuGroup === group.name)) {
            menu.value.open(group.name)
          }
        }
        await revealVisibleItem()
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
      // Remount the menu when collapse changes, avoiding the library's
      // internal out-in replacement race. Observe the stable scroll wrapper.
      let resizeObserver
      let resizeFrame
      const onResize = () => {
        cancelAnimationFrame(resizeFrame)
        resizeFrame = requestAnimationFrame(revealVisibleItem)
      }
      onMounted(() => {
        const root = menu.value?.$el
        const wrap = root instanceof HTMLElement && root.closest('.el-scrollbar__wrap')
        if (wrap) {
          resizeObserver = new ResizeObserver(onResize)
          resizeObserver.observe(wrap)
        }
        // Also respond to viewport changes after the browser has laid out
        // the sticky sidebar; the scrollbar wrapper may be replaced by Vue.
        window.addEventListener('resize', onResize)
        revealActive()
      })
      onBeforeUnmount(() => {
        resizeObserver?.disconnect()
        window.removeEventListener('resize', onResize)
        cancelAnimationFrame(resizeFrame)
      })
      return {
        menu,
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

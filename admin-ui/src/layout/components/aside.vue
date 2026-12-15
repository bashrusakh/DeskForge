<template>
  <div class="sidebar-shell" :class="{ 'is-collapsed': setting.sideIsCollapse && !setting.isMobile }">
    <div class="sidebar-brand">
      <div class="brand-mark">
        <el-icon aria-hidden="true"><el-icon-connection /></el-icon>
      </div>
      <div class="brand-copy">
        <div class="brand-title">{{ setting.title }}</div>
        <div class="brand-subtitle">ID / Relay / API</div>
      </div>
    </div>
    <div ref="scrollArea" class="scroll-sidebar">
      <menus ref="menu" />
    </div>
  </div>
</template>
<script>
  import Menus from '@/layout/components/menu/index.vue'
  import { defineComponent, computed, ref, onMounted, onBeforeUnmount } from 'vue'
  import { useAppStore } from '@/store/app'

  export default defineComponent({
    name: 'GAside',
    components: { Menus },
    setup () {
      const appStore = useAppStore()
      const setting = computed(() => appStore.setting)

      const menu = ref(null)
      const scrollArea = ref(null)
      let observer
      onMounted(() => {
        observer = new ResizeObserver(() => menu.value?.revealVisibleItem())
        observer.observe(scrollArea.value)
      })
      onBeforeUnmount(() => observer?.disconnect())
      const revealActive = () => menu.value?.revealActive()

      return {
        setting,
        menu,
        scrollArea,
        revealActive,
      }
    },
  })
</script>

<style scoped lang="scss">
.sidebar-shell {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-height: 0;
  background: var(--color-sidebar);
}

.sidebar-brand {
  display: flex;
  align-items: center;
  gap: 12px;
  flex: 0 0 var(--sidebar-brand-height);
  padding: 18px 18px 14px;
  border-bottom: 1px solid var(--color-border);
}

.brand-mark {
  width: 34px;
  height: 34px;
  border-radius: 12px;
  background: var(--color-primary-soft);
  display: flex;
  align-items: center;
  justify-content: center;
}

.brand-copy {
  min-width: 0;
}

.brand-title {
  color: var(--color-text);
  font-size: 14px;
  font-weight: 700;
  line-height: 1.2;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.brand-subtitle {
  margin-top: 4px;
  color: var(--color-muted);
  font-family: var(--font-mono);
  font-size: 11px;
}

.is-collapsed {
  .sidebar-brand {
    justify-content: center;
    padding-left: 0;
    padding-right: 0;
  }

  .brand-copy {
    display: none;
  }
}

.scroll-sidebar {
  flex: 1 1 0;
  min-height: 0;
  background: var(--color-sidebar);
  overflow-x: hidden;
  overflow-y: auto;
  overscroll-behavior-y: contain;
  overflow-anchor: none;
}
</style>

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
    <div class="sidebar-meta">
      <div class="server-version" :data-state="serverIdentity.state" :class="{ 'is-unknown': !serverIdentity.version }">
        <span class="server-version__label">{{ T('ServerVersion') }}</span>
        <span class="server-version__value">{{ versionText }}</span>
        <span v-if="serverIdentity.commit" class="server-version__commit">{{ serverIdentity.commit }}</span>
        <span v-if="serverIdentity.beta" class="server-version__beta">{{ T('ServerVersionBeta') }}</span>
      </div>
    </div>
  </div>
</template>
<script lang="ts">
  import Menus from '@/layout/components/menu/index.vue'
  import { defineComponent, computed, ref, onMounted, onBeforeUnmount } from 'vue'
  import { useAppStore } from '@/store/app'
  import { T } from '@/utils/i18n'
  import { serverVersionText } from '@/utils/serverIdentity.ts'

  export default defineComponent({
    name: 'GAside',
    components: { Menus },
    setup () {
      const appStore = useAppStore()
      const setting = computed(() => appStore.setting)
      const serverIdentity = computed(() => setting.value.serverIdentity)
      const versionText = computed(() => serverVersionText(serverIdentity.value, T))

      const menu = ref<{ revealVisibleItem: () => void, revealActive: () => void } | null>(null)
      const scrollArea = ref<HTMLElement | null>(null)
      let observer: ResizeObserver | undefined
      onMounted(() => {
        observer = new ResizeObserver(() => menu.value?.revealVisibleItem())
        observer.observe(scrollArea.value!)
      })
      onBeforeUnmount(() => observer?.disconnect())
      const revealActive = () => menu.value?.revealActive()

      return {
        setting,
        serverIdentity,
        versionText,
        T,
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
  font-size: 11px;
}

.is-collapsed {
  .sidebar-brand {
    justify-content: center;
    padding-left: 0;
    padding-right: 0;
  }

  .brand-copy,
  .sidebar-meta {
    display: none;
  }
}

.sidebar-meta {
  flex: 0 0 auto;
  padding: 8px 18px 12px;
  border-top: 1px solid var(--color-border);
  color: var(--color-muted);
  font-size: 11px;
  line-height: 1.4;
}

.server-version {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 2px 6px;
  min-width: 0;
}

.server-version__label {
  flex: 0 0 auto;
}

.server-version__value {
  min-width: 0;
  color: var(--color-text);
  overflow-wrap: anywhere;
}

.server-version.is-unknown .server-version__value {
  color: var(--color-muted);
}

.server-version__commit {
  min-width: 0;
  color: var(--color-muted);
  overflow-wrap: anywhere;
}

.server-version__commit::before {
  content: '·';
  margin-right: 4px;
}

.server-version__beta {
  flex: 0 0 auto;
  padding: 0 var(--space-1);
  border: 1px solid color-mix(in srgb, var(--color-primary) 45%, transparent);
  border-radius: var(--radius-md);
  background: var(--color-primary-soft);
  color: var(--color-primary);
  font-size: 10px;
  font-weight: 700;
  letter-spacing: 0.04em;
  line-height: 16px;
  text-transform: uppercase;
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

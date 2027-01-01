<template>
  <el-config-provider :locale="appStore.setting.locale.value">
    <el-container class="app-shell" :style="{'--sideBarWidth': sideBarWidth}">
      <el-aside :width="leftWidth" class="app-left">
        <g-aside></g-aside>
      </el-aside>
      <el-drawer v-model="appStore.setting.mobileMenuOpen" class="mobile-nav-drawer" direction="ltr" size="280px" :with-header="false" @opened="mobileAside?.revealActive()">
        <g-aside ref="mobileAside" />
      </el-drawer>
      <el-container class="app-container ">
        <el-header class="app-header">
          <g-header></g-header>
        </el-header>
        <div v-show="tagStore.tags.length" class="header-tags">
          <Tags />
        </div>

        <el-main class="app-main" :class="{ 'app-main--dashboard': route.name === 'DashboardHome', 'app-main--no-scroll': route.name === 'CustomClientBuilds' }">
          <admin-mfa-warning />
          <org-license-expired-banner />
          <router-view v-slot="{ Component }">
            <transition mode="out-in" name="el-fade-in-linear">
              <keep-alive :include="cachedTags">
                <org-context-state v-if="orgGateActive" @retry="retryOrgContext" @signout="signOutOrg" />
                <component v-else :is="Component" :key="viewKey" />
              </keep-alive>
            </transition>
          </router-view>
        </el-main>
      </el-container>
    </el-container>
  </el-config-provider>
</template>

<script setup lang="ts">
  import { useAppStore } from '@/store/app'
  import { useTagsStore } from '@/store/tags'
  import { useOrgStore } from '@/store/org'
  import { useUserStore } from '@/store/user'
  import { ref, computed, watch } from 'vue'
  import { useRoute, useRouter } from 'vue-router'
  import GAside from '@/layout/components/aside.vue'
  import GHeader from '@/layout/components/header.vue'
  import Tags from '@/layout/components/tags/index.vue'
  import AdminMfaWarning from '@/components/AdminMfaWarning.vue'
  import OrgContextState from '@/views/org/components/OrgContextState.vue'
  import OrgLicenseExpiredBanner from '@/views/org/components/OrgLicenseExpiredBanner.vue'
  import { useOrgContextSync } from '@/views/org/composables/useOrgContextSync'
  import { isOrgRoute } from '@/utils/orgContext'

  const appStore = useAppStore()
  const tagStore = useTagsStore()
  const orgStore = useOrgStore()
  const userStore = useUserStore()
  const route = useRoute()
  const router = useRouter()
  const { retryOrgContext } = useOrgContextSync()
  const orgRoute = computed(() => isOrgRoute(route))
  const orgGateActive = computed(() => orgRoute.value && orgStore.contextState !== 'ready')
  const viewKey = computed(() => orgRoute.value
    ? `${typeof route.name === 'string' ? route.name : route.path}:${orgStore.contextEpoch}`
    : undefined)
  const signOutOrg = async () => {
    await userStore.logout()
    await router.replace('/login')
  }
  const sideBarWidth = computed(() => appStore.setting.locale.sideBarWidth)
  const leftWidth = computed(() => {
    if (appStore.setting.isMobile) {
      return '0'
    }
    return appStore.setting.sideIsCollapse ? '64px' : 'var(--sideBarWidth)'
  })

  const mobileAside = ref<{ revealActive: () => void } | null>(null)
  const cachedTags = ref<string[]>([])

  cachedTags.value = tagStore.cached

  watch(() => route.fullPath, () => {
    appStore.closeMobileMenu()
  })
</script>

<style lang="scss" scoped>
.app-shell {
  --app-header-height: 64px;
  min-height: 100vh;
  background: transparent;
}

.app-header {
  position: sticky;
  top: 0;
  z-index: 20;
  height: var(--app-header-height);
  border-bottom: 1px solid var(--color-border);
  background: color-mix(in srgb, var(--color-bg) 84%, transparent);
  color: var(--color-text);
  backdrop-filter: blur(18px);
  display: flex;
  overflow: hidden;
}

.app-left {
  position: sticky;
  top: 0;
  align-self: flex-start;
  height: 100vh;
  height: 100dvh;
  overflow: hidden;
  contain: layout style;
  transition: width 0.22s ease;
  will-change: width;
  border-right: 1px solid var(--color-border);
  background: var(--color-sidebar);
}

.app-container {
  min-height: 100vh;
  min-width: 0;
}

.header-tags {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
  padding: var(--space-2) var(--spacing-page);
  border-bottom: 1px solid var(--color-border);
  background: var(--color-bg);
}

.app-main {
  padding: var(--spacing-page);
  background: transparent;
  min-width: 0;
}

// Element Plus el-main otherwise creates a separate overflow ancestor.
.app-main--dashboard {
  overflow: visible;
}

// The custom client builder's sticky action bar must not be clipped by el-main.
.app-main--no-scroll {
  overflow: visible;
}

@media (max-width: 768px) {
  .app-left {
    display: none;
  }

  .app-shell {
    --app-header-height: 58px;
  }

  .app-main {
    padding: 16px;
  }

  .header-tags {
    padding: var(--space-2) 16px;
  }
}

:global(.mobile-nav-drawer .el-drawer__body) {
  min-height: 0;
  overflow: hidden;
  padding: 0;
  background: var(--color-sidebar);
}
</style>

<template>
  <div class="setting">
    <div class="menu-item">
      <theme-switch />
    </div>
    <div class="menu-item">
      <timezone-control />
    </div>
    <el-dropdown class="menu-item">
      <div class="title">
        <i class="el-icon el-tooltip__trigger" style="font-size: 24px;">
          <svg preserveAspectRatio="xMidYMid meet" viewBox="0 0 24 24" width="1.2em" height="1.2em">
            <path fill="currentColor"
                  d="m18.5 10l4.4 11h-2.155l-1.201-3h-4.09l-1.199 3h-2.154L16.5 10h2zM10 2v2h6v2h-1.968a18.222 18.222 0 0 1-3.62 6.301a14.864 14.864 0 0 0 2.336 1.707l-.751 1.878A17.015 17.015 0 0 1 9 13.725a16.676 16.676 0 0 1-6.201 3.548l-.536-1.929a14.7 14.7 0 0 0 5.327-3.042A18.078 18.078 0 0 1 4.767 8h2.24A16.032 16.032 0 0 0 9 10.877a16.165 16.165 0 0 0 2.91-4.876L2 6V4h6V2h2zm7.5 10.885L16.253 16h2.492L17.5 12.885z"></path>
          </svg>
        </i>
      </div>
      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item v-for="(v, k) in appStore.setting.langs" @click="changeLang(k)" :key="k">{{ v.name }}</el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
    <el-dropdown v-if="showApiDocs" class="menu-item" trigger="click" @command="openApiDocs">
      <button type="button" class="title api-docs-trigger" :aria-label="T('ApiDocumentation')" :title="T('ApiDocumentation')">
        <el-icon><el-icon-document /></el-icon>
        <span>{{ T('ApiDocumentation') }}</span>
        <el-icon><el-icon-arrow-down /></el-icon>
      </button>
      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item command="/swagger/index.html">{{ T('ClientApiDocumentation') }}</el-dropdown-item>
          <el-dropdown-item command="/admin/swagger/index.html">{{ T('AdminApiDocumentation') }}</el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
    <el-dropdown class="menu-item" trigger="click">
      <button type="button" class="title account-trigger" :aria-label="T('MyProfile')">
        <el-icon><el-icon-user-filled /></el-icon>
        <span class="nickname">{{ user.username }}</span>
        <el-icon><el-icon-arrow-down /></el-icon>
      </button>

      <template #dropdown>
        <el-dropdown-menu>
          <el-dropdown-item v-if="canAccess('MyInfo')" @click="router.push({ name: 'MyInfo' })">{{ T('MyProfile') }}</el-dropdown-item>
          <el-dropdown-item @click="showChangePwd">{{ T('ChangePassword') }}</el-dropdown-item>
          <el-dropdown-item v-if="canAccess('MyLoginLog')" @click="router.push({ name: 'MyLoginLog' })">{{ T('MyLoginHistory') }}</el-dropdown-item>
          <el-dropdown-item divided @click="logout">{{ T('Logout') }}</el-dropdown-item>
        </el-dropdown-menu>
      </template>
    </el-dropdown>
    <changePwdDialog v-model:visible="changePwdVisible"></changePwdDialog>
  </div>
</template>

<script setup lang="ts">
  import { useUserStore } from '@/store/user'
  import { useAppStore } from '@/store/app'
  import changePwdDialog from '@/components/changePwdDialog.vue'
  import { computed, ref } from 'vue'
  import { T } from '@/utils/i18n'
  import { canAccessRoute } from '../menu/sidebarRoutes.ts'
  import ThemeSwitch from '@/components/ui/ThemeSwitch.vue'
  import TimezoneControl from '@/components/ui/TimezoneControl.vue'
  import { useRouter } from 'vue-router'
  import { ElMessage } from 'element-plus'

  const userStore = useUserStore()
  const user = userStore
  const canAccess = (name: string) => canAccessRoute(userStore.route_names, name)
  const appStore = useAppStore()
  // The wildcard route grant identifies a server administrator.
  const showApiDocs = computed(() => userStore.route_names.includes('*') &&
    appStore.setting.appConfig.show_swagger === 1)
  const openApiDocs = (path: string) => window.open(path, '_blank', 'noopener,noreferrer')
  const router = useRouter()
  let logoutPromise: Promise<void> | null = null

  const logout = () => {
    if (logoutPromise) {
      return logoutPromise
    }

    logoutPromise = (async () => {
      const logoutSucceeded = await userStore.logout()
      await router.replace('/login')
      if (!logoutSucceeded) {
        ElMessage.error(T('LogoutFailed'))
      }
    })()

    return logoutPromise
  }

  const changePwdVisible = ref(false)
  const showChangePwd = () => {
    changePwdVisible.value = true
  }
  const changeLang = (v: string) => {
    appStore.changeLang(v)
  }
</script>

<style lang="scss" scoped>
.setting {
  margin-left: auto;
  display: flex;
  align-items: center;
  justify-content: space-around;
  gap: 12px;

  .menu-item {
    margin-left: 0;
  }
  .account-trigger,
  .api-docs-trigger {
    font: inherit;
    gap: 6px;
    white-space: nowrap;
  }
  .account-trigger:focus-visible,
  .api-docs-trigger:focus-visible {
    outline: 2px solid var(--color-primary);
    outline-offset: 2px;
  }

  .title {
    color: var(--color-text);
    display: flex;
    align-items: center;
    justify-content: space-around;
    min-height: 36px;
    padding: 0 10px;
    border: 1px solid var(--color-border);
    border-radius: 12px;
    background: var(--color-surface);
    cursor: pointer;


    .nickname {
      padding: 0 10px;
    }
  }
}

@media (max-width: 960px) {
  .api-docs-trigger span {
    display: none;
  }
}

@media (max-width: 640px) {
  .nickname {
    display: none;
  }
}
</style>

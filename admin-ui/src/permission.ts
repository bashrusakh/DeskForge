import { router } from '@/router'
import { useRouteStore } from '@/store/router'
import { useUserStore } from '@/store/user'
import { getToken } from '@/utils/auth'
import { pinia } from '@/store'
import NProgress from 'nprogress' // progress bar
import 'nprogress/nprogress.css'
import { useAppStore } from '@/store/app' // progress bar style
import { T } from '@/utils/i18n'
import { canAccessRoute } from '@/layout/components/menu/sidebarRoutes'
import { authRedirectQuery, defaultLandingRoute, DASHBOARD_PATH } from '@/utils/orgContext'
import type { RouteLocationNormalized } from 'vue-router'

NProgress.configure({ showSpinner: false }) // NProgress Configuration

const whiteList = ['/login', '/register']
const routeStore = useRouteStore(pinia)
const appStore = useAppStore(pinia)
appStore.getAdminConfig()

const loginLocation = (fullPath: string) => ({
  path: '/login',
  query: authRedirectQuery(fullPath),
})

const landingForRoute = (to: RouteLocationNormalized, userStore: ReturnType<typeof useUserStore>): string | null => {
  const targetPath = to.path === '/404' && to.redirectedFrom ? to.redirectedFrom.path : to.path
  if (targetPath !== '/' && targetPath !== DASHBOARD_PATH) return null
  if (userStore.organizations_enabled !== true) return null
  if (canAccessRoute(userStore.route_names, 'DashboardHome')) {
    return targetPath === '/' ? DASHBOARD_PATH : null
  }
  const target = defaultLandingRoute({
    role: userStore.role,
    orgRole: userStore.org_role,
    organizationsEnabled: userStore.organizations_enabled,
    routeNames: userStore.route_names,
  })
  return target === DASHBOARD_PATH ? null : target
}

router.beforeEach(async (to, _from, next) => {
  document.title = T(to.meta?.title as string) + ' - ' + appStore.setting.title
  NProgress.start()

  const token = getToken()
  if (!token) {
    //无token，跳转到登录
    if (whiteList.indexOf(to.path) !== -1) {
      next()
    } else {
      next(loginLocation(to.fullPath))
    }
  } else {
    //有token
    const userStore = useUserStore(pinia)

    if (!userStore.route_names.length) {
      const info = await userStore.info()
      if (!info) {
        await userStore.logout()
        next(loginLocation(to.fullPath))
      } else {
        const landing = landingForRoute(to, userStore)
        if (landing) {
          next({ path: landing, replace: true })
        } else {
          next({ ...to, replace: true })
        }
      }
    } else {
      const landing = landingForRoute(to, userStore)
      if (landing) {
        next({ path: landing, replace: true })
      } else {
        next()
      }
    }
  }
})

router.afterEach(() => {
  NProgress.done()
})

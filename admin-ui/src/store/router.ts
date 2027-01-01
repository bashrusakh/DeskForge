import { defineStore, acceptHMRUpdate } from 'pinia'
import { lastRoutes, asyncRoutes, router } from '@/router'
import type { AppRouteRecord } from '@/router'
import { routeRecordsForPrincipal } from '@/utils/orgContext'
import type { RouteRecordNameGeneric, RouteRecordRaw } from 'vue-router'

export type AddRoutesOptions = boolean | {
  organizationsEnabled?: boolean
  organizations_enabled?: boolean
}

export const resolveOrganizationsEnabled = (options?: AddRoutesOptions): boolean => {
  if (typeof options === 'boolean') return options
  if (!options) return false
  return options.organizationsEnabled === true || options.organizations_enabled === true
}

export const filterRoute = (
  routes: AppRouteRecord[],
  enableNames: string[],
  organizationsEnabled = true,
): AppRouteRecord[] => routeRecordsForPrincipal(routes, enableNames, organizationsEnabled)

interface RouteState {
  routes: RouteRecordRaw[]
  activeRoute: string
  loaded: number
  keepAlive: RouteRecordNameGeneric[]
}

let removeAddedRoutes: Array<() => void> = []

function clearAddedRoutes () {
  for (const remove of removeAddedRoutes) {
    try {
      remove()
    } catch (_) {
      // The route was already removed by a previous reset.
    }
  }
  removeAddedRoutes = []
}

export const useRouteStore = defineStore('router', {
  state: (): RouteState => ({
    routes: [],
    activeRoute: '',
    loaded: 0,
    keepAlive: [],
  }),
  actions: {
    addRoutes (accessRouteNames: string[], options: AddRoutesOptions = {}) {
      const organizationsEnabled = resolveOrganizationsEnabled(options)
      clearAddedRoutes()
      this.routes = routeRecordsForPrincipal(asyncRoutes, accessRouteNames, organizationsEnabled) as RouteRecordRaw[]
      this.keepAlive = []

      this.routes.forEach(route => {
        removeAddedRoutes.push(router.addRoute(route))
      })
      lastRoutes.forEach(route => {
        removeAddedRoutes.push(router.addRoute(route))
      })
      this.addKeepAlive(this.routes)
    },
    resetRoutes () {
      clearAddedRoutes()
      this.routes = []
      this.activeRoute = ''
      this.loaded = 0
      this.keepAlive = []
    },
    addKeepAlive (route: RouteRecordRaw | RouteRecordRaw[]) {
      if (Array.isArray(route)) {
        route.forEach(r => {
          this.addKeepAlive(r)
        })
      } else if (route.children && route.children.length) {
        this.addKeepAlive(route.children)
      } else if (route.meta?.keepAlive && !this.keepAlive.includes(route.name)) {
        this.keepAlive.push(route.name)
      }
    },
  },
})

if (import.meta.hot) {
  import.meta.hot.accept(acceptHMRUpdate(useRouteStore, import.meta.hot))
}

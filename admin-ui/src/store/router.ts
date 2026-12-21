import { defineStore, acceptHMRUpdate } from 'pinia'
import { lastRoutes, asyncRoutes, router } from '@/router'
import type { AppRouteRecord } from '@/router'
import type { RouteRecordNameGeneric, RouteRecordRaw } from 'vue-router'

function filterRoute (routes: AppRouteRecord[], enableNames: RouteRecordNameGeneric[]): AppRouteRecord[] {
  return routes.filter(route => {
    if (route.children && route.children.length) {
      return enableNames.includes(route.name) || route.children.some(r => enableNames.includes(r.name))
    } else {
      return enableNames.includes(route.name)
    }
  }).map(route => {
    if (route.children && route.children.length) {
      return {
        ...route,
        children: filterRoute(route.children as AppRouteRecord[], enableNames),
      }
    } else {
      return { ...route }
    }
  })
}

interface RouteState {
  routes: RouteRecordRaw[]
  activeRoute: string
  loaded: number
  keepAlive: RouteRecordNameGeneric[]
}

export const useRouteStore = defineStore('router', {
  state: (): RouteState => ({
    routes: [],
    activeRoute: '',
    loaded: 0,
    keepAlive: [],
  }),
  actions: {
    addRoutes (accessRouteNames: string[]) {
      if (accessRouteNames.includes('*')) {
        this.routes = asyncRoutes
      } else {
        this.routes = filterRoute(asyncRoutes, accessRouteNames)
      }

      this.routes.forEach(route => {
        router.addRoute(route)
      })
      lastRoutes.forEach(route => {
        router.addRoute(route)
      })
      this.addKeepAlive(this.routes)
    },
    addKeepAlive (route: RouteRecordRaw | RouteRecordRaw[]) {
      if (route instanceof Array) {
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

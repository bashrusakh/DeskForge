import { defineStore, acceptHMRUpdate } from 'pinia'
import { lastRoutes, asyncRoutes, router } from '@/router'

/** @typedef {import('vue-router').RouteRecordRaw} RouteRecordRaw */
/** @typedef {import('vue-router').RouteRecordNameGeneric} RouteRecordNameGeneric */

/**
 * @param {RouteRecordRaw[]} routes
 * @param {RouteRecordNameGeneric[]} enableNames
 * @returns {RouteRecordRaw[]}
 */
function filterRoute (routes, enableNames) {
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
        children: filterRoute(route.children, enableNames),
      }
    } else {
      return { ...route }
    }
  })
}

export const useRouteStore = defineStore('router', {
  state: () => /** @type {{ routes: RouteRecordRaw[], activeRoute: string, loaded: number, keepAlive: RouteRecordNameGeneric[] }} */ ({
    routes: [],
    activeRoute: '',
    loaded: 0,
    keepAlive: [],
  }),
  actions: {
    /** @param {string[]} accessRouteNames */
    addRoutes (accessRouteNames) {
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
    /** @param {RouteRecordRaw | RouteRecordRaw[]} route */
    addKeepAlive (route) {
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

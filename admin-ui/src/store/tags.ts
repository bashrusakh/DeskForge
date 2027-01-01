import { defineStore, acceptHMRUpdate } from 'pinia'
import type { RouteMeta, RouteRecordNameGeneric } from 'vue-router'
import { isOrgRoute, isOrgRouteName, type OrgQuery, type OrgQueryScalar } from '../utils/orgContext'

export interface Tag {
  name: string
  path: string
  fullPath: string
  query: OrgQuery
  title: string
  active: boolean
  closeable: boolean
  keepAlive?: boolean
}

export interface TagRoute {
  name?: RouteRecordNameGeneric
  fullPath: string
  query?: OrgQuery
  meta?: RouteMeta
}

interface TagsState {
  tags: Tag[]
  cached: string[]
}

const copyQuery = (query: unknown): OrgQuery => {
  const result: OrgQuery = {}
  if (!query || typeof query !== 'object') return result
  for (const [key, value] of Object.entries(query as Record<string, unknown>)) {
    if (typeof value === 'string' || typeof value === 'number' || value === null || value === undefined) {
      result[key] = value
    } else if (Array.isArray(value) && value.every(item =>
      typeof item === 'string' || typeof item === 'number' || item === null || item === undefined)) {
      result[key] = [...value] as OrgQueryScalar[]
    }
  }
  return result
}

export const useTagsStore = defineStore('tags', {
  state: (): TagsState => ({
    tags: [],
    cached: [],
  }),
  actions: {
    initTags () {
      // The home tag is intentionally not pre-seeded; routes add their own tags.
    },
    addTag (route: TagRoute) {
      if (typeof route.name !== 'string' || !route.name) return
      const name = route.name
      const tags = this.tags
      const existing = tags.find(t => t.name === name)
      const fullPath = typeof route.fullPath === 'string' ? route.fullPath : ''
      const query = copyQuery(route.query)
      const title = (route.meta?.title || name) as string
      if (existing) {
        existing.path = fullPath
        existing.fullPath = fullPath
        existing.query = query
        existing.title = title
        tags.forEach(t => { t.active = false })
        existing.active = true
      } else {
        tags.forEach(t => { t.active = false })
        if (route.meta?.keepAlive) {
          this.addCachedTag(name)
        }
        tags.push({
          name,
          path: fullPath,
          fullPath,
          query,
          title,
          active: true,
          closeable: true,
          keepAlive: route.meta?.keepAlive as boolean | undefined,
        })
      }
      this.$patch({ tags })
    },
    removeTag (tag: { name: string }) {
      const tags = this.tags
      const index = tags.findIndex(t => t.name === tag.name)
      if (index > -1) {
        if (tags[index].keepAlive) {
          this.removeCachedTag(tags[index].name)
        }
        tags.splice(index, 1)
      }
      this.$patch({ tags })
    },
    addCachedTag (name: string) {
      if (!this.cached.includes(name)) {
        this.cached.push(name)
      }
    },
    removeCachedTag (name: string) {
      if (this.cached.includes(name)) {
        this.cached.splice(this.cached.indexOf(name), 1)
      }
    },
    clearOrgTags () {
      const isOrgTag = (tag: Tag) =>
        isOrgRouteName(tag.name) || isOrgRoute(tag.fullPath) || isOrgRoute(tag.path)
      const removed = this.tags.filter(isOrgTag)
      if (!removed.length) return
      for (const tag of removed) this.removeCachedTag(tag.name)
      this.$patch({
        tags: this.tags.filter(tag => !isOrgTag(tag)),
        cached: this.cached.filter(name => !isOrgRouteName(name)),
      })
    },
    resetTags () {
      this.$patch({ tags: [], cached: [] })
    },
  },
})

if (import.meta.hot) {
  import.meta.hot.accept(acceptHMRUpdate(useTagsStore, import.meta.hot))
}

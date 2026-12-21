import { defineStore, acceptHMRUpdate } from 'pinia'
import type { RouteMeta, RouteRecordNameGeneric } from 'vue-router'

export interface Tag {
  name: string
  path: string
  title: string
  active: boolean
  closeable: boolean
  keepAlive?: boolean
}

export interface TagRoute {
  name?: RouteRecordNameGeneric
  fullPath: string
  meta?: RouteMeta
}

interface TagsState {
  tags: Tag[]
  cached: string[]
}

export const useTagsStore = defineStore('tags', {
  state: (): TagsState => ({
    tags: [],
    cached: [],
  }),
  actions: {
    initTags () {
      // this.tags.push(
      //   {
      //     name: 'Home',
      //     path: '/Home',
      //     title: '首页',
      //     active: false,
      //     closeable: false,
      //     keepAlive: false,
      //   })
    },
    addTag (route: TagRoute) {
      const tags = this.tags
      const name = route.name as string
      const existing = tags.find(t => t.name === name)
      if (existing) {
        tags.forEach(t => t.active = false)
        existing.active = true
      } else {
        tags.forEach(t => t.active = false)
        if (route.meta?.keepAlive) {
          this.addCachedTag(name)
        }
        tags.push({
          name,
          path: route.fullPath,
          title: (route.meta?.title || name) as string,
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

  },
})

if (import.meta.hot) {
  import.meta.hot.accept(acceptHMRUpdate(useTagsStore, import.meta.hot))
}

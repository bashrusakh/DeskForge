import { defineStore, acceptHMRUpdate } from 'pinia'

/**
 * @typedef {object} Tag
 * @property {string} name
 * @property {string} path
 * @property {string} title
 * @property {boolean} active
 * @property {boolean} closeable
 * @property {boolean} [keepAlive]
 */

/**
 * @typedef {object} TagRoute
 * @property {import('vue-router').RouteRecordNameGeneric} name
 * @property {string} fullPath
 * @property {import('vue-router').RouteMeta} [meta]
 */

export const useTagsStore = defineStore('tags', {
  state: () => /** @type {{ tags: Tag[], cached: string[] }} */ ({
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
    /** @param {TagRoute} route */
    addTag (route) {
      const tags = this.tags
      const name = /** @type {string} */ (route.name)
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
          title: /** @type {string} */ (route.meta?.title || name),
          active: true,
          closeable: true,
          keepAlive: /** @type {boolean | undefined} */ (route.meta?.keepAlive),
        })

      }
      this.$patch({ tags })
    },
    /** @param {{ name: string }} tag */
    removeTag (tag) {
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
    /** @param {string} name */
    addCachedTag (name) {
      if (!this.cached.includes(name)) {
        this.cached.push(name)
      }
    },
    /** @param {string} name */
    removeCachedTag (name) {
      if (this.cached.includes(name)) {
        this.cached.splice(this.cached.indexOf(name), 1)
      }

    },

  },
})

if (import.meta.hot) {
  import.meta.hot.accept(acceptHMRUpdate(useTagsStore, import.meta.hot))
}

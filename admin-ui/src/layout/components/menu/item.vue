<template>
  <el-sub-menu v-if="route.children&&route.children.filter(c=>!c.meta?.hide).length>1&&route.children.some(r => !r.meta?.hide)"
               :key="route.name"
               :index="route.name"
               :title="T(route.meta?.title) || T(route.name)"
               :data-menu-group="route.name"
  >
    <template #title>
      <el-icon v-if="route.meta?.icon">
        <component :is="`el-icon-${route.meta.icon}`"></component>
      </el-icon>
      <span :title="T(route.meta?.title) || T(route.name)">{{ T(route.meta?.title) || T(route.name) }}</span>
    </template>
    <menu-item v-for="(_route,_index) in route.children"
               :route="_route"
               :key="_route.name">
    </menu-item>
  </el-sub-menu>
  <el-menu-item v-else-if="!parseRoute(route).meta?.hide" :route="parseRoute(route)" :index="parseRoute(route).name" :title="T(parseRoute(route).meta?.title) || T(parseRoute(route).name)" :data-menu-route="parseRoute(route).name">
    <el-icon v-if="parseRoute(route).meta?.icon">
      <component :is="`el-icon-${parseRoute(route).meta?.icon}`"></component>
    </el-icon>
    <span :title="T(parseRoute(route).meta?.title) || T(parseRoute(route).name)">{{ T(parseRoute(route).meta?.title) || T(parseRoute(route).name) }}</span>
  </el-menu-item>
</template>

<script lang="ts">
  import { defineComponent, type PropType } from 'vue'
  import { T } from '@/utils/i18n'
  import type { SidebarRoute } from './sidebarRoutes.ts'

  export default defineComponent({
    name: 'MenuItem',
    props: {
      route: { type: Object as PropType<SidebarRoute>, required: true },
    },
    mounted () {
    },
    setup (props) {
      //判断仅有一个子项的route
      const parseRoute = (route: SidebarRoute): SidebarRoute => {
        if (route.children && route.children.filter(c => !c.meta?.hide).length === 1) {
          return route.children.filter(c => !c.meta?.hide)[0]
        } else {
          return route
        }
      }
      return {
        parseRoute,
        T,
      }
    },
  })
</script>

<style lang="scss" scoped>
</style>

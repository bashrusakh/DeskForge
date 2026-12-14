<template>
  <user-account-form v-if="validRoute" :key="accountId" :account-id="accountId" />
  <page-section v-else>
    <p>{{ T('AccountLoadError') }}</p>
    <el-button @click="router.replace({ name: 'UserList', query: userListRouteQuery(route.query) })">{{ T('Cancel') }}</el-button>
  </page-section>
</template>

<script setup>
import { computed } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { T } from '@/utils/i18n'
import PageSection from '@/components/ui/PageSection.vue'
import UserAccountForm from './UserAccountForm.vue'
import { userListRouteQuery } from './composables/accountFormContext.mjs'

const route = useRoute()
const router = useRouter()
const accountId = computed(() => route.name === 'UserAdd' ? 0 : Number(route.params.id))
const validRoute = computed(() => route.name === 'UserAdd' ||
  (route.name === 'UserEdit' && Number.isSafeInteger(accountId.value) && accountId.value > 0))
</script>

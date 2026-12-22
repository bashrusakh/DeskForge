<script setup lang="ts">
import { T } from '@/utils/i18n'
import type { PropType } from 'vue'
import type { ContactDraft } from '../contactDraft.ts'

defineProps({
  draft: { type: Object as PropType<ContactDraft>, required: true },
  scopeChanged: Boolean,
})
</script>

<template>
  <div class="credential-options">
    <p v-if="scopeChanged" role="status" class="field-help">{{ T('AddressBookCredentialScopeChanged') }}</p>
    <details>
      <summary>{{ T('AddressBookAdvancedCredentials') }}</summary>
      <el-form-item v-if="draft.collection_id === 0" :label="T('AddressBookPasswordHash')" prop="hash">
        <el-input v-model="draft.hash" type="password" show-password autocomplete="new-password" />
        <p class="field-help">{{ T('AddressBookHashHelp') }}</p>
      </el-form-item>
      <el-form-item v-else :label="T('Password')" prop="password">
        <el-input v-model="draft.password" type="password" show-password autocomplete="new-password" />
        <p class="field-help">{{ T('AddressBookSharedPasswordHelp') }}</p>
      </el-form-item>
    </details>
  </div>
</template>

<style scoped>
.credential-options { margin-bottom: 16px; }
.credential-options summary { cursor: pointer; margin-bottom: 12px; }
.field-help { width: 100%; color: var(--color-muted); font-size: 13px; }
</style>

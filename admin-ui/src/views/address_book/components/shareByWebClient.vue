<template>
  <el-form :model="formData" label-position="top" @submit.prevent="submitShare">
    <el-form-item :label="T('ID')" prop="id" required>
      {{ formData.id }}
    </el-form-item>
    <el-form-item v-if="!link" :label="T('Password')" prop="password" required :error="passwordError ? T('ParamRequired', { param: T('Password') }) : ''">
      <el-input ref="passwordInput" v-model="formData.password" type="password" show-password
                :disabled="loading" :aria-invalid="passwordError"
                :aria-describedby="passwordError ? 'share-password-error' : undefined"
                @update:model-value="passwordError = false"/>
      <template #error="{ error }">
        <span id="share-password-error" class="el-form-item__error" role="alert">{{ error }}</span>
      </template>
    </el-form-item>
    <el-form-item :label="T('ExpireTime')" prop="expire" required>
      <el-select v-model="formData.expire" :disabled="loading || !!link">
        <el-option
            v-for="item in expireTimes"
            :key="item.value"
            :label="item.label"
            :value="item.value"
        ></el-option>
      </el-select>
    </el-form-item>
    <el-form-item v-if="link" :label="T('Link')">
      <el-input ref="shareLinkInput" v-model="link" readonly>
        <template #append>
          <el-button :icon="CopyDocument" :aria-label="T('CommandCopy') + ' — ' + T('Link')" @click="copyLink"/>
        </template>
      </el-input>
    </el-form-item>
    <div v-if="failed" role="alert" class="share-error">{{ T('ShareCreationUnconfirmed') }}</div>
    <el-form-item>
      <el-button v-if="!link" :disabled="loading" @click="cancel">{{ T('Cancel') }}</el-button>
      <el-button v-if="!link" :loading="loading" :disabled="loading" native-type="submit" type="primary">{{ T('Submit') }}</el-button>
      <el-button v-else @click="cancel" type="success">{{ T('Close') }}</el-button>
    </el-form-item>
  </el-form>
</template>

<script setup lang="ts">
  import { T } from '@/utils/i18n'
  import { computed, nextTick, onBeforeUnmount, reactive, ref, watch } from 'vue'
  import { getV2ShareUrl } from '@/utils/webclient'
  import { addressBookShareByWebClient as shareByWebClient } from '@/api/client'
  import { CopyDocument } from '@element-plus/icons-vue'
  import { handleClipboard } from '@/utils/clipboard'
  import { sharePasswordRequired, confirmedShareToken } from './shareValidation.ts'
  import type { InputInstance } from 'element-plus'

  interface ShareForm {
    id: string | undefined
    password_type: 'once' | 'fixed'
    password: string
    expire: number
  }

  const props = defineProps({
    id: String,
  })
  const emits = defineEmits(['cancel', 'success', 'loading-change'])
  const formData = reactive<ShareForm>({
    id: props.id,
    password_type: 'once',
    password: '',
    expire: 1800,
  })
  const link = ref('')
  const passwordInput = ref<InputInstance | null>(null)
  const shareLinkInput = ref<InputInstance | null>(null)
  const passwordError = ref(false)
  const failed = ref(false)
  const loading = ref(false)
  let generation = 0
  let mounted = true
  const init = () => {
    generation++
    formData.id = props.id
    formData.password = ''
    formData.expire = 1800
    formData.password_type = 'once'
    link.value = ''
    passwordError.value = false
    failed.value = false
  }
  watch(() => props.id, init, { flush: 'sync' })
  onBeforeUnmount(() => {
    mounted = false
    generation++
    formData.password = ''
    link.value = ''
  })
  const expireTimes = computed(() => [
    { label: T('Minutes', { param: 5 }, 5), value: 300 },
    { label: T('Minutes', { param: 30 }, 30), value: 1800 },
    { label: T('Hours', { param: 1 }, 1), value: 3600 },
    { label: T('Days', { param: 1 }, 1), value: 86400 },
    { label: T('Weeks', { param: 1 }, 1), value: 604800 },
    { label: T('Months', { param: 1 }, 1), value: 2592000 },
    { label: T('Forever'), value: 0 },
  ])
  const cancel = () => {
    if (loading.value) return
    init()
    emits('cancel')
  }
  const submitShare = async () => {
    if (loading.value || link.value) return
    passwordError.value = false
    if (sharePasswordRequired(formData.password)) {
      passwordError.value = true
      await nextTick()
      passwordInput.value?.focus()
      return
    }
    const current = generation
    const payload = { ...formData, credential_format: 'password' as const }
    loading.value = true
    emits('loading-change', true)
    failed.value = false
    try {
      // The API ignores a missing id for the create flow; the form keeps it optional.
      const res = await shareByWebClient(payload as Parameters<typeof shareByWebClient>[0])
      if (!mounted || current !== generation) return
      const token = confirmedShareToken(res)
      if (!token) {
        failed.value = true
        return
      }
      link.value = getV2ShareUrl(token)
      formData.password = ''
      emits('success')
      await nextTick()
      if (mounted && current === generation) shareLinkInput.value?.focus()
    } catch {
      if (mounted && current === generation) failed.value = true
    } finally {
      if (mounted) {
        loading.value = false
        emits('loading-change', false)
      }
    }
  }

  const copyLink = (e: MouseEvent) => {
    handleClipboard(link.value, e)
  }

</script>

<style scoped lang="scss">
.share-error { color: var(--color-danger); margin-bottom: 16px; }
</style>

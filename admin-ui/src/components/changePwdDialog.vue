<template>
  <el-dialog v-model="v" :title="T(needsOldPassword ? 'ChangePassword' : 'AccountSetPassword')" width="min(480px, 92vw)" :show-close="!submitting" :close-on-click-modal="false" :close-on-press-escape="!submitting">
    <el-form ref="cpwd" :model="changePwdForm" :rules="chagePwdRules" label-position="top" :disabled="submitting">
      <el-form-item v-if="needsOldPassword" :label="T('OldPassword')" prop="old_password">
        <el-input v-model="changePwdForm.old_password" type="password" show-password autocomplete="current-password"></el-input>
      </el-form-item>
      <el-form-item :label="T('NewPassword')" prop="new_password">
        <el-input v-model="changePwdForm.new_password" type="password" show-password autocomplete="new-password"></el-input>
      </el-form-item>
      <el-form-item :label="T('ConfirmPassword')" prop="confirmPwd">
        <el-input v-model="changePwdForm.confirmPwd" type="password" show-password autocomplete="new-password"></el-input>
      </el-form-item>
      <el-form-item>
        <el-button @click="cancelChangePwd">{{ T('Cancel') }}</el-button>
        <el-button type="primary" :loading="submitting" @click="changePassword">{{ T(needsOldPassword ? 'ChangePassword' : 'AccountSetPassword') }}</el-button>
      </el-form-item>
    </el-form>
  </el-dialog>
</template>

<script setup lang="ts">

  import { computed, reactive, ref, watch } from 'vue'
  import { ElMessageBox, type FormInstance, type FormRules } from 'element-plus'
  import { userChangeCurPwd as changeCurPwd } from '@/api/client'
  import { useUserStore } from '@/store/user'
  import { useRouter } from 'vue-router'
  import { T } from '@/utils/i18n'
  import { isValidAccountPassword } from '@/views/user/composables/accountActions.ts'

  const props = defineProps<{ visible?: boolean }>()
  const emit = defineEmits<{ 'update:visible': [value: boolean] }>()
  const v = computed({
    get: () => props.visible,
    set: (val: boolean) => {
      emit('update:visible', val)
    },
  })

  // Watch for changes to the prop and emit an event if necessary
  // watch(() => props.visible, (newVal) => {
  //   emit('update:visible', newVal);
  // });
  const showChangePwd = () => {
    emit('update:visible', true)
    changePwdForm.old_password = ''
    changePwdForm.new_password = ''
    changePwdForm.confirmPwd = ''
  }
  const changePwdForm = reactive({
    old_password: '',
    new_password: '',
    confirmPwd: '',
  })
  const submitting = ref(false)
  const userStore = useUserStore()
  // Older servers or failed profile loads must not hide an existing credential field.
  const needsOldPassword = computed(() => userStore.has_local_password !== false)
  const chagePwdRules = computed<FormRules>(() => ({
    old_password: needsOldPassword.value ? [{ required: true, message: T('ParamRequired', { param: T('OldPassword') }), trigger: 'blur' }] : [],
    new_password: [
      { required: true, message: T('ParamRequired', { param: T('NewPassword') }), trigger: 'blur' },
      {
        validator: (rule, value, callback) => {
          if (!isValidAccountPassword(value)) {
            callback(new Error(T('AccountPasswordLength')))
          } else if (needsOldPassword.value && value === changePwdForm.old_password) {
            callback(new Error(T('NewPasswordEqualOldPassword'))) //'新密码不能与旧密码相同'
          } else {
            callback()
          }
        },
        trigger: 'blur',
      }],
    confirmPwd: [
      { required: true, message: T('ParamRequired', { param: T('ConfirmPassword') }), trigger: 'blur' },
      {
        validator: (rule, value, callback) => {
          if (value !== changePwdForm.new_password) {
            callback(new Error(T('PasswordNotMatchConfirmPassword')))
          } else {
            callback()
          }
        },
        trigger: 'blur',
      },
    ],
  }))
  const cpwd = ref<FormInstance>()
  watch(() => props.visible, (val) => {
    if (val) {
      changePwdForm.old_password = ''
      changePwdForm.new_password = ''
      changePwdForm.confirmPwd = ''
    }
  })
  const cancelChangePwd = () => {
    emit('update:visible', false)
  }

  const router = useRouter()

  const changePassword = async () => {
    if (submitting.value) return
    submitting.value = true
    try {
      if (!await cpwd.value!.validate().catch(() => false)) return
      const action = T(needsOldPassword.value ? 'ChangePassword' : 'AccountSetPassword')
      const confirm = await ElMessageBox.confirm(T('Confirm?', { param: action }), {
        confirmButtonText: T('Confirm'),
        cancelButtonText: T('Cancel'),
      }).catch(() => false)
      if (!confirm) return
      const payload: { new_password: string; old_password?: string } = { new_password: changePwdForm.new_password }
      if (needsOldPassword.value) payload.old_password = changePwdForm.old_password
      const res = await changeCurPwd(payload).catch(() => false)
      if (!res) return
      changePwdForm.old_password = ''
      changePwdForm.new_password = ''
      changePwdForm.confirmPwd = ''
      emit('update:visible', false)
      await ElMessageBox.alert(T('OperationSuccess'), action, {
        autofocus: true,
        confirmButtonText: 'OK',
      }).catch(() => {})
      await userStore.logout()
      router.push('/login')
    } finally {
      submitting.value = false
    }
  }
</script>

<style scoped lang="scss">

</style>

import { ref, onMounted, reactive, watch } from 'vue'
import { create, detail, update, remove } from '@/api/user'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useRouter } from 'vue-router'
import { list as groups } from '@/api/group'
import { T } from '@/utils/i18n'
import { ENABLE_STATUS, DISABLE_STATUS } from '@/utils/common_options'
import { isValidAccountPassword, buildCreateAccountPayload } from './accountActions.mjs'

const defaultForm = () => ({
  username: '', email: '', nickname: '', remark: '',
  group_id: null, is_admin: false, status: ENABLE_STATUS,
  password: '', confirmPassword: '', withoutLocalPassword: false,
})

export function useGetDetail (id) {
  let item = ref({})  //保留原始值
  let form = ref(defaultForm())
  const groupsList = ref([])
  const ready = ref(!(id > 0))
  const detailLoading = ref(false)
  const getDetail = async (id) => {
    if (detailLoading.value) return
    ready.value = false
    detailLoading.value = true
    try {
      const res = await detail(id).catch(() => false)
      if (!res?.data?.id) return
      item.value = { ...res.data }
      form.value = { ...res.data, is_admin: !!res.data.is_admin, status: res.data.status === ENABLE_STATUS ? ENABLE_STATUS : DISABLE_STATUS }
      ready.value = true
    } finally {
      detailLoading.value = false
    }
  }
  if (id > 0) {
    onMounted(_ => {getDetail(id)})
  }

  const getGroups = async () => {
    const res = await groups({ page_size: 9999 }).catch(_ => false)
    if (res) {
      groupsList.value = res.data.list
    }
  }
  onMounted(getGroups)
  return {
    form,
    item,
    getDetail,
    groupsList,
    ready,
    detailLoading,
  }
}

export function useSubmit (form, id, ready) {
  const root = ref(null)
  const submitting = ref(false)
  const router = useRouter()
  const rules = reactive({
    username: [{ required: true, message: T('ParamRequired', { param: T('Username') }) }],
    // email: [{ required: true, message: T('ParamRequired', { param: T('Email') }) }],
    group_id: [{ required: true, type: 'number', min: 1, message: T('ParamRequired', { param: T('Group') }) }],
    password: [{ required: true, validator: (_rule, value, callback) => {
      if (form.value.withoutLocalPassword || isValidAccountPassword(value)) callback()
      else callback(new Error(T('AccountPasswordLength')))
    }, trigger: 'blur' }],
    confirmPassword: [{ required: true, validator: (_rule, value, callback) => {
      if (form.value.withoutLocalPassword || (value && value === form.value.password)) callback()
      else callback(new Error(T('PasswordNotMatchConfirmPassword')))
    }, trigger: 'blur' }],
    // nickname: [{ required: true, message: '昵称是必须的' }],
    status: [{ required: true, message: T('ParamRequired', { param: T('Status') }) }],
  })

  const validate = async () => {
    const res = await root.value.validate().catch(err => false)
    return res
  }

  // On backend error the axios interceptor (utils/request.js) already
  // shows the server's `res.message` toast and rejects the promise,
  // turning `res` into `false` here. Returning false is enough — adding
  // another `OperationFailed` toast would duplicate the real error.
  const submitCreate = async () => {
    const payload = buildCreateAccountPayload(form.value)
    if (!payload) return false
    const res = await create(payload).catch(_ => false)
    return !!res && res.code === 0
  }

  const submitUpdate = async () => {
    const res = await update(form.value).catch(_ => false)
    return !!res && res.code === 0
  }
  const submitFunc = id > 0 ? submitUpdate : submitCreate

  const submit = async () => {
    if (submitting.value || !ready.value) return
    submitting.value = true
    try {
      if (!await validate()) return
      const res = await submitFunc()
      if (res) {
        ElMessage.success(T('OperationSuccess'))
        router.back()
      }
    } finally {
      submitting.value = false
    }
  }

  const cancel = () => {
    router.back()
  }

  return {
    root,
    rules,
    validate,
    submit,
    submitting,
    cancel,
  }
}



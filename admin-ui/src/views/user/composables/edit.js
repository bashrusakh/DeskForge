import { computed, ref, onMounted, onBeforeUnmount, reactive } from 'vue'
import { userCreate as create, userDetail as detail, userUpdate as update, groupList as groups } from '@/api/client'
import { ElMessage } from 'element-plus'
import { useRoute, useRouter } from 'vue-router'
import { getToken } from '@/utils/auth'
import { T } from '@/utils/i18n'
import { ENABLE_STATUS, DISABLE_STATUS } from '@/utils/common_options'
import { isValidAccountPassword, buildCreateAccountPayload } from './accountActions.ts'
import { accountFormSnapshot, userListRouteQuery } from './accountFormContext.ts'

const defaultForm = () => ({
  username: '', email: '', nickname: '', remark: '',
  group_id: null, is_admin: false, status: ENABLE_STATUS,
  password: '', confirmPassword: '', withoutLocalPassword: false,
})

export function useGetDetail (id) {
  const item = ref({})
  const form = ref(defaultForm())
  const baseline = ref(accountFormSnapshot(form.value))
  const markClean = () => { baseline.value = accountFormSnapshot(form.value) }
  const dirty = computed(() => baseline.value !== accountFormSnapshot(form.value))
  /** @type {import('vue').Ref<Array<{ id: number, name: string }>>} */
  const groupsList = ref([])
  const ready = ref(!(id > 0))
  const detailLoading = ref(false)
  const getDetail = async (id) => {
    if (detailLoading.value) return
    ready.value = false
    detailLoading.value = true
    try {
      const res = await detail(id).catch(() => false)
      if (res?.code !== 0 || res.data?.id !== id) return
      item.value = { ...res.data }
      form.value = { ...res.data, is_admin: !!res.data.is_admin, status: res.data.status === ENABLE_STATUS ? ENABLE_STATUS : DISABLE_STATUS }
      markClean()
      ready.value = true
    } finally {
      detailLoading.value = false
    }
  }
  if (id > 0) {
    onMounted(_ => {getDetail(id)})
  }

  const groupsLoading = ref(true)
  const groupsFailed = ref(false)
  const getGroups = async () => {
    groupsLoading.value = true
    groupsFailed.value = false
    try {
      const res = await groups({ page_size: 9999 }).catch(() => false)
      if (!res?.data) {
        groupsFailed.value = true
        return
      }
      groupsList.value = res.data.list || []
    } finally {
      groupsLoading.value = false
    }
  }
  onMounted(getGroups)
  return {
    form,
    dirty,
    markClean,
    item,
    getDetail,
    groupsList,
    getGroups,
    groupsLoading,
    groupsFailed,
    ready,
    detailLoading,
  }
}

export function useSubmit (form, id, ready, groupsLoading, groupsFailed, markClean) {
  /** @type {import('vue').Ref<import('element-plus').FormInstance | null>} */
  const root = ref(null)
  const submitting = ref(false)
  const router = useRouter()
  const route = useRoute()
  const saved = ref(false)
  let mounted = true
  onBeforeUnmount(() => { mounted = false })
  const returnToList = () => router.replace({ name: 'UserList', query: userListRouteQuery(route.query) })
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
    const res = await /** @type {import('element-plus').FormInstance} */ (root.value).validate().catch(err => false)
    return res
  }

  // On backend error the admin client already shows the server's
  // `res.message` toast and rejects the promise,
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
    if (submitting.value || saved.value || !ready.value || groupsLoading.value || groupsFailed.value) return
    submitting.value = true
    const sessionToken = getToken()
    try {
      if (!await validate() || !mounted || !sessionToken || getToken() !== sessionToken) return
      const res = await submitFunc()
      if (res && mounted && getToken() === sessionToken) {
        // A successful create must never be resubmitted if navigation fails.
        saved.value = true
        form.value.password = ''
        form.value.confirmPassword = ''
        markClean()
        ElMessage.success(T('OperationSuccess'))
        // The successful state remains visible if navigation is rejected.
        await returnToList().catch(() => false)
      }
    } finally {
      submitting.value = false
    }
  }

  const cancel = () => {
    if (!submitting.value) return returnToList()
  }

  return {
    root,
    rules,
    validate,
    submit,
    submitting,
    saved,
    cancel,
  }
}



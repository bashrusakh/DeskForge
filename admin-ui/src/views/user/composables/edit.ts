import { computed, ref, onMounted, onBeforeUnmount, reactive, type Ref } from 'vue'
import { userCreate as create, userDetail as detail, userUpdate as update, groupList as groups } from '@/api/client'
import { ElMessage, type FormInstance, type FormRules } from 'element-plus'
import { useRoute, useRouter } from 'vue-router'
import { getToken } from '@/utils/auth'
import { T } from '@/utils/i18n'
import { ENABLE_STATUS, DISABLE_STATUS } from '@/utils/common_options'
import { isValidAccountPassword, buildCreateAccountPayload } from './accountActions.ts'
import { accountFormSnapshot, userListRouteQuery } from './accountFormContext.ts'

type AccountStatus = Parameters<typeof update>[0]['status']
type AccountRole = NonNullable<Parameters<typeof update>[0]['role']>

export interface AccountFormState extends Record<string, unknown> {
  id?: number
  avatar?: string
  username: string
  email: string
  nickname: string
  remark: string
  group_id: number | null
  role: AccountRole
  status: AccountStatus
  password: string
  confirmPassword: string
  withoutLocalPassword: boolean
}

export interface GroupOption {
  id: number
  name: string
}

const defaultForm = (): AccountFormState => ({
  username: '', email: '', nickname: '', remark: '',
  group_id: null, role: 'self-service', status: ENABLE_STATUS,
  password: '', confirmPassword: '', withoutLocalPassword: false,
})

export function useGetDetail (id: number) {
  const item = ref<Record<string, unknown>>({})
  const form = ref(defaultForm())
  const baseline = ref(accountFormSnapshot(form.value))
  const markClean = () => { baseline.value = accountFormSnapshot(form.value) }
  const dirty = computed(() => baseline.value !== accountFormSnapshot(form.value))
  const groupsList = ref<GroupOption[]>([])
  const ready = ref(!(id > 0))
  const detailLoading = ref(false)
  const getDetail = async (id: number) => {
    if (detailLoading.value) return
    ready.value = false
    detailLoading.value = true
    try {
      const res = await detail(id).catch(() => null)
      if (res?.code !== 0 || res.data?.id !== id) return
      item.value = { ...res.data }
      form.value = {
        ...defaultForm(),
        id: res.data.id,
        avatar: res.data.avatar,
        username: res.data.username ?? '',
        email: res.data.email ?? '',
        nickname: res.data.nickname ?? '',
        remark: res.data.remark ?? '',
        group_id: res.data.group_id ?? null,
        role: res.data.role || 'self-service',
        status: res.data.status === ENABLE_STATUS ? ENABLE_STATUS : DISABLE_STATUS,
      }
      markClean()
      ready.value = true
    } finally {
      detailLoading.value = false
    }
  }
  if (id > 0) {
    onMounted(() => { getDetail(id) })
  }

  const groupsLoading = ref(true)
  const groupsFailed = ref(false)
  const getGroups = async () => {
    groupsLoading.value = true
    groupsFailed.value = false
    try {
      const res = await groups({ page_size: 9999 }).catch(() => null)
      if (!res?.data) {
        groupsFailed.value = true
        return
      }
      groupsList.value = (res.data.list || []) as GroupOption[]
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

export function useSubmit (
  form: Ref<AccountFormState>,
  id: number,
  ready: Ref<boolean>,
  groupsLoading: Ref<boolean>,
  groupsFailed: Ref<boolean>,
  markClean: () => void,
) {
  const root = ref<FormInstance | null>(null)
  const submitting = ref(false)
  const router = useRouter()
  const route = useRoute()
  const saved = ref(false)
  let mounted = true
  onBeforeUnmount(() => { mounted = false })
  const returnToList = () => router.replace({ name: 'UserList', query: userListRouteQuery(route.query) })
  const rules = reactive<FormRules>({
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
    const res = await root.value!.validate().catch(() => false)
    return res
  }

  // On backend error the admin client already shows the server's
  // `res.message` toast and rejects the promise,
  // turning `res` into `false` here. Returning false is enough — adding
  // another `OperationFailed` toast would duplicate the real error.
  // The form keeps an unselected group as null for the select; the API
  // requires a selected group and its own status codes.
  const accountBody = (form: AccountFormState): Parameters<typeof update>[0] | null => {
    if (form.group_id === null) return null
    return {
      id: form.id,
      avatar: form.avatar,
      username: form.username,
      email: form.email,
      nickname: form.nickname,
      remark: form.remark,
      group_id: form.group_id,
      role: form.role,
      status: form.status,
    }
  }

  const submitCreate = async () => {
    const account = accountBody(form.value)
    if (!account) return false
    const payload = buildCreateAccountPayload({
      ...account,
      password: form.value.password,
      confirmPassword: form.value.confirmPassword,
      withoutLocalPassword: form.value.withoutLocalPassword,
    })
    if (!payload) return false
    const res = await create(payload).catch(() => null)
    return !!res && res.code === 0
  }

  const submitUpdate = async () => {
    const account = accountBody(form.value)
    if (!account) return false
    const res = await update(account).catch(() => null)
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

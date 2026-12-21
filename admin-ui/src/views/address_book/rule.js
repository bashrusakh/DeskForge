import { computed, reactive, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { addressBookCollectionRuleList as admin_list, addressBookCollectionRuleCreate as admin_create, addressBookCollectionRuleUpdate as admin_update, addressBookCollectionRuleRemove as admin_remove } from '@/api/client'
import { myAddressBookCollectionRuleList as my_list, myAddressBookCollectionRuleCreate as my_create, myAddressBookCollectionRuleUpdate as my_update, myAddressBookCollectionRuleRemove as my_remove } from '@/api/client'
import { userGroupUsers as admin_groupUsers, myGroupUsers as my_groupUsers } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'

const apis = {
  admin: { list: admin_list, remove: admin_remove, update: admin_update, create: admin_create, groupUsers: admin_groupUsers },
  my: { list: my_list, remove: my_remove, create: my_create, update: my_update, groupUsers: my_groupUsers },
}

export function useRepositories (api_type = 'my') {
  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    collection_id: null,
  })

  const getList = createLatestListLoader(listQuery, listRes, apis[api_type].list)
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const del = async (row) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(_ => false)
    if (!cf) {
      return false
    }

    const res = await apis[api_type].remove({ id: row.id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  /** @type {import('vue').ComputedRef<Array<{ label: string, value: number }>>} */
  const rules = computed(_ => [
    { label: T('Read'), value: 1 },
    { label: T('ReadWrite'), value: 2 },
    { label: T('FullControl'), value: 3 },
  ])
  const TYPE_U = 1
  const TYPE_G = 2
  /** @type {import('vue').ComputedRef<Array<{ label: string, value: number }>>} */
  const types = computed(_ => [
    { label: T('Group'), value: TYPE_G },
    { label: T('User'), value: TYPE_U },
  ])
  const formVisible = ref(false)
  const formData = reactive({
    id: 0,
    collection_id: null,
    type: TYPE_U,
    rule: 1,
    g_id: null,
    u_id: null,
    to_id: null,
    user_id: null,
  })

  const toEdit = (row) => {
    formVisible.value = true
    //将row中的数据赋值给formData
    Object.keys(formData).forEach(key => {
      formData[key] = row[key]
    })
    if (row.type === TYPE_U) {
      formData.u_id = row.to_id
      formData.g_id = users.value.find(u => u.id === row.to_id)?.group_id
    } else {
      formData.g_id = row.to_id
      formData.u_id = null
    }
  }
  const toAdd = () => {
    //初始化formData
    formData.id = 0
    formData.type = TYPE_U
    formData.rule = 1
    formData.g_id = null
    formData.u_id = null

    formVisible.value = true

  }
  const submitting = ref(false)
  const submit = async () => {
    if (submitting.value || recipientsLoading.value || recipientsError.value) return
    const to_id = formData.type === TYPE_G ? formData.g_id : formData.u_id
    const recipients = formData.type === TYPE_G ? groups.value : users.value.filter(u => u.id !== formData.user_id)
    if (![TYPE_G, TYPE_U].includes(formData.type) || ![1, 2, 3].includes(formData.rule) ||
        !recipients.some(recipient => recipient.id === to_id)) {
      ElMessage.warning(T('RuleSelectRecipient'))
      return
    }
    submitting.value = true
    try {
      const api = formData.id ? apis[api_type].update : apis[api_type].create
      const { id, collection_id, user_id, type, rule } = formData
      const res = await api({ id, collection_id, user_id, type, rule, to_id }).catch(() => false)
      if (res?.code === 0) {
        ElMessage.success(T('OperationSuccess'))
        formVisible.value = false
        getList()
      }
    } finally {
      submitting.value = false
    }
  }
  /** @type {import('vue').Ref<Array<{ id: number, name?: string, children?: Array<{ id: number, username?: string }> }>>} */
  const groups = ref([])
  /** @type {import('vue').Ref<Array<{ id: number, username?: string, group_id?: number }>>} */
  const users = ref([])
  const recipientsLoading = ref(true)
  const recipientsError = ref(false)
  let recipientGeneration = 0
  const getGroupUsers = async () => {
    // /user/groupUsers is admin-only; the personal address book uses
    // /my/groupUsers (BackendUserAuth) so non-admins can still pick
    // grantees for their own collection rules.
    const generation = ++recipientGeneration
    recipientsLoading.value = true
    recipientsError.value = false
    const res = await apis[api_type].groupUsers().catch(() => false)
    if (generation !== recipientGeneration) return
    recipientsLoading.value = false
    if (res?.code === 0 && Array.isArray(res.data?.groups) && Array.isArray(res.data?.users) &&
        res.data.groups.every(group => group && Number.isInteger(group.id)) &&
        res.data.users.every(user => user && Number.isInteger(user.id))) {
      groups.value = res.data.groups.map(item => ({
        ...item,
        children: res.data.users.filter(user => user.group_id === item.id),
      }))
      users.value = res.data.users
    } else {
      recipientsError.value = true
      groups.value = []
      users.value = []
    }
  }
  const changeGId = () => {
    formData.u_id = null
  }
  return {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    formVisible,
    formData,
    toEdit,
    toAdd,
    submit,
    submitting,
    recipientsLoading,
    recipientsError,
    removeApi: apis[api_type].remove,
    rules,
    types,
    groups,
    users,
    getGroupUsers,
    TYPE_G,
    TYPE_U,
    changeGId,
  }
}

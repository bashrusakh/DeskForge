import { computed, reactive, ref, watch } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { addressBookCreate as admin_create, addressBookList as admin_list, addressBookRemove as admin_remove, addressBookUpdate as admin_update } from '@/api/client'
import { myAddressBookBatchUpdateTags as batchUpdateTags, myAddressBookList as my_list, myAddressBookCreate as my_create, myAddressBookUpdate as my_update, myAddressBookRemove as my_remove } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { useRepositories as useCollectionRepositories } from '@/views/address_book/collection'
import { useRepositories as useTagRepositories } from '@/views/tag/index'
import { peerSimpleData as simpleData } from '@/api/client'
import { normalizeDeviceId } from '@/utils/deviceConnection.ts'
import { createContactDraft, contactDraftFromPeer, contactCredentialScope, clearContactCredentials } from './contactDraft.ts'
import { ownerId, collectionId, reloadScopedOptions, directoryIssue } from './contactDirectoryScope.ts'

const apis = {
  admin: { list: admin_list, remove: admin_remove, update: admin_update, create: admin_create },
  my: { list: my_list, remove: my_remove, create: my_create, update: my_update },
}

export function useRepositories (api_type = 'my') {
  const {
    listRes: collectionListRes,
    listQuery: collectionListQuery,
    getList: loadCollections,
  } = useCollectionRepositories(api_type)
  collectionListQuery.page_size = 9999
  const getCollectionList = () => reloadScopedOptions(loadCollections, api_type === 'my' || ownerId(collectionListQuery.user_id) !== null)

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'alias', sort_order: 'asc',
    id: /** @type {string | null} */ (null),
    user_id: /** @type {number | null} */ (null),
    username: /** @type {string | null} */ (null),
    hostname: /** @type {string | null} */ (null),
    collection_id: /** @type {number | null} */ (null),
  })

  const getList = createLatestListLoader(listQuery, listRes, apis[api_type].list, async rows => {
    const ids = rows.map(item => item.id)
    if (!ids.length) return rows
    const peers = await simpleData({ ids }).catch(() => false)
    const peerRows = peers?.data?.list
    if (!Array.isArray(peerRows)) return rows
    return rows.map(item => ({ ...item, peer: peerRows.find(peer => peer.id === item.id) }))
  })
  const handlerQuery = () => {
    listQuery.id = normalizeDeviceId(listQuery.id)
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

    const res = await apis[api_type].remove({ row_id: row.row_id }).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  //创建或者修改
  const platformList = [
    { label: 'Windows', value: 'Windows', icon: 'windows' },
    { label: 'Linux', value: 'Linux', icon: 'linux' },
    { label: 'Mac OS', value: 'Mac OS', icon: 'mac' },
    { label: 'Android', value: 'Android', icon: 'android' },
  ]
  const formVisible = ref(false)
  const formData = reactive(createContactDraft())
  const originalScope = ref(null)
  const credentialScope = computed(() => contactCredentialScope(formData))
  const credentialScopeChanged = computed(() => originalScope.value !== null && credentialScope.value !== originalScope.value)
  watch(credentialScope, () => clearContactCredentials(formData), { flush: 'sync' })
  const submitting = ref(false)
  const {
    listRes: collectionListResForUpdate,
    listQuery: collectionListQueryForUpdate,
    getList: loadFormCollections,
  } = useCollectionRepositories(api_type)
  collectionListQueryForUpdate.page_size = 9999
  const getCollectionListForUpdate = () => reloadScopedOptions(loadFormCollections, api_type === 'my' || ownerId(collectionListQueryForUpdate.user_id) !== null)
  const {
    listRes: tagListRes,
    listQuery: tagListQuery,
    getList: loadFormTags,
  } = useTagRepositories(api_type)
  tagListQuery.page_size = 9999
  const getTagList = () => reloadScopedOptions(loadFormTags, collectionId(tagListQuery.collection_id) !== null && (api_type === 'my' || ownerId(tagListQuery.user_id) !== null))
  const resetFormOptions = () => {
    collectionListQueryForUpdate.user_id = null
    tagListQuery.user_id = null
    tagListQuery.collection_id = null
    loadFormCollections.reset()
    loadFormTags.reset()
  }

  const toEdit = (row) => {
    originalScope.value = contactCredentialScope(row)
    formVisible.value = true
    //将row中的数据赋值给formData
    Object.keys(formData).forEach(key => {
      formData[key] = key === 'hash' || key === 'password' ? '' : row[key]
    })
    collectionListQueryForUpdate.user_id = ownerId(row.user_id)
    tagListQuery.user_id = ownerId(row.user_id)
    tagListQuery.collection_id = collectionId(row.collection_id)
    getCollectionListForUpdate()
    getTagList()

  }
  const toAdd = () => {
    originalScope.value = null
    Object.assign(formData, createContactDraft())
    resetFormOptions()
    if (api_type === 'my') {
      formData.collection_id = 0
      getCollectionListForUpdate()
      changeCollectionForUpdate(0)
    }
    formVisible.value = true
  }
  const submit = async () => {
    if (submitting.value) return
    const issue = directoryIssue(collectionListResForUpdate, tagListRes)
    if (issue) {
      ElMessage.warning(T(issue))
      return
    }
    if (!formData.id?.trim()) {
      ElMessage.warning(T('ParamRequired', { param: 'ID' }))
      return
    }
    if (api_type === 'admin' && ownerId(formData.user_id) === null) {
      ElMessage.warning(T('ParamRequired', { param: T('Owner') }))
      return
    }
    if (collectionId(formData.collection_id) === null) {
      ElMessage.warning(T('ParamRequired', { param: T('AddressBook') }))
      return
    }
    submitting.value = true
    try {
      const api = formData.row_id ? apis[api_type].update : apis[api_type].create
      const res = await api({ ...formData }).catch(() => false)
      if (res?.code === 0) {
        ElMessage.success(T('OperationSuccess'))
        formVisible.value = false
        getList()
      }
    } finally {
      submitting.value = false
    }
  }

  /** @param {unknown} val */
  const changeQueryUser = (val) => {
    listQuery.collection_id = null
    collectionListQuery.user_id = ownerId(val)
    return getCollectionList()
  }
  const changeUserForUpdate = (val) => {
    const owner = ownerId(val)
    resetFormOptions()
    formData.user_id = owner
    formData.tags = []
    formData.collection_id = owner === null ? null : 0
    collectionListQueryForUpdate.user_id = owner
    getCollectionListForUpdate()
    return changeCollectionForUpdate(formData.collection_id)
  }
  const changeCollectionForUpdate = (val) => {
    formData.tags = []
    tagListQuery.user_id = ownerId(formData.user_id)
    tagListQuery.collection_id = collectionId(val)
    return getTagList()
  }

  const fromPeer = (peer) => {
    originalScope.value = null
    Object.assign(formData, contactDraftFromPeer(peer))
    resetFormOptions()
    if (api_type === 'my') {
      formData.collection_id = 0
      getCollectionListForUpdate()
      changeCollectionForUpdate(0)
    }
  }

  return {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    collectionListQuery,
    getCollectionList,
    collectionListRes,
    changeQueryUser,

    platformList,

    del,

    formVisible,
    formData,
    credentialScopeChanged,
    submitting,
    toEdit,
    toAdd,
    submit,
    getCollectionListForUpdate,
    collectionListResForUpdate,
    changeUserForUpdate,
    changeCollectionForUpdate,
    tagListQuery,
    getTagList,
    tagListRes,

    fromPeer,
  }
}

export function useBatchUpdateTagsRepositories () {
  const {
    listRes: tagListRes,
    listQuery: tagListQuery,
    getList: getTagList,
  } = useTagRepositories('my')
  tagListQuery.page_size = 9999

  const visible = ref(false)
  const show = () => {
    if (formData.value.row_ids.length === 0) {
      ElMessage.warning(T('PleaseSelectData'))
      return
    }
    visible.value = true
  }
  const formData = ref({
    tags: /** @type {string[]} */ ([]),
    row_ids: /** @type {number[]} */ ([]),
  })
  const submit = async () => {
    if (formData.value.row_ids.length === 0) {
      ElMessage.warning(T('PleaseSelectData'))
      return false
    }
    if (formData.value.tags.length === 0) {
      // Allow clearing tags, but confirm first — an accidental "Save"
      // with an empty list would wipe tags from every selected entry.
      const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('ClearTags') }), {
        confirmButtonText: T('Confirm'),
        cancelButtonText: T('Cancel'),
        type: 'warning',
      }).catch(_ => false)
      if (!cf) {
        return false
      }
    }
    const res = await batchUpdateTags(formData.value).catch(_ => false)
    if (res) {
      ElMessage.success(T('Success'))
      visible.value = false
      return true
    }
    return false
  }

  return {
    tagListQuery,
    getTagList,
    tagListRes,

    visible,
    formData,
    show,
    submit,
  }
}

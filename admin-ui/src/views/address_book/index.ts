import { computed, reactive, ref, watch, type Ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { addressBookCreate as admin_create, addressBookList as admin_list, addressBookRemove as admin_remove, addressBookUpdate as admin_update } from '@/api/client'
import { myAddressBookBatchUpdateTags as batchUpdateTags, myAddressBookList as my_list, myAddressBookCreate as my_create, myAddressBookUpdate as my_update, myAddressBookRemove as my_remove } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { useRepositories as useCollectionRepositories } from '@/views/address_book/collection'
import { useRepositories as useTagRepositories } from '@/views/tag/index'
import { peerSimpleData as simpleData } from '@/api/client'
import { normalizeDeviceId } from '@/utils/deviceConnection.ts'
import { createContactDraft, contactDraftFromRow, contactDraftFromPeer, contactCredentialScope, clearContactCredentials, type ContactDraft, type PeerIdentity } from './contactDraft.ts'
import { ownerId, collectionId, reloadScopedOptions, directoryIssue } from './contactDirectoryScope.ts'
import { peerPresenceFromRows, peerPresenceValue, type PeerPresence } from '@/utils/peerPresence.ts'

const apis = {
  admin: { list: admin_list, remove: admin_remove, update: admin_update, create: admin_create },
  my: { list: my_list, remove: my_remove, create: my_create, update: my_update },
}

export type AddressBookScope = keyof typeof apis

export interface AddressBookPeer {
  id?: string
  // Computed by the API on the simpleData enrichment row. It may be absent
  // or empty for unmatched or ambiguous devices, which renders as unknown.
  presence?: string
  [key: string]: unknown
}

export interface AddressBookRow {
  id?: string
  row_id?: number
  alias?: string
  hostname?: string
  user_id?: number
  collection_id?: number
  username?: string
  deleted?: boolean
  peer?: AddressBookPeer
  [key: string]: unknown
}

export interface AddressBookQueryState {
  page: number
  page_size: number
  sort_by: string
  sort_order: string
  id: string | null
  user_id: number | null
  username: string | null
  hostname: string | null
  collection_id: number | null
  [key: string]: unknown
}

export interface PlatformOption {
  label: string
  value: string
  icon: string
}

export function useRepositories (api_type: AddressBookScope = 'my') {
  const {
    listRes: collectionListRes,
    listQuery: collectionListQuery,
    getList: loadCollections,
  } = useCollectionRepositories(api_type)
  collectionListQuery.page_size = 9999
  const getCollectionList = () => reloadScopedOptions(loadCollections, api_type === 'my' || ownerId(collectionListQuery.user_id) !== null)

  const listRes = reactive({
    list: [] as AddressBookRow[], total: 0, loading: false, error: false,
  })
  const listQuery = reactive<AddressBookQueryState>({
    page: 1,
    page_size: 10,
    sort_by: 'alias', sort_order: 'asc',
    id: null,
    user_id: null,
    username: null,
    hostname: null,
    collection_id: null,
  })

  const getList = createLatestListLoader(listQuery, listRes, params => apis[api_type].list(params as never), async rows => {
    const items = rows as AddressBookRow[]
    const ids = items.filter(item => !item.deleted).map(item => item.id) as string[]
    if (!ids.length) return items
    const peers = await simpleData({ ids }).catch(() => null)
    const peerRows = peers?.data?.list
    if (!Array.isArray(peerRows)) return items
    return items.map(item => {
      if (item.deleted) return item
      const matches = peerRows.filter(peer => peer.id === item.id)
      // Presence is resolved across every matching row (see the helper);
      // the other peer fields keep the existing first-match view.
      const peer = matches[0]
      return {
        ...item,
        peer: peer ? { ...peer, presence: peerPresenceFromRows(matches) } : undefined,
      }
    })
  })
  // Presence comes from the simpleData enrichment of each row's device id.
  // A missing or invalid value stays unknown, never offline.
  const presence = (row?: AddressBookRow | null): PeerPresence => peerPresenceValue(row?.peer?.presence)
  const handlerQuery = () => {
    listQuery.id = normalizeDeviceId(listQuery.id)
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const del = async (row: { row_id?: number }) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(() => false)
    if (!cf) {
      return false
    }

    const res = await apis[api_type].remove({ row_id: row.row_id } as never).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  //创建或者修改
  const platformList: PlatformOption[] = [
    { label: 'Windows', value: 'Windows', icon: 'windows' },
    { label: 'Linux', value: 'Linux', icon: 'linux' },
    { label: 'Mac OS', value: 'Mac OS', icon: 'mac' },
    { label: 'Android', value: 'Android', icon: 'android' },
  ]
  const formVisible = ref(false)
  const formData = reactive<ContactDraft>(createContactDraft())
  const originalScope: Ref<string | null> = ref(null)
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

  const toEdit = (row: Record<string, unknown>) => {
    originalScope.value = contactCredentialScope(row)
    formVisible.value = true
    //将row中的数据赋值给formData
    Object.assign(formData, contactDraftFromRow(row))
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
      const res = await api({ ...formData } as never).catch(() => null)
      if (res?.code === 0) {
        ElMessage.success(T('OperationSuccess'))
        formVisible.value = false
        getList()
      }
    } finally {
      submitting.value = false
    }
  }

  const changeQueryUser = (val: unknown) => {
    listQuery.collection_id = null
    collectionListQuery.user_id = ownerId(val)
    return getCollectionList()
  }
  const changeUserForUpdate = (val: unknown) => {
    const owner = ownerId(val)
    resetFormOptions()
    formData.user_id = owner
    formData.tags = []
    formData.collection_id = owner === null ? null : 0
    collectionListQueryForUpdate.user_id = owner
    getCollectionListForUpdate()
    return changeCollectionForUpdate(formData.collection_id)
  }
  const changeCollectionForUpdate = (val: unknown) => {
    formData.tags = []
    tagListQuery.user_id = ownerId(formData.user_id)
    tagListQuery.collection_id = collectionId(val)
    return getTagList()
  }

  const fromPeer = (peer: PeerIdentity) => {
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
    presence,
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

interface BatchTagsForm {
  tags: string[]
  row_ids: number[]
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
  const formData = ref<BatchTagsForm>({
    tags: [],
    row_ids: [],
  })
  const submit = async (): Promise<boolean> => {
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
      }).catch(() => false)
      if (!cf) {
        return false
      }
    }
    const res = await batchUpdateTags(formData.value).catch(() => false)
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

import { reactive, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.mjs'
import { create as admin_create, list as admin_list, remove as admin_remove, update as admin_update } from '@/api/address_book'
import { batchUpdateTags, list as my_list, create as my_create, update as my_update, remove as my_remove } from '@/api/my/address_book'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { useRepositories as useCollectionRepositories } from '@/views/address_book/collection'
import { useRepositories as useTagRepositories } from '@/views/tag/index'
import { simpleData } from '@/api/peer'
import { createContactDraft, contactDraftFromPeer } from './contactDraft.mjs'

const apis = {
  admin: { list: admin_list, remove: admin_remove, update: admin_update, create: admin_create },
  my: { list: my_list, remove: my_remove, create: my_create, update: my_update },
}

export function useRepositories (api_type = 'my') {
  const {
    listRes: collectionListRes,
    listQuery: collectionListQuery,
    getList: getCollectionList,
  } = useCollectionRepositories(api_type)
  collectionListQuery.page_size = 9999

  const listRes = reactive({
    list: [], total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'alias', sort_order: 'asc',
    id: null,
    user_id: null,
    username: null,
    hostname: null,
    collection_id: null,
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
  const submitting = ref(false)
  const {
    listRes: collectionListResForUpdate,
    listQuery: collectionListQueryForUpdate,
    getList: getCollectionListForUpdate,
  } = useCollectionRepositories(api_type)
  collectionListQueryForUpdate.page_size = 9999
  const {
    listRes: tagListRes,
    listQuery: tagListQuery,
    getList: getTagList,
  } = useTagRepositories(api_type)
  tagListQuery.page_size = 9999

  const toEdit = (row) => {
    formVisible.value = true
    //将row中的数据赋值给formData
    Object.keys(formData).forEach(key => {
      formData[key] = key === 'hash' || key === 'password' ? '' : row[key]
    })
    collectionListQueryForUpdate.user_id = row.user_id
    tagListQuery.user_id = row.user_id
    tagListQuery.collection_id = row.collection_id
    getCollectionListForUpdate()
    getTagList()

  }
  const toAdd = () => {
    Object.assign(formData, createContactDraft())
    tagListRes.list = []
    if (api_type === 'my') {
      formData.collection_id = 0
      changeCollectionForUpdate(0)
    }
    formVisible.value = true
  }
  const submit = async () => {
    if (submitting.value) return
    if (!formData.id?.trim()) {
      ElMessage.warning(T('ParamRequired', { param: 'ID' }))
      return
    }
    if (api_type === 'admin' && !formData.user_id) {
      ElMessage.warning(T('ParamRequired', { param: T('Owner') }))
      return
    }
    if (formData.collection_id == null) {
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

  const changeQueryUser = async (val) => {
    tagListRes.list = []
    listQuery.collection_id = null
    if (!val) {
      collectionListRes.list = []
    } else {
      collectionListQuery.user_id = val
      getCollectionList()
    }
  }
  const changeUserForUpdate = async (val) => {
    tagListRes.list = []
    formData.tags = []
    formData.collection_id = 0
    if (!val) {
      collectionListResForUpdate.list = []
    } else {
      collectionListQueryForUpdate.user_id = val
      getCollectionListForUpdate()
    }
  }
  const changeCollectionForUpdate = async (val) => {
    tagListRes.list = []
    formData.tags = []
    tagListQuery.user_id = formData.user_id
    tagListQuery.collection_id = val
    getTagList()
  }

  const fromPeer = (peer) => {
    Object.assign(formData, contactDraftFromPeer(peer))
    tagListRes.list = []
    if (api_type === 'my') {
      formData.collection_id = 0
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
    tags: [],
    row_ids: [],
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

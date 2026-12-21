import { reactive, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import {
  tagCreate as admin_create, tagList as admin_list, tagRemove as admin_remove, tagUpdate as admin_update,
  myTagCreate as my_create, myTagList as my_list, myTagRemove as my_remove, myTagUpdate as my_update,
} from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useRoute } from 'vue-router'
import { T } from '@/utils/i18n'
import { useRepositories as useCollectionRepositories } from '@/views/address_book/collection'
import { loadOwnerCollections, changeCollectionOwner } from './ownerCollectionScope.ts'

const apis = {
  admin: { list: admin_list, remove: admin_remove, update: admin_update, create: admin_create },
  my: { list: my_list, remove: my_remove, create: my_create, update: my_update },
}

export function useRepositories (api_type = 'my') {

  //获取query
  const route = useRoute()
  const user_id = route.query?.user_id
  const listRes = reactive({
    list: /** @type {Array<{ name: string, [key: string]: unknown }>} */ ([]), total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'name', sort_order: 'asc',
    user_id: user_id ? parseInt(user_id) : null,
    collection_id: null,
  })

  const flutterColor2rgba = (color) => {
    // color 是十进制的数字,先转成16进制
    let hex = color.toString(16)
    if (hex.length < 8) {
      //前面补0
      hex = '0'.repeat(8 - hex.length) + hex
    }
    //前两位是透明度
    let alpha = hex.slice(0, 2)
    //后六位是颜色
    let rgba = hex.slice(2)
    return `rgba(${parseInt(rgba.slice(0, 2), 16)}, ${parseInt(rgba.slice(2, 4), 16)}, ${parseInt(rgba.slice(4, 6), 16)}, ${parseInt(alpha, 16) / 255})`
  }

  const rgba2flutterColor = (color) => {
    //rgba(133, 33, 33, 0.81)
    let rgba = color.match(/rgba\((\d+),\s*(\d+),\s*(\d+),\s*(\d+(\.\d+)?)\)/)
    let alpha = Math.round(parseFloat(rgba[4]) * 255).toString(16)
    let r = parseInt(rgba[1]).toString(16)
    let g = parseInt(rgba[2]).toString(16)
    let b = parseInt(rgba[3]).toString(16)
    //如果是1位要补位
    if (alpha.length === 1) {
      alpha = '0' + alpha
    }
    if (r.length === 1) {
      r = '0' + r
    }
    if (g.length === 1) {
      g = '0' + g
    }
    if (b.length === 1) {
      b = '0' + b
    }
    return parseInt(alpha + r + g + b, 16)
  }

  const getList = createLatestListLoader(listQuery, listRes, apis[api_type].list, rows => rows.map(item => ({ ...item, color: flutterColor2rgba(item.color) })))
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

  const formVisible = ref(false)
  const formData = reactive({
    id: 0,
    name: '',
    color: 0,
    user_id: null,
    collection_id: null,
  })
  const currentColor = ref('')
  const activeChange = (c) => {
    currentColor.value = c
  }
  const toEdit = (row) => {
    formVisible.value = true
    formData.id = row.id
    formData.name = row.name
    formData.color = row.color
    formData.user_id = row.user_id
    formData.collection_id = row.collection_id
    currentColor.value = row.color
    if (api_type === 'admin') {
      loadOwnerCollections(collectionListQueryForUpdate, getCollectionListForUpdate, row.user_id)
    } else {
      getCollectionListForUpdate()
    }
  }
  const toAdd = () => {
    formVisible.value = true
    formData.id = 0
    formData.name = ''
    formData.color = ''
    formData.user_id = null
    formData.collection_id = null
    currentColor.value = ''
    if (api_type === 'admin') loadOwnerCollections(collectionListQueryForUpdate, getCollectionListForUpdate, null)
  }
  const submit = async () => {
    if (!formData.color) {
      ElMessage.error(T('ParamRequired', { param: T('Color') }))
      return
    }
    const api = formData.id ? apis[api_type].update : apis[api_type].create
    const data = {
      ...formData,
      color: rgba2flutterColor(formData.color),
    }
    const res = await api(data).catch(_ => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      formVisible.value = false
      getList()
    }
  }

  //query form collection
  const {
    listRes: collectionListRes,
    listQuery: collectionListQuery,
    getList: getCollectionList,
  } = useCollectionRepositories(api_type)
  collectionListQuery.page_size = 9999
  const changeUser = val => changeCollectionOwner(listQuery, collectionListQuery, getCollectionList, val, null)
  const initFilterCollections = () => loadOwnerCollections(collectionListQuery, getCollectionList, listQuery.user_id)

  const {
    listRes: collectionListResForUpdate,
    listQuery: collectionListQueryForUpdate,
    getList: getCollectionListForUpdate,
  } = useCollectionRepositories(api_type)
  collectionListQueryForUpdate.page_size = 9999
  //create or update form collection
  const changeUserForUpdate = val => changeCollectionOwner(formData, collectionListQueryForUpdate, getCollectionListForUpdate, val, 0)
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
    activeChange,
    currentColor,

    collectionListRes,
    changeUser,
    initFilterCollections,
    getCollectionList,

    collectionListResForUpdate,
    changeUserForUpdate,
    getCollectionListForUpdate,

  }
}

import { reactive, ref, type Ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import {
  tagCreate as admin_create, tagList as admin_list, tagRemove as admin_remove, tagUpdate as admin_update,
  myTagCreate as my_create, myTagList as my_list, myTagRemove as my_remove, myTagUpdate as my_update,
} from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { useRoute } from 'vue-router'
import { T } from '@/utils/i18n'
import { useRepositories as useCollectionRepositories } from '@/views/address_book/collection'
import { loadOwnerCollections, changeCollectionOwner, type CollectionOwner } from './ownerCollectionScope.ts'

const apis = {
  admin: { list: admin_list, remove: admin_remove, update: admin_update, create: admin_create },
  my: { list: my_list, remove: my_remove, create: my_create, update: my_update },
}

export type TagScope = keyof typeof apis

export interface TagListRow {
  id?: number
  name?: string
  color: string
  user_id?: number
  collection_id?: number
  [key: string]: unknown
}

export interface TagQueryState {
  page: number
  page_size: number
  sort_by: string
  sort_order: string
  user_id: number | null
  collection_id: number | null
  [key: string]: unknown
}

export interface TagFormState {
  id: number
  name: string
  color: string | number
  user_id: number | null
  collection_id: number | null
  [key: string]: unknown
}

export function useRepositories (api_type: TagScope = 'my') {

  //获取query
  const route = useRoute()
  const user_id = route.query?.user_id
  const listRes = reactive({
    list: [] as TagListRow[], total: 0, loading: false, error: false,
  })
  const listQuery = reactive<TagQueryState>({
    page: 1,
    page_size: 10,
    sort_by: 'name', sort_order: 'asc',
    user_id: user_id ? parseInt(String(user_id)) : null,
    collection_id: null,
  })

  const flutterColor2rgba = (color: number): string => {
    // color 是十进制的数字,先转成16进制
    let hex = color.toString(16)
    if (hex.length < 8) {
      //前面补0
      hex = '0'.repeat(8 - hex.length) + hex
    }
    //前两位是透明度
    const alpha = hex.slice(0, 2)
    //后六位是颜色
    const rgba = hex.slice(2)
    return `rgba(${parseInt(rgba.slice(0, 2), 16)}, ${parseInt(rgba.slice(2, 4), 16)}, ${parseInt(rgba.slice(4, 6), 16)}, ${parseInt(alpha, 16) / 255})`
  }

  const rgba2flutterColor = (color: string): number => {
    //rgba(133, 33, 33, 0.81)
    const rgba = color.match(/rgba\((\d+),\s*(\d+),\s*(\d+),\s*(\d+(\.\d+)?)\)/)!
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

  const getList = createLatestListLoader(listQuery, listRes, params => apis[api_type].list(params as never), rows => rows.map(item => ({ ...item, color: flutterColor2rgba(item.color!) })))
  const handlerQuery = () => {
    if (listQuery.page === 1) {
      getList()
    } else {
      listQuery.page = 1
    }
  }

  const del = async (row: { id?: number }) => {
    const cf = await ElMessageBox.confirm(T('Confirm?', { param: T('Delete') }), {
      confirmButtonText: T('Confirm'),
      cancelButtonText: T('Cancel'),
      type: 'warning',
    }).catch(() => false)
    if (!cf) {
      return false
    }

    const res = await apis[api_type].remove({ id: row.id } as never).catch(() => false)
    if (res) {
      ElMessage.success(T('OperationSuccess'))
      getList()
    }
  }

  const formVisible = ref(false)
  const formData = reactive<TagFormState>({
    id: 0,
    name: '',
    color: 0,
    user_id: null,
    collection_id: null,
  })
  const currentColor = ref('')
  const activeChange = (c: string) => {
    currentColor.value = c
  }
  const toEdit = (row: Record<string, unknown>) => {
    formVisible.value = true
    formData.id = row.id as number
    formData.name = row.name as string
    formData.color = row.color as string
    formData.user_id = row.user_id as number | null
    formData.collection_id = row.collection_id as number | null
    currentColor.value = row.color as string
    if (api_type === 'admin') {
      loadOwnerCollections(collectionListQueryForUpdate, getCollectionListForUpdate, row.user_id as number | null)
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
      color: rgba2flutterColor(formData.color as string),
    }
    const res = await api(data as never).catch(() => null)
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
  const changeUser = (val: unknown) => changeCollectionOwner(listQuery, collectionListQuery, getCollectionList, val as CollectionOwner, null)
  const initFilterCollections = () => loadOwnerCollections(collectionListQuery, getCollectionList, listQuery.user_id)

  const {
    listRes: collectionListResForUpdate,
    listQuery: collectionListQueryForUpdate,
    getList: getCollectionListForUpdate,
  } = useCollectionRepositories(api_type)
  collectionListQueryForUpdate.page_size = 9999
  //create or update form collection
  const changeUserForUpdate = (val: unknown) => changeCollectionOwner(formData, collectionListQueryForUpdate, getCollectionListForUpdate, val as CollectionOwner, 0)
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

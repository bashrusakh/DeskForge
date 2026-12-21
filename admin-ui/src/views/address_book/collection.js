import { reactive, ref } from 'vue'
import { createLatestListLoader } from '@/utils/serverSort.ts'
import { addressBookCollectionList as admin_list, addressBookCollectionCreate as admin_create, addressBookCollectionUpdate as admin_update, addressBookCollectionRemove as admin_remove } from '@/api/client'
import { myAddressBookCollectionList as my_list, myAddressBookCollectionCreate as my_create, myAddressBookCollectionUpdate as my_update, myAddressBookCollectionRemove as my_remove } from '@/api/client'
import { ElMessage, ElMessageBox } from 'element-plus'
import { T } from '@/utils/i18n'
import { createCollectionForm } from './collectionForm.ts'

const apis = {
  admin: { list: admin_list, remove: admin_remove, update: admin_update, create: admin_create },
  my: { list: my_list, remove: my_remove, create: my_create, update: my_update },
}

/** @typedef {{ id: number, name: string, [key: string]: unknown }} CollectionListRow */

export function useRepositories (api_type = 'my') {
  const listRes = reactive({
    list: /** @type {CollectionListRow[]} */ ([]), total: 0, loading: false, error: false,
  })
  const listQuery = reactive({
    page: 1,
    page_size: 10,
    sort_by: 'name', sort_order: 'asc',
    name: null,
    user_id: /** @type {number | null} */ (null),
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

  const formVisible = ref(false)
  const formData = reactive(createCollectionForm(api_type))

  const toEdit = (row) => {
    Object.assign(formData, createCollectionForm(api_type, row))
    formVisible.value = true
  }
  const toAdd = () => {
    Object.assign(formData, createCollectionForm(api_type))
    formVisible.value = true
  }
  const submitting = ref(false)
  const submit = async () => {
    if (submitting.value) return
    if (!formData.name?.trim()) {
      ElMessage.warning(T('ParamRequired', { param: T('Name') }))
      return
    }
    submitting.value = true
    try {
      const api = formData.id ? apis[api_type].update : apis[api_type].create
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
  return {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    del,
    formVisible,
    formData,
    submitting,
    toEdit,
    toAdd,
    submit,
  }
}

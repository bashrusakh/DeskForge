<template>

  <el-form class="dialog-form" ref="form" :model="ABFormData" :disabled="submitting" label-width="120px" @submit.prevent="ABSubmit">
    <el-form-item :label="T('Owner')" prop="user_ids" required>
      <el-select v-model="ABFormData.user_ids" filterable multiple @change="changeUser">
        <el-option
            v-for="item in allUsers"
            :key="item.id"
            :label="item.username"
            :value="item.id"
        ></el-option>
      </el-select>
    </el-form-item>
    <el-alert v-if="ABFormData.user_ids.length > 1" type="info" :closable="false" show-icon
              :title="T('ABMultipleOwnersDestination', { count: ABFormData.user_ids.length })"/>
    <el-form-item :label="T('AddressBook')" v-if="ABFormData.user_ids.length<=1" required prop="collection_id">
      <el-select v-model="ABFormData.collection_id" filterable clearable :value-on-clear="null"
                 :loading="collectionListResForUpdate.loading"
                 :disabled="ABFormData.user_ids.length !== 1 || collectionListResForUpdate.loading || collectionListResForUpdate.error"
                 @change="changeCollectionForUpdate">
        <el-option :value="0" :label="T('MyAddressBook')"></el-option>
        <el-option v-for="c in collectionListResForUpdate.list" :key="c.id" :label="c.name" :value="c.id"></el-option>
      </el-select>
      <directory-feedback :state="collectionListResForUpdate" @retry="getCollectionListForUpdate"/>
    </el-form-item>
    <el-form-item label="ID" prop="id" required>
      <el-input v-model="ABFormData.id"></el-input>
    </el-form-item>
    <el-form-item :label="T('Username')" prop="username">
      <el-input v-model="ABFormData.username"></el-input>
    </el-form-item>
    <el-form-item :label="T('Alias')" prop="alias">
      <el-input v-model="ABFormData.alias"></el-input>
    </el-form-item>
    <el-form-item :label="T('Hostname')" prop="hostname">
      <el-input v-model="ABFormData.hostname"></el-input>
    </el-form-item>
    <el-form-item :label="T('Platform')" prop="platform">
      <el-select v-model="ABFormData.platform">
        <el-option
            v-for="item in ABPlatformList"
            :key="item.value"
            :label="item.label"
            :value="item.value"
        ></el-option>
      </el-select>
    </el-form-item>

    <el-form-item :label="T('Tags')" prop="tags" v-if="ABFormData.user_ids.length<=1">
      <el-select v-model="ABFormData.tags" filterable multiple :loading="tagListRes.loading"
                 :disabled="ABFormData.user_ids.length !== 1 || ABFormData.collection_id == null || tagListRes.loading || tagListRes.error">
        <el-option
            v-for="item in tagListRes.list"
            :key="item.name"
            :label="item.name"
            :value="item.name"
        ></el-option>
      </el-select>
      <directory-feedback :state="tagListRes" @retry="getTagList"/>
    </el-form-item>
    <el-form-item>
      <el-button @click="cancel">{{ T('Cancel') }}</el-button>
      <el-button @click="ABSubmit" :loading="submitting" type="primary">{{ T('Submit') }}</el-button>
    </el-form-item>
  </el-form>
</template>
<script setup lang="ts">

  import { T } from '@/utils/i18n'
  import { loadAllUsers } from '@/global'
  import { onMounted, ref } from 'vue'
  import { useRepositories as useABRepositories } from '@/views/address_book'
  import { addressBookBatchCreate as batchCreate } from '@/api/client'
  import { ElMessage } from 'element-plus'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import { collectionId, directoryIssue } from '@/views/address_book/contactDirectoryScope.ts'

  const emits = defineEmits<{ cancel: []; success: []; busy: [value: boolean] }>()
  const submitting = ref(false)
  const props = defineProps<{ peer: Record<string, unknown> }>()
  const { allUsers, getAllUsers } = loadAllUsers()
  onMounted(getAllUsers)
  const {
    platformList: ABPlatformList,
    formData: ABFormData,
    changeUserForUpdate,
    changeCollectionForUpdate,
    collectionListResForUpdate,
    getCollectionListForUpdate,
    tagListRes,
    getTagList,
    fromPeer,
  } = useABRepositories('admin')
  onMounted(() => {
    fromPeer(props.peer)
  })

  const changeUser = (val: number[]) => {
    changeUserForUpdate(val.length === 1 ? val[0] : null)
    if (val.length > 1) ABFormData.collection_id = 0
  }

  const ABSubmit = async () => {
    if (submitting.value) return
    if (ABFormData.user_ids.length === 0) {
      ElMessage.error(T('ParamRequired', { param: T('Owner') }))
      return
    }
    if (!ABFormData.id) {
      ElMessage.error(T('ParamRequired', { param: 'ID' }))
      return
    }
    if (ABFormData.user_ids.length === 1) {
      const issue = directoryIssue(collectionListResForUpdate, tagListRes)
      if (issue) {
        ElMessage.warning(T(issue))
        return
      }
      if (collectionId(ABFormData.collection_id) === null) {
        ElMessage.warning(T('ParamRequired', { param: T('AddressBook') }))
        return
      }
    }
    if (ABFormData.user_ids.length > 1) {
      ABFormData.collection_id = 0
      ABFormData.tags = []
    }
    submitting.value = true
    emits('busy', true)
    try {
      const payload = {
        ...ABFormData,
        user_ids: [...ABFormData.user_ids],
        tags: [...ABFormData.tags],
        user_id: ABFormData.user_id ?? undefined,
        collection_id: ABFormData.collection_id ?? undefined,
      }
      const res = await batchCreate(payload).catch(() => null)
      if (res?.code === 0) {
        const { created, skipped, failed } = (res.data || {}) as { created?: number; skipped?: number; failed?: number }
        if (![created, skipped, failed].every(Number.isInteger)) {
          ElMessage.warning(T('ABBatchUnknownResult'))
          return
        }
        ElMessage[failed ? 'warning' : 'success'](T('ABBatchResult', { created, skipped, failed }))
        if (!failed) emits('success')
      }
    } finally {
      submitting.value = false
      emits('busy', false)
    }
  }
  const cancel = () => {
    if (!submitting.value) emits('cancel')
  }

</script>

<style scoped lang="scss">

</style>

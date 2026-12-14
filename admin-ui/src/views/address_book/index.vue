<template>
  <div class="access-page">
    <page-header
        :title="T('AddressBook')"
        :subtitle="T('ContactsHelp')"
    >
      <template #actions>
        <el-button type="primary" @click="toAdd">{{ T('Create') }}</el-button>
      </template>
    </page-header>
    <page-section class="list-query" :title="T('Filters')">
      <el-form inline label-width="120px">
        <el-form-item :label="T('Owner')">
          <el-select v-model="listQuery.user_id" filterable clearable :value-on-clear="null" @change="changeQueryUser">
            <el-option
                v-for="item in allUsers"
                :key="item.id"
                :label="item.username"
                :value="item.id"
            ></el-option>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('Name')">
          <el-select v-model="listQuery.collection_id" filterable clearable :value-on-clear="null" :loading="collectionListRes.loading">
            <el-option :value="0" :label="T('MyAddressBook')"></el-option>
            <el-option v-if="listQuery.collection_id > 0 && !collectionListRes.list.some(c => c.id === listQuery.collection_id)"
                       :value="listQuery.collection_id" :label="'#' + listQuery.collection_id"/>
            <el-option v-for="c in collectionListRes.list" :key="c.id" :label="c.name" :value="c.id"></el-option>
          </el-select>
          <directory-feedback :state="collectionListRes" @retry="getCollectionList"/>
        </el-form-item>
        <el-form-item :label="T('Id')">
          <el-input v-model="listQuery.id" clearable></el-input>
        </el-form-item>
        <el-form-item :label="T('Username')">
          <el-input v-model="listQuery.username" clearable></el-input>
        </el-form-item>
        <el-form-item :label="T('Hostname')">
          <el-input v-model="listQuery.hostname" clearable></el-input>
        </el-form-item>
        <el-form-item>
          <el-button @click="handlerQuery">{{ T('Filter') }}</el-button>
        </el-form-item>
      </el-form>
    </page-section>
    <page-section class="list-body" :title="T('AddressBook')" :subtitle="T('RecordCount', { count: listRes.total })">
      <actions-toolbar :selected="selectedRows">
        <template #default="{ disabled, selected }">
          <el-button type="danger" :disabled="disabled" @click="bulkDel">
            {{ T('DeleteSelected') }} ({{ selected.length }})
          </el-button>
        </template>
      </actions-toolbar>
      <div v-if="listRes.error" role="alert">
        {{ T('FailedToLoad') }}
        <el-button text @click="getList">{{ T('Refresh') }}</el-button>
      </div>
      <data-table
          v-show="!listRes.error"
          @sort-change="changeSort"
          :default-sort="{ prop: 'alias', order: 'ascending' }"
          :data="listRes.list"
          :loading="listRes.loading"
          selectable
          row-key="row_id"
          :columns="[
            { prop: 'id', label: 'ID', align: 'center', width: 200, slot: 'id' },
            { label: T('Owner'), align: 'center', width: 200, slot: 'owner' },
            { label: T('AddressBook'), align: 'left', width: 150, slot: 'collection' },
            { prop: 'username', label: T('Username'), align: 'left', width: 150 },
            { prop: 'hostname', label: T('Hostname'), align: 'left', width: 150 },
            { prop: 'tags', label: T('Tags'), align: 'left' },
            { prop: 'alias', label: T('Alias'), align: 'left', width: 150 },
            { prop: 'peer.version', label: T('Version'), align: 'left', width: 100 },
            { label: T('Actions'), align: 'left', width: 170, fixed: appStore.setting.isMobile ? false : 'right', slot: 'rowActions' }
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
        <template #id="{ row }">
          <div class="device-id-cell">
            <PlatformIcons :name="platformList.find(p=>p.label===row.platform)?.icon" style="width: 20px;height: 20px;display: inline-block" color="var(--basicBlack)"/>
            <copyable-text :text="row.id" />
          </div>
        </template>
        <template #owner="{ row }">
          <span v-if="row.user_id"> <el-tag>{{ allUsers?.find(u => u.id === row.user_id)?.username }}</el-tag> </span>
        </template>
        <template #collection="{ row }">
          <span v-if="row.collection_id === 0">{{ T('MyAddressBook') }}</span>
          <span v-else>{{ row.collection?.name }}</span>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'connectByClient', label: T('RowConnect'), run: () => connectByClient(row.id) },
            { id: 'toWebClientLink', label: T('RowWebClient'), run: () => toWebClientLink(row), visible: Number(appStore.setting.appConfig.web_client) === 1 },
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) }
          ]" />
        </template>
      </data-table>
    </page-section>
    <page-section class="list-page">
      <el-pagination background
                     layout="prev, pager, next, sizes, jumper"
                     :page-sizes="[10,20,50,100]"
                     v-model:page-size="listQuery.page_size"
                     v-model:current-page="listQuery.page"
                     :total="listRes.total">
      </el-pagination>
    </page-section>
    <app-dialog
        v-model="formVisible"
        :loading="submitting"
        :title="!formData.row_id ? T('Create') : T('Update')"
        width="800"
        @confirm="submit"
    >
      <el-form class="dialog-form" ref="form" :model="formData" label-width="120px" :disabled="submitting" @submit.prevent="submit">
        <el-form-item :label="T('Owner')" prop="user_id" required>
          <el-select v-model="formData.user_id" filterable @change="changeUserForUpdate">
            <el-option
                v-for="item in allUsers"
                :key="item.id"
                :label="item.username"
                :value="item.id"
            ></el-option>
          </el-select>
        </el-form-item>
        <el-form-item :label="T('Name')">
          <el-select v-model="formData.collection_id" filterable clearable :value-on-clear="null"
                     :loading="collectionListResForUpdate.loading"
                     :disabled="collectionListResForUpdate.loading || collectionListResForUpdate.error || !formData.user_id"
                     @change="changeCollectionForUpdate">
            <el-option :value="0" :label="T('MyAddressBook')"></el-option>
            <el-option v-if="formData.collection_id > 0 && !collectionListResForUpdate.list.some(c => c.id === formData.collection_id)"
                       :value="formData.collection_id" :label="'#' + formData.collection_id"/>
            <el-option v-for="c in collectionListResForUpdate.list" :key="c.id" :label="c.name" :value="c.id"></el-option>
          </el-select>
          <directory-feedback :state="collectionListResForUpdate" @retry="getCollectionListForUpdate"/>
        </el-form-item>
        <el-form-item label="ID" prop="id" required>
          <el-input v-model="formData.id"></el-input>
        </el-form-item>
        <el-form-item :label="T('Username')" prop="username">
          <el-input v-model="formData.username"></el-input>
        </el-form-item>
        <el-form-item :label="T('Alias')" prop="alias">
          <el-input v-model="formData.alias"></el-input>
        </el-form-item>
        <details class="credential-options">
          <summary>{{ T('AddressBookAdvancedCredentials') }}</summary>
          <el-form-item :label="T('AddressBookPasswordHash')" prop="hash">
            <el-input v-model="formData.hash" type="password" show-password autocomplete="new-password" />
            <p class="field-help">{{ T('AddressBookHashHelp') }}</p>
          </el-form-item>
        </details>
        <el-form-item :label="T('Hostname')" prop="hostname">
          <el-input v-model="formData.hostname"></el-input>
        </el-form-item>
        <el-form-item :label="T('Platform')" prop="platform">
          <el-select v-model="formData.platform">
            <el-option
                v-for="item in platformList"
                :key="item.value"
                :label="item.label"
                :value="item.value"
            ></el-option>
          </el-select>
        </el-form-item>

        <el-form-item :label="T('Tags')" prop="tags">
          <el-select v-model="formData.tags" filterable multiple :loading="tagListRes.loading"
                     :disabled="tagListRes.loading || tagListRes.error || formData.collection_id == null || !formData.user_id">
            <el-option
                v-for="item in tagListRes.list"
                :key="item.name"
                :label="item.name"
                :value="item.name"
            ></el-option>
          </el-select>
          <directory-feedback :state="tagListRes" @retry="getTagList"/>
        </el-form-item>
      </el-form>
    </app-dialog>
  </div>
</template>

<script setup>
  import { onActivated, onMounted, ref, watch } from 'vue'
  import { useRepositories } from '@/views/address_book/index'
  import { ownerId } from './contactDirectoryScope.mjs'
  import { toWebClientLink } from '@/utils/webclient'
  import { T } from '@/utils/i18n'
  import { useRoute } from 'vue-router'
  import { connectByClient } from '@/utils/peer'
  import { useAppStore } from '@/store/app'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { remove as apiRemove } from '@/api/address_book'
  import PlatformIcons from '@/components/icons/platform.vue'
  import { loadAllUsers } from '@/global'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import CopyableText from '@/components/ui/CopyableText.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn } from '@/utils/serverSort.mjs'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'

  const appStore = useAppStore()
  const route = useRoute()
  const { allUsers, getAllUsers } = loadAllUsers()

  const {
    listRes,
    listQuery,
    getList,
    handlerQuery,
    collectionListRes,
    getCollectionList,

    del,
    formVisible,
    platformList,
    formData,
    submitting,
    toEdit,
    toAdd,
    submit,
    changeUserForUpdate,
    changeCollectionForUpdate,
    collectionListResForUpdate,
    getCollectionListForUpdate,
    tagListRes,
    getTagList,

    changeQueryUser,
  } = useRepositories('admin')

  const applyRouteOwner = value => {
    listQuery.user_id = ownerId(value)
    return changeQueryUser(listQuery.user_id)
  }
  applyRouteOwner(route.query?.user_id)
  watch(() => route.query?.user_id, value => {
    if (route.name !== 'UserAddressBook') return
    applyRouteOwner(value)
    handlerQuery()
  })

  const selectedRows = ref([])

  const { bulkRemove: bulkDel } = useBulkRemove({
    removeApi: apiRemove,
    getList,
    label: T('AddressBook'),
    selectionRef: selectedRows,
    getRemovePayload: (r) => ({ row_id: r.row_id }),
  })

  onMounted(getAllUsers)
  const sortFields = ["alias","id","hostname"]
  const changeSort = event => applyServerSort(listQuery, event, sortFields, handlerQuery, 'alias')

  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)


</script>

<style scoped lang="scss">
.credential-options { margin-bottom: 16px; }
.credential-options summary { cursor: pointer; margin-bottom: 12px; }
.field-help { width: 100%; color: var(--color-muted); font-size: 13px; }
.list-query .el-select {
  --el-select-width: 160px;
}

.access-page {
  :deep(.list-page .el-card__body) {
    display: flex;
    justify-content: flex-end;
  }
}

.device-id-cell {
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 8px;
}

.colors {
  display: flex;
  justify-content: center;
  align-items: center;

  .colorbox {
    width: 50px;
    height: 30px;
    display: flex;
    justify-content: center;
    align-items: center;

    .dot {
      width: 10px;
      height: 10px;
      display: block;
      border-radius: 50%;
    }
  }

}

</style>

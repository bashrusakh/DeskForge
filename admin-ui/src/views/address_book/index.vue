<template>
  <div class="access-page">
    <page-header
        :title="T('Contacts')"
        :subtitle="T('ContactsHelp')"
    >
      <template #actions>
        <el-button type="primary" @click="toAdd">{{ T('Create') }}</el-button>
      </template>
    </page-header>
    <page-section>
      <filter-bar :fields="filterFields" :filters="listQuery" @filter="handlerQuery">
        <template #field-collection_id>
          <directory-feedback :state="collectionListRes" @retry="getCollectionList"/>
        </template>
      </filter-bar>
      <actions-toolbar :selected="selectedRows" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled }">
          <el-button type="danger" :disabled="disabled" @click="bulkDel">
            {{ T('DeleteSelected') }}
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
          table-id="contacts.admin"
          selectable
          row-key="row_id"
          :columns="[
            { prop: 'alias', label: T('Alias'), type: 'text', slot: 'alias' },
            { label: T('Status'), type: 'status', slot: 'status' },
            { prop: 'id', label: T('Id'), type: 'text', slot: 'id', minWidth: 170 },
            { label: T('Owner'), type: 'tag', slot: 'owner' },
            { label: T('AddressBook'), type: 'text', slot: 'collection' },
            { prop: 'username', label: T('Username'), type: 'text' },
            { prop: 'hostname', label: T('Hostname'), type: 'text' },
            { prop: 'tags', label: T('Tags'), type: 'tag' },
            { prop: 'peer.version', label: T('Version'), type: 'text' },
          ].map(column => sortableColumn(column, sortFields))"
          @selection-change="selectedRows = $event"
      >
        <template #id="{ row }">
          <div class="data-table__cell-inline">
            <PlatformIcons :name="platformIcon(row.platform)" style="width: 20px;height: 20px;display: inline-block" color="var(--basicBlack)"/>
            <copyable-text :text="row.id" />
          </div>
        </template>
        <template #alias="{ row }">
          <div class="data-table__cell-inline">
            <cell-text :text="row.alias || '—'" />
            <row-actions :actions="[
              { id: 'connectByClient', label: T('RowConnect'), context: row.alias || row.id, icon: Connection, disabled: row.deleted, run: () => connectByClient(row.id) },
              { id: 'toWebClientLink', label: T('RowWebClient'), disabled: row.deleted, run: () => toWebClientLink(row), visible: Number(appStore.setting.appConfig.web_client) === 1 },
              { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) }
            ]" />
          </div>
        </template>
        <template #status="{ row }">
          <el-tag v-if="row.deleted" type="warning">{{ T('AddressBookDeviceDeleted') }}</el-tag>
          <peer-presence v-else :status="presence(row)"/>
        </template>
        <template #owner="{ row }">
          <div class="data-table__cell-inline">
            <el-tag v-if="row.user_id">
              <cell-text :text="allUsers?.find(u => u.id === row.user_id)?.username || '—'" />
            </el-tag>
            <span v-else class="data-table__cell-meta">—</span>
          </div>
        </template>
        <template #collection="{ row }">
          <cell-text :text="row.collection_id === 0 ? T('MyAddressBook') : (row.collection?.name || '—')" />
        </template>
      </data-table>
      <template #footer>
        <span class="list-footer__count">{{ T('RecordCount', { count: listRes.total }) }}</span>
        <el-pagination background
                       layout="prev, pager, next, sizes, jumper"
                       :page-sizes="[10,20,50,100]"
                       v-model:page-size="listQuery.page_size"
                       v-model:current-page="listQuery.page"
                       :total="listRes.total">
        </el-pagination>
      </template>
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
            <el-option v-if="(formData.collection_id ?? 0) > 0 && !collectionListResForUpdate.list.some(c => c.id === formData.collection_id)"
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
        <contact-credentials v-if="formData.collection_id != null"
                             :draft="formData" :scope-changed="credentialScopeChanged"/>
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

<script setup lang="ts">
  import { computed, onActivated, onMounted, ref, watch } from 'vue'
  import { useRepositories } from '@/views/address_book/index'
  import { ownerId } from './contactDirectoryScope.ts'
  import { toWebClientLink } from '@/utils/webclient'
  import { T } from '@/utils/i18n'
  import { Connection } from '@element-plus/icons-vue'
  import { useRoute } from 'vue-router'
  import { connectByClient } from '@/utils/peer'
  import { useAppStore } from '@/store/app'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import { addressBookRemove as apiRemove } from '@/api/client'
  import PlatformIcons from '@/components/icons/platform.vue'
  import { loadAllUsers } from '@/global'
  import PageHeader from '@/components/ui/PageHeader.vue'
  import PageSection from '@/components/ui/PageSection.vue'
  import FilterBar from '@/components/ui/FilterBar.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import CopyableText from '@/components/ui/CopyableText.vue'
  import CellText from '@/components/ui/CellText.vue'
  import PeerPresence from '@/components/ui/PeerPresence.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import { applyServerSort, sortableColumn, type SortEvent } from '@/utils/serverSort.ts'
  import AppDialog from '@/components/ui/AppDialog.vue'
  import DirectoryFeedback from '@/components/ui/DirectoryFeedback.vue'
  import ContactCredentials from '@/views/address_book/components/ContactCredentials.vue'

  const appStore = useAppStore()
  const route = useRoute()
  const { allUsers, getAllUsers } = loadAllUsers()

  const {
    listRes,
    listQuery,
    getList,
    presence,
    handlerQuery,
    collectionListRes,
    getCollectionList,

    del,
    formVisible,
    platformList,
    formData,
    credentialScopeChanged,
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

  const applyRouteOwner = (value: unknown) => {
    listQuery.user_id = ownerId(value)
    return changeQueryUser(listQuery.user_id)
  }
  applyRouteOwner(route.query?.user_id)
  watch(() => route.query?.user_id, value => {
    if (route.name !== 'UserAddressBook') return
    applyRouteOwner(value)
    handlerQuery()
  })

  const selectedRows = ref<Record<string, unknown>[]>([])
  const platformIcons = ['windows', 'linux', 'mac', 'android'] as const
  type PlatformIconName = typeof platformIcons[number] | ''
  const platformIcon = (platform: string): PlatformIconName => {
    const icon = platformList.find(p => p.label === platform)?.icon
    return platformIcons.find(name => name === icon) || ''
  }
  const filterFields = computed(() => [
    {
      key: 'user_id',
      label: T('Owner'),
      component: 'el-select',
      props: {
        filterable: true,
        valueOnClear: null,
        onChange: changeQueryUser,
      },
      options: allUsers.value.map(item => ({ value: item.id, label: item.username })),
    },
    {
      key: 'collection_id',
      label: T('AddressBook'),
      component: 'el-select',
      props: {
        filterable: true,
        valueOnClear: null,
        loading: collectionListRes.loading,
      },
      get options() {
        const options = [{ value: 0, label: T('MyAddressBook') }]
        const selectedCollectionId = listQuery.collection_id
        if (selectedCollectionId !== null && selectedCollectionId > 0 && !collectionListRes.list.some(c => c.id === selectedCollectionId)) {
          options.push({ value: selectedCollectionId, label: '#' + selectedCollectionId })
        }
        for (const c of collectionListRes.list) {
          options.push({ value: c.id, label: c.name })
        }
        return options
      },
    },
    { key: 'username', label: T('Username'), component: 'el-input' },
    { key: 'id', label: T('Id'), component: 'el-input', advanced: true },
    { key: 'hostname', label: T('Hostname'), component: 'el-input', advanced: true },
  ])

  const { bulkRemove: bulkDel } = useBulkRemove({
    removeApi: apiRemove,
    getList,
    label: T('AddressBook'),
    onAfterRemove: undefined,
    selectionRef: selectedRows,
    getRemovePayload: (r: { row_id: number }) => ({ row_id: r.row_id }),
    warningMessage: undefined,
  })

  onMounted(getAllUsers)
  const sortFields = ["alias","id","hostname"]
  const changeSort = (event: SortEvent | null | undefined) => applyServerSort(listQuery, event, sortFields, handlerQuery, 'alias')

  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)


</script>

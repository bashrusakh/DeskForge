<template>
  <div class="share-rules-page">
    <page-section :title="T('ShareRules')" :subtitle="props.collection.name || T('Name')">
      <template #actions>
        <el-button @click="getList">{{ T('Refresh') }}</el-button>
        <el-button type="primary" @click="toAdd">{{ T('Create') }}</el-button>
      </template>
      <actions-toolbar :selected="selectedRows" :busy="listRes.loading || listRes.error">
        <template #default="{ disabled }">
          <el-button type="danger" :disabled="disabled || listRes.loading || listRes.error" @click="bulkDel">
            {{ T('DeleteSelected') }}
          </el-button>
        </template>
      </actions-toolbar>
      <data-table
          :table-id="props.is_my ? 'address-book.rules.personal' : 'address-book.rules.admin'"
          :data="listRes.list"
          :loading="listRes.loading"
          :error="listRes.error"
          @retry="getList"
          selectable
          row-key="id"
          :columns="[
            { label: T('RuleRecipient'), type: 'text', slot: 'shareTo' },
            { label: T('RuleRecipientType'), type: 'text', slot: 'type' },
            { label: T('RulePermission'), type: 'text', slot: 'rule' },
            { prop: 'created_at', label: T('CreatedAt'), type: 'date' },
            { label: T('Actions'), type: 'actions', slot: 'rowActions' }
          ]"
          @selection-change="selectedRows = $event"
      >
        <template #rule="{ row }">
          <cell-text :text="rules.find(r => r.value === row.rule)?.label || '—'" />
        </template>
        <template #type="{ row }">
          <el-tag effect="plain">
            <cell-text :text="types.find(t => t.value === row.type)?.label || '—'" />
          </el-tag>
        </template>
        <template #shareTo="{ row }">
          <cell-text v-if="row.type === TYPE_U" :text="users.find(u => u.id === row.to_id)?.username || '#' + row.to_id" />
          <cell-text v-else-if="row.type === TYPE_G" :text="groups.find(g => g.id === row.to_id)?.name || '#' + row.to_id" />
          <span v-else class="data-table__cell-meta">—</span>
        </template>
        <template #rowActions="{ row }">
          <row-actions :actions="[
            { id: 'toEdit', label: T('Edit'), run: () => toEdit(row) }
          ]" />
        </template>
      </data-table>
      <template #footer>
        <span class="list-footer__count">{{ (listRes.loading && !listRes.refreshing) || listRes.error ? '—' : T('RecordCount', { count: listRes.total }) }}</span>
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
        :title="T(formData.id ? 'RuleEditAccess' : 'RuleGrantAccess')"
        :confirm-text="T(formData.id ? 'Save' : 'RuleGrantAccess')"
        :loading="submitting"
        width="560"
        @confirm="submit"
    >
      <el-form class="dialog-form" :model="formData" label-position="top" :disabled="submitting">
        <el-form-item :label="T('AddressBook')">
          {{ props.collection.name }}
        </el-form-item>
        <el-form-item :label="T('RuleRecipientType')" required>
          <el-radio-group v-model="formData.type" @change="resetRecipient">
            <el-radio v-for="item in types" :key="item.value" :value="item.value">{{ item.label }}</el-radio>
          </el-radio-group>
        </el-form-item>
        <div v-if="recipientsError" role="alert">
          {{ T('FailedToLoad') }}
          <el-button text @click="getGroupUsers">{{ T('Refresh') }}</el-button>
        </div>
        <el-form-item v-if="formData.type === TYPE_G" :label="T('Group')" required>
          <el-select v-model="formData.g_id" filterable :loading="recipientsLoading" :disabled="recipientsLoading || recipientsError">
            <el-option v-for="item in groups" :key="item.id" :label="item.name" :value="item.id" />
          </el-select>
        </el-form-item>
        <el-form-item v-else :label="T('User')" required>
          <el-select v-model="formData.u_id" filterable :loading="recipientsLoading" :disabled="recipientsLoading || recipientsError">
            <el-option v-for="item in users.filter(u => u.id !== formData.user_id)" :key="item.id"
                       :label="item.username" :value="item.id" />
          </el-select>
        </el-form-item>
        <el-form-item :label="T('RulePermission')" required>
          <el-radio-group v-model="formData.rule">
            <el-radio v-for="item in rules" :key="item.value" :value="item.value">{{ item.label }}</el-radio>
          </el-radio-group>
        </el-form-item>
      </el-form>
    </app-dialog>
  </div>
</template>

<script setup lang="ts">

  import { T } from '@/utils/i18n'
  import { useRepositories } from '@/views/address_book/rule'
  import { onActivated, onMounted, ref, watch } from 'vue'
  import { useBulkRemove } from '@/composables/useBulkRemove'
  import PageSection from '@/components/ui/PageSection.vue'
  import ActionsToolbar from '@/components/ui/ActionsToolbar.vue'
  import DataTable from '@/components/ui/DataTable.vue'
  import CellText from '@/components/ui/CellText.vue'
  import RowActions from '@/components/ui/RowActions.vue'
  import AppDialog from '@/components/ui/AppDialog.vue'

  const props = defineProps({
    collection: {
      type: Object,
      required: true,
    },
    is_my: {
      type: Number,
      default: 0,
    },
  })
  const {
    listRes: ruleListRes,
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
    removeApi,
    rules,
    types,
    groups,
    users,
    getGroupUsers,
    TYPE_G,
    TYPE_U,
    changeGId,
  } = useRepositories(props.is_my ? 'my' : 'admin')

  // The latest-list loader sets `refreshing` dynamically; the JS repository's inferred type omits it.
  const listRes: typeof ruleListRes & { refreshing?: boolean } = ruleListRes

  const resetRecipient = (): void => {
    formData.g_id = null
    formData.u_id = null
  }

  formData.collection_id = props.collection.id
  formData.user_id = props.collection.user_id
  listQuery.collection_id = props.collection.id

  onMounted(getGroupUsers)
  onMounted(getList)
  onActivated(getList)

  watch(() => listQuery.page, getList)

  watch(() => listQuery.page_size, handlerQuery)

  const selectedRows = ref<Record<string, unknown>[]>([])

  const { bulkRemove: bulkDel } = useBulkRemove({
    removeApi,
    getList,
    label: T('Rule'),
    onAfterRemove: undefined,
    selectionRef: selectedRows,
    getRemovePayload: undefined,
    warningMessage: undefined,
  })

</script>

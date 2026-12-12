<template>
  <div class="form-card">
    <div v-if="isEditing && !ready">
      <el-button @click="cancel">{{ T('Cancel') }}</el-button>
      <el-button :loading="detailLoading" @click="getDetail(route.params.id)">{{ T('Refresh') }}</el-button>
    </div>
    <el-form v-else ref="root" label-width="120px" :model="form" :rules="rules" :disabled="submitting">
      <el-form-item :label="T('Username')" prop="username">
        <el-input v-model="form.username"></el-input>
      </el-form-item>
      <el-form-item :label="T('Email')" prop="email">
        <el-input v-model="form.email"></el-input>
      </el-form-item>
      <el-form-item :label="T('Nickname')" prop="nickname">
        <el-input v-model="form.nickname"></el-input>
      </el-form-item>
      <template v-if="!isEditing">
        <el-form-item :label="T('Password')" prop="password" v-if="!form.withoutLocalPassword">
          <el-input v-model="form.password" type="password" show-password autocomplete="new-password" />
        </el-form-item>
        <el-form-item :label="T('ConfirmPassword')" prop="confirmPassword" v-if="!form.withoutLocalPassword">
          <el-input v-model="form.confirmPassword" type="password" show-password autocomplete="new-password" />
        </el-form-item>
        <el-form-item>
          <div>
            <el-checkbox v-model="form.withoutLocalPassword" @change="clearLocalPassword">{{ T('AccountWithoutLocalPassword') }}</el-checkbox>
            <p class="password-help">{{ T('AccountWithoutLocalPasswordHelp') }}</p>
          </div>
        </el-form-item>
      </template>
      <el-form-item :label="T('Group')" prop="group_id">
        <el-select v-model="form.group_id">
          <el-option
              v-for="item in groupsList"
              :key="item.id"
              :label="item.name"
              :value="item.id"
          ></el-option>
        </el-select>
      </el-form-item>
      <el-form-item :label="T('IsAdmin')" prop="is_admin">
        <el-switch v-model="form.is_admin" :disabled="!canManageAccess"
                   :active-value="true"
                   :inactive-value="false"
        ></el-switch>
      </el-form-item>
      <el-form-item :label="T('Status')" prop="status">
        <el-switch v-model="form.status" :disabled="!canManageAccess"
                   :active-value="ENABLE_STATUS"
                   :inactive-value="DISABLE_STATUS"
        ></el-switch>
      </el-form-item>
      <el-form-item v-if="!canManageAccess && isEditing">
        <span>{{ T('AccountSelfProtection') }}</span>
      </el-form-item>
      <el-form-item :label="T('Remark')" prop="remark">
          <el-input v-model="form.remark"></el-input>
      </el-form-item>
      <el-form-item>
        <el-button @click="cancel">{{ T('Cancel') }}</el-button>
        <el-button @click="submit" type="primary" :loading="submitting">{{ T('Submit') }}</el-button>
      </el-form-item>
    </el-form>
  </div>
</template>

<script setup>
  import { useRoute } from 'vue-router'
  import { computed } from 'vue'
  import { useUserStore } from '@/store/user'
  import { canManageAccount } from './composables/accountActions.mjs'
  import { useGetDetail, useSubmit } from '@/views/user/composables/edit'
  import { ENABLE_STATUS, DISABLE_STATUS } from '@/utils/common_options'
  import { T } from '@/utils/i18n'

  const route = useRoute()
  const { form, item, getDetail, groupsList, ready, detailLoading } = useGetDetail(route.params.id)
  const userStore = useUserStore()
  const isEditing = Number(route.params.id) > 0
  const canManageAccess = computed(() => !isEditing || canManageAccount(item.value, userStore.id))

  const clearLocalPassword = () => {
    form.value.password = ''
    form.value.confirmPassword = ''
  }

  const { root, rules, validate, submit, submitting, cancel } = useSubmit(form, route.params.id, ready)

</script>

<style lang="scss" scoped>
.password-help {
  margin: 0;
  color: var(--color-muted);
  font-size: 12px;
  line-height: 1.5;
}
</style>

<template>
  <app-drawer
      :model-value="modelValue"
      :title="T('OrgDeviceDetailTitle')"
      :loading="loading"
      :show-confirm="false"
      :cancel-text="T('Close')"
      @update:model-value="$emit('update:modelValue', $event)"
  >
    <div class="org-device-detail" :aria-busy="loading">
      <div v-if="loading" class="org-device-detail__state" role="status" aria-live="polite">
        <loading-state :title="T('OrgDeviceLoading')" />
      </div>

      <div v-else-if="notFound" class="org-device-detail__state" role="alert">
        <el-alert
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T('OrgDeviceNotFound')"
        />
      </div>

      <div v-else-if="errorKey" class="org-device-detail__state">
        <el-alert
            type="error"
            :closable="false"
            show-icon
            role="alert"
            :title="T('OrgDeviceDetailLoadFailed')"
            :description="T(errorKey)"
        />
        <el-button @click="loadDetail">{{ T('Retry') }}</el-button>
      </div>

      <template v-else-if="detail">
        <dl class="org-device-detail__list">
          <div class="org-device-detail__row">
            <dt>{{ T('Id') }}</dt>
            <dd>
              <copyable-text v-if="detail.id" :text="detail.id" />
              <span v-else>—</span>
            </dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('Status') }}</dt>
            <dd>
              <peer-presence :status="presence" />
              <span class="org-device-detail__meta">{{ presenceSnapshotText }}</span>
            </dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('Hostname') }}</dt>
            <dd><cell-text :text="detail.hostname || '—'" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('Alias') }}</dt>
            <dd><cell-text :text="detail.alias || '—'" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('Username') }}</dt>
            <dd><cell-text :text="detail.username || '—'" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('Uuid') }}</dt>
            <dd>
              <copyable-text v-if="detail.uuid" :text="detail.uuid" />
              <span v-else>—</span>
            </dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('LastOnlineIp') }}</dt>
            <dd><cell-text :text="detail.last_online_ip || '—'" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('DeviceRegistrationState') }}</dt>
            <dd>
              <el-tag :type="matchStateTagType">{{ matchStateLabel }}</el-tag>
              <span v-if="detail.quarantine_reason" class="org-device-detail__meta">
                {{ detail.quarantine_reason }}
              </span>
            </dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('DeviceStatus') }}</dt>
            <dd>
              <disclosure-tooltip :content="hbbsStatusHint" :label="hbbsStatusLabel" placement="top">
                <el-tag :type="peerHbbsStatusTagType(hbbsStatus)">
                  {{ hbbsStatusLabel }}
                </el-tag>
              </disclosure-tooltip>
            </dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('Owner') }}</dt>
            <dd><cell-text :text="ownerLabel" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('DeviceGroup') }}</dt>
            <dd><cell-text :text="groupLabel" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('PeerAssignState') }}</dt>
            <dd>
              <el-tag :type="assignmentStateTagType">
                {{ T(assignmentStateKey) }}
              </el-tag>
            </dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('LastOnlineTime') }}</dt>
            <dd><cell-text :text="instantText(detail.last_online_time)" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('DeviceHbbsSeen') }}</dt>
            <dd><cell-text :text="instantText(detail.last_hbbs_seen)" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('DeviceInventoryUpdated') }}</dt>
            <dd><cell-text :text="instantText(detail.last_sysinfo_at)" /></dd>
          </div>
          <div v-if="detail.note" class="org-device-detail__row">
            <dt>{{ T('Note') }}</dt>
            <dd><cell-text :text="detail.note" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('CreatedAt') }}</dt>
            <dd><cell-text :text="dateText(detail.created_at)" /></dd>
          </div>
          <div class="org-device-detail__row">
            <dt>{{ T('UpdatedAt') }}</dt>
            <dd><cell-text :text="dateText(detail.updated_at)" /></dd>
          </div>
        </dl>
      </template>
    </div>
  </app-drawer>
</template>

<script setup lang="ts">
  import { computed, onBeforeUnmount, ref, watch } from 'vue'
  import { T } from '@/utils/i18n'
  import { useOrgStore } from '@/store/org'
  import { orgPeerDetail } from '@/api/client'
  import type { OrgPeer } from '@/types/api'
  import { useDisplayTime } from '@/composables/useDisplayTime'
  import { peerInstant, peerPresenceValue } from '@/utils/peerPresence'
  import {
    peerAssignmentStateKey,
    peerAssignmentStateTagType,
    peerGroupLabel,
    peerHbbsStatus,
    peerHbbsStatusKey,
    peerHbbsStatusTagType,
    peerOwnerLabel,
  } from '@/views/peer/peerManagement'
  import { ORG_ERROR_FALLBACK, orgErrorKey } from '../orgErrors'
  import {
    isOrgDeviceNotFoundError,
    orgDeviceMatchStateKey,
    orgDeviceMatchStateTagType,
    orgDeviceStatusHint,
    type OrgDeviceDirectoryGroup,
    type OrgDeviceDirectoryUser,
  } from '../orgDevices'
  import AppDrawer from '@/components/ui/AppDrawer.vue'
  import CellText from '@/components/ui/CellText.vue'
  import CopyableText from '@/components/ui/CopyableText.vue'
  import DisclosureTooltip from '@/components/ui/DisclosureTooltip.vue'
  import LoadingState from '@/components/ui/LoadingState.vue'
  import PeerPresence from '@/components/ui/PeerPresence.vue'

  const props = defineProps<{
    modelValue: boolean
    rowId?: number | null
    users?: readonly (OrgDeviceDirectoryUser & { id: number })[]
    groups?: readonly (OrgDeviceDirectoryGroup & { id: number })[]
  }>()

  defineEmits<{
    'update:modelValue': [value: boolean]
  }>()

  const orgStore = useOrgStore()
  const display = useDisplayTime()

  const detail = ref<OrgPeer | null>(null)
  const loading = ref(false)
  const notFound = ref(false)
  const errorKey = ref('')
  let generation = 0
  let alive = true

  const presence = computed(() => peerPresenceValue(detail.value?.presence))
  const matchStateLabel = computed(() => T(orgDeviceMatchStateKey(detail.value?.match_state)))
  const matchStateTagType = computed(() => orgDeviceMatchStateTagType(detail.value?.match_state))
  const hbbsStatus = computed(() => peerHbbsStatus(detail.value ?? undefined))
  const hbbsStatusLabel = computed(() => T(peerHbbsStatusKey(hbbsStatus.value)))
  const hbbsStatusHint = computed(() => {
    const row = detail.value
    if (!row) return ''
    const confirmedAt = peerInstant(row.hbbs_status_at, {
      locale: display.locale.value,
      timeZone: display.timeZone.value,
      withTimeZone: true,
    })
    return orgDeviceStatusHint(row, confirmedAt, (key, params) => T(key, params))
  })
  const ownerLabel = computed(() => peerOwnerLabel(detail.value?.user_id, props.users ?? []) || '—')
  const groupLabel = computed(() => peerGroupLabel(detail.value?.group_id, props.groups ?? []) || '—')
  const assignmentStateKey = computed(() => peerAssignmentStateKey(detail.value?.assignment_state))
  const assignmentStateTagType = computed(() => peerAssignmentStateTagType(detail.value?.assignment_state))
  const presenceSnapshotText = computed(() => {
    const snapshot = peerInstant(detail.value?.presence_snapshot_at, {
      locale: display.locale.value,
      timeZone: display.timeZone.value,
      withTimeZone: true,
    })
    return snapshot ? T('DeviceSnapshotAt', { time: snapshot }) : T('DashboardPresenceSnapshotUnavailable')
  })

  const instantText = (value: unknown): string => {
    if (typeof value !== 'number') return '—'
    return peerInstant(value, {
      locale: display.locale.value,
      timeZone: display.timeZone.value,
    }) || '—'
  }
  const dateText = (value: unknown): string => display.formatDateTime(value, { fallback: '—' })
  const reset = (): void => {
    detail.value = null
    loading.value = false
    notFound.value = false
    errorKey.value = ''
  }

  const loadDetail = async (): Promise<void> => {
    const id = props.rowId
    if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) {
      generation += 1
      reset()
      notFound.value = true
      return
    }
    const current = ++generation
    loading.value = true
    notFound.value = false
    errorKey.value = ''
    detail.value = null
    try {
      const res = await orgPeerDetail(id, { skipErrorMessage: true, skipAuthRedirect: true })
      if (!alive || current !== generation) return
      const device = res?.data
      if (!device || device.row_id !== id) {
        errorKey.value = ORG_ERROR_FALLBACK
        return
      }
      detail.value = device
    } catch (error) {
      if (!alive || current !== generation) return
      if (isOrgDeviceNotFoundError(error)) {
        notFound.value = true
        return
      }
      errorKey.value = orgErrorKey(error, orgStore.license)
    } finally {
      if (alive && current === generation) loading.value = false
    }
  }

  onBeforeUnmount(() => {
    alive = false
    generation += 1
  })

  watch(
    () => [props.modelValue, props.rowId] as const,
    ([visible, id]) => {
      if (!visible) {
        generation += 1
        reset()
        return
      }
      if (typeof id !== 'number' || !Number.isSafeInteger(id) || id <= 0) {
        generation += 1
        reset()
        notFound.value = true
        return
      }
      void loadDetail()
    },
    { immediate: true },
  )
</script>

<style scoped lang="scss">
.org-device-detail {
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
  min-width: 0;
}

.org-device-detail__state {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-3);
  min-width: 0;
}

.org-device-detail__list {
  display: flex;
  flex-direction: column;
  gap: 0;
  margin: 0;
  min-width: 0;
}

.org-device-detail__row {
  display: grid;
  grid-template-columns: minmax(120px, 34%) minmax(0, 1fr);
  gap: var(--space-3);
  padding: var(--space-3) 0;
  border-bottom: 1px solid var(--color-border);
  min-width: 0;
}

.org-device-detail__row:last-child {
  border-bottom: 0;
}

.org-device-detail__row dt {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

.org-device-detail__row dd {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
  margin: 0;
  color: var(--color-text);
  line-height: var(--line-height-body);
  overflow-wrap: anywhere;
}

.org-device-detail__meta {
  color: var(--color-muted);
  font-size: var(--font-size-secondary);
  line-height: var(--line-height-secondary);
  overflow-wrap: anywhere;
}

@media (max-width: 560px) {
  .org-device-detail__row {
    grid-template-columns: minmax(0, 1fr);
    gap: var(--space-1);
  }
}
</style>

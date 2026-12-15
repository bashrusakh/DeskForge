<script setup lang="ts">
// Remote permission badges: an icon appears only after the peer has sent a
// permission event for that channel, so the initial defaults stay invisible.
// Clipboard copy failures are surfaced here because this is the only chrome
// that owns clipboard state; the core has no outbound clipboard path.
import { computed, watch } from 'vue'
import { ElMessage } from 'element-plus/es/components/message/index'
import { DocumentCopy, Headset, Key } from '@element-plus/icons-vue'
import { useSessionStore, type PermissionKey } from '../store/session'
import { shouldNotifyClipboardFailure } from '../session/clipboard-notice'
import { useI18n } from '../i18n'

const store = useSessionStore()
const { t } = useI18n()

const badges = computed(() =>
  (
    [
      { key: 'keyboard', label: t('Keyboard'), icon: Key },
      { key: 'clipboard', label: t('Clipboard'), icon: DocumentCopy },
      { key: 'audio', label: t('Audio'), icon: Headset },
    ] as { key: PermissionKey; label: string; icon: unknown }[]
  )
    .filter((badge) => store.permissionsSeen[badge.key])
    .map((badge) => {
      const allowed = store.permissions[badge.key]
      return { ...badge, allowed, state: allowed ? t('Allowed') : t('Blocked') }
    })
)

let lastNoticeAt = 0
watch(
  () => store.clipboardFailures,
  (count, previous) => {
    if (!count) {
      // beginConnect() resets the counter: re-arm the notice for the next
      // session.
      lastNoticeAt = 0
      return
    }
    const now = Date.now()
    if (!shouldNotifyClipboardFailure(count, previous ?? 0, now, lastNoticeAt)) return
    lastNoticeAt = now
    ElMessage.warning(
      store.permissions.clipboard ? t('ClipboardCopyFailed') : t('ClipboardPermissionOff')
    )
  }
)
</script>

<template>
  <div v-if="badges.length" class="permissions" :aria-label="t('RemotePermissions')">
    <el-tooltip :teleported="false"
      v-for="badge in badges"
      :key="badge.key"
      :content="`${badge.label}: ${badge.state}`"
      placement="bottom"
    >
      <span
        class="permissions__badge"
        :class="{ 'permissions__badge--off': !badge.allowed }"
        role="img"
        :aria-label="`${badge.label}: ${badge.state}`"
      >
        <component :is="badge.icon" class="permissions__icon" />
      </span>
    </el-tooltip>
  </div>
</template>

<style scoped>
.permissions {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.permissions__badge {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border-radius: 6px;
  color: var(--color-text);
  background: rgb(255 255 255 / 12%);
}

.permissions__badge--off {
  color: var(--el-color-danger, #f56c6c);
  opacity: 0.55;
}

.permissions__icon {
  width: 15px;
  height: 15px;
}
</style>

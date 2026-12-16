<script setup lang="ts">
import { sessionRevision } from '@/lib/authSession'
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'
import { toast } from 'vue-sonner'

import ModemNotificationsDeleteDialog from '@/components/modem/notifications/ModemNotificationsDeleteDialog.vue'
import ModemNotificationsHeader from '@/components/modem/notifications/ModemNotificationsHeader.vue'
import ModemNotificationsList from '@/components/modem/notifications/ModemNotificationsList.vue'
import { useModemNotifications, type NotificationItem } from '@/composables/useModemNotifications'

const route = useRoute()
const { t } = useI18n()

const modemId = computed(() => (route.params.id ?? 'unknown') as string)

const { items, count, isLoading, resendNotification, deleteNotification } =
  useModemNotifications(modemId)

const deleteOpen = ref(false)
const deleteLoading = ref(false)
const deleteTarget = shallowRef<NotificationItem | null>(null)
const resendSequence = ref<string | null>(null)

const deleteTargetLabel = computed(() => deleteTarget.value?.iccid ?? '')

const openDeleteDialog = (item: NotificationItem) => {
  deleteTarget.value = item
  deleteOpen.value = true
}

const closeDeleteDialog = () => {
  deleteOpen.value = false
  deleteTarget.value = null
}

let visit = 0
watch(
  [modemId, sessionRevision],
  () => {
    visit++
    closeDeleteDialog()
    deleteLoading.value = false
    resendSequence.value = null
  },
  { flush: 'sync' },
)

const confirmDelete = async () => {
  const target = deleteTarget.value
  if (!target || deleteLoading.value) return
  deleteLoading.value = true
  try {
    await deleteNotification(target)
  } catch (err) {
    console.error('[ModemNotificationsView] Failed to delete notification:', err)
  } finally {
    if (deleteTarget.value === target) {
      deleteLoading.value = false
      closeDeleteDialog()
    }
  }
}

const handleResend = async (item: NotificationItem) => {
  if (resendSequence.value) return
  const owner = visit
  resendSequence.value = item.key
  try {
    if (!(await resendNotification(item))) return
    toast.success(t('modemDetail.notifications.resendSuccess'))
  } catch (err) {
    console.error('[ModemNotificationsView] Failed to resend notification:', err)
  } finally {
    if (owner === visit && resendSequence.value === item.key) resendSequence.value = null
  }
}
</script>

<template>
  <div class="space-y-6">
    <ModemNotificationsHeader
      :count="count"
      :is-loading="isLoading"
      :modem-id="modemId"
    />

    <ModemNotificationsList
      :items="items"
      :is-loading="isLoading"
      :resending-sequence="resendSequence"
      @resend="handleResend"
      @delete="openDeleteDialog"
    />
  </div>

  <ModemNotificationsDeleteDialog
    v-model:open="deleteOpen"
    :target-label="deleteTargetLabel"
    :is-deleting="deleteLoading"
    @confirm="confirmDelete"
  />
</template>

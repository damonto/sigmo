import { computed, ref, watch, type ComputedRef } from 'vue'
import { useI18n } from 'vue-i18n'

import { sessionRevision } from '@/lib/authSession'
import { useNotificationApi } from '@/apis/notification'
import type { NotificationGroupResponse } from '@/types/notification'

export type NotificationItem = {
  readonly modemId: string
  readonly key: string
  readonly seId: string
  seLabel: string
  seEid?: string
  readonly sequenceNumber: string
  iccid: string
  smdp: string
  operationLabel: string
}

export const useModemNotifications = (modemId: ComputedRef<string>) => {
  const { t } = useI18n()
  const notificationApi = useNotificationApi()

  const notificationGroups = ref<NotificationGroupResponse[]>([])
  const isLoading = ref(false)

  const count = computed(() =>
    notificationGroups.value.reduce((total, group) => total + group.notifications.length, 0),
  )

  const items = computed<NotificationItem[]>(() =>
    notificationGroups.value.flatMap((group) =>
      group.notifications.map((notification) => {
        const operation = notification.operation.trim()
        return {
          modemId: modemId.value,
          key: `${modemId.value}:${notification.seId || group.id}:${notification.sequenceNumber}`,
          seId: notification.seId || group.id,
          seLabel: notification.seLabel || group.label,
          seEid: notification.seEid || group.eid,
          sequenceNumber: notification.sequenceNumber,
          iccid: notification.iccid,
          smdp: notification.smdp,
          operationLabel: operation
            ? operation.toLowerCase()
            : t('modemDetail.notifications.operationUnknown'),
        }
      }),
    ),
  )

  let visit: AbortController | undefined
  let readId = 0
  const fetchNotifications = async () => {
    const signal = visit?.signal
    if (!signal || signal.aborted) return
    const current = ++readId
    isLoading.value = true
    try {
      const data = await notificationApi.getNotifications(modemId.value, signal)
      if (!signal.aborted && current === readId) notificationGroups.value = data?.ses ?? []
    } catch {
      // Keep the last successful list for this visit when a refresh fails.
    } finally {
      if (!signal.aborted && current === readId) isLoading.value = false
    }
  }
  watch(
    [modemId, sessionRevision],
    ([id], _, cleanup) => {
      notificationGroups.value = []
      isLoading.value = false
      if (!id || id === 'unknown') return
      const controller = new AbortController()
      visit = controller
      cleanup(() => controller.abort())
      void fetchNotifications()
    },
    { immediate: true, flush: 'sync' },
  )

  const perform = async (item: NotificationItem, action: 'resend' | 'delete') => {
    const signal = visit?.signal
    if (
      !signal ||
      signal.aborted ||
      isLoading.value ||
      item.modemId !== modemId.value ||
      !item.sequenceNumber.trim() ||
      !items.value.includes(item)
    )
      return false
    const send =
      action === 'resend' ? notificationApi.resendNotification : notificationApi.deleteNotification
    await send(item.modemId, item.seId, item.sequenceNumber)
    if (signal.aborted) return false
    if (action === 'delete') await fetchNotifications()
    return !signal.aborted
  }

  return {
    notificationGroups,
    items,
    count,
    isLoading,
    fetchNotifications,
    resendNotification: (item: NotificationItem) => perform(item, 'resend'),
    deleteNotification: (item: NotificationItem) => perform(item, 'delete'),
  }
}

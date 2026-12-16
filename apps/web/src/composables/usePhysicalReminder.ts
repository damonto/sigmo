import { computed, ref, watch, type ComputedRef, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'

import { useReminderApi } from '@/apis/reminder'
import { sessionRevision } from '@/lib/authSession'
import type { Modem } from '@/types/modem'
import type { Reminder, ReminderPayload } from '@/types/reminder'

/** Owns reminder dialogs and requests for one physical SIM visit. */
export function usePhysicalReminder(
  modemId: ComputedRef<string>,
  modem: Readonly<Ref<Modem | null>>,
  simIdentity: ComputedRef<string>,
  setPhysicalReminder: (iccid: string, reminder?: Reminder) => void,
  showSuccess: (message: string) => void,
) {
  const reminderApi = useReminderApi()
  const { t } = useI18n()
  const physicalReminderOpen = ref(false)
  const pending = ref<'save' | 'clear'>()
  let visit = 0
  watch(
    [modemId, simIdentity, sessionRevision],
    (_, __, cleanup) => {
      physicalReminderOpen.value = false
      pending.value = undefined
      cleanup(() => {
        visit++
      })
    },
    { immediate: true, flush: 'sync' },
  )

  async function updatePhysicalReminder(payload?: ReminderPayload) {
    const id = modemId.value
    const iccid = modem.value?.sim.identifier
    if (!iccid || modem.value?.id !== id || pending.value || !physicalReminderOpen.value) return
    const owner = visit
    pending.value = payload ? 'save' : 'clear'
    try {
      let reminder: Reminder | undefined
      if (payload) reminder = await reminderApi.savePhysicalReminder(id, iccid, payload)
      else await reminderApi.deletePhysicalReminder(id, iccid)
      if (owner !== visit || modem.value?.id !== id || modem.value.sim.identifier !== iccid) return
      setPhysicalReminder(iccid, reminder)
      physicalReminderOpen.value = false
      showSuccess(t(payload ? 'modemDetail.reminder.saved' : 'modemDetail.reminder.cleared'))
    } catch (err) {
      console.error('[ModemDetailView] Failed to update physical SIM reminder:', err)
    } finally {
      if (owner === visit) pending.value = undefined
    }
  }

  return {
    physicalReminderOpen,
    physicalReminderSaving: computed(() => pending.value === 'save'),
    physicalReminderDeleting: computed(() => pending.value === 'clear'),
    updatePhysicalReminder,
  }
}

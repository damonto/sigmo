import { ref, watch, type ComputedRef } from 'vue'
import { useUssdApi } from '@/apis/ussd'
import { sessionRevision } from '@/lib/authSession'
import type { UssdAction } from '@/types/ussd'

/** Ends the local USSD dialog on a device switch and ignores late replies. */
export function useUssdDialog(modemId: ComputedRef<string>) {
  const ussdApi = useUssdApi()
  let visit = 0
  const ussdDialogOpen = ref(false)
  const ussdDraft = ref('')
  const ussdReply = ref('')
  const ussdAction = ref<UssdAction>('initialize')
  const isSendingUssd = ref(false)
  const openUssdDialog = (code: string) => {
    ussdDraft.value = code
    ussdReply.value = ''
    ussdAction.value = 'initialize'
    ussdDialogOpen.value = true
  }

  const sendUssd = async () => {
    const targetId = modemId.value
    const code = ussdDraft.value.trim()
    if (!targetId || targetId === 'unknown' || !code || isSendingUssd.value) return
    const owner = visit
    isSendingUssd.value = true
    try {
      const data = await ussdApi.executeUssd(targetId, ussdAction.value, code)
      if (owner !== visit) return
      ussdReply.value = data?.reply ?? ''
      ussdDraft.value = ''
      ussdAction.value = 'reply'
    } catch {
      // The global API handler already surfaced the error; keep this dialog state intact.
    } finally {
      if (owner === visit) isSendingUssd.value = false
    }
  }

  const reset = () => {
    visit++
    isSendingUssd.value = false
    ussdDraft.value = ''
    ussdReply.value = ''
    ussdAction.value = 'initialize'
  }

  const closeUssd = () => {
    ussdDialogOpen.value = false
  }
  watch([modemId, sessionRevision], closeUssd, { flush: 'sync' })
  watch(
    ussdDialogOpen,
    (open) => {
      if (!open) reset()
    },
    { flush: 'sync' },
  )

  return {
    ussdDialogOpen,
    ussdDraft,
    ussdReply,
    isSendingUssd,
    openUssdDialog,
    sendUssd,
    closeUssd,
  }
}

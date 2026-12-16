import { computed, ref, watch, type ComputedRef, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'

import { sessionRevision } from '@/lib/authSession'
import { useModemApi } from '@/apis/modem'
import { formatPhoneDisplay, formatPhoneInput, phoneNumberChars } from '@/lib/phoneNumberInput'
import type { Modem } from '@/types/modem'

type Options = {
  modemId: ComputedRef<string>
  modem: Ref<Modem | null>
  refreshModem: (id: string) => Promise<void>
  onSuccess?: (message: string) => void
}

export const useModemMsisdn = ({ modemId, modem, refreshModem, onSuccess }: Options) => {
  const { t } = useI18n()
  const modemApi = useModemApi()

  const msisdnText = ref('')
  const isMsisdnUpdating = ref(false)

  const phoneCountry = computed(() => modem.value?.sim?.regionCode ?? '')
  const msisdnInput = computed({
    get: () => msisdnText.value,
    set: (value: string) => {
      msisdnText.value = formatPhoneInput(value, phoneCountry.value)
    },
  })
  const msisdnValue = computed(() => phoneNumberChars(msisdnText.value))
  const isMsisdnValid = computed(() => /^\+?\d{1,15}$/.test(msisdnValue.value))
  const resetMsisdnInput = () => {
    const value = modem.value
    msisdnText.value = value?.number ? formatPhoneDisplay(value.number) : ''
  }

  let visit = 0
  watch(
    [modemId, sessionRevision, () => modem.value?.sim?.identifier],
    (_, __, cleanup) => {
      isMsisdnUpdating.value = false
      cleanup(() => {
        visit++
      })
    },
    { immediate: true, flush: 'sync' },
  )

  watch(modem, () => resetMsisdnInput(), { immediate: true })

  const handleMsisdnUpdate = async () => {
    const targetId = modemId.value
    const current = visit
    if (!targetId || modem.value?.id !== targetId) return false
    if (!isMsisdnValid.value || isMsisdnUpdating.value) return false
    isMsisdnUpdating.value = true
    try {
      await modemApi.updateMsisdn(targetId, msisdnValue.value)
      if (current !== visit) return false
      await refreshModem(targetId)
      if (current !== visit) return false
      onSuccess?.(t('modemDetail.settings.msisdnSuccess'))
      return true
    } catch (err) {
      console.error('[useModemMsisdn] Failed to update MSISDN:', err)
      return false
    } finally {
      if (current === visit) isMsisdnUpdating.value = false
    }
  }

  return {
    msisdnInput,
    isMsisdnUpdating,
    isMsisdnValid,
    resetMsisdnInput,
    handleMsisdnUpdate,
  }
}

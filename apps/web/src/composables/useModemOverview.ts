import { computed, type ComputedRef } from 'vue'
import { useI18n } from 'vue-i18n'

import { useModemResource } from '@/composables/useModemResource'

export const useModemOverview = (modemId: ComputedRef<string>) => {
  const { t } = useI18n()
  const { modem, isLoading: isModemLoading, invalidate } = useModemResource(modemId, true)
  const fetchModem = async (id: string) => {
    if (id === modemId.value) await invalidate()
  }

  const currentOperatorLabel = computed(() => {
    if (modem.value?.airplaneMode) return t('modemDetail.settings.networkAirplaneModeStatus')
    const unknown = t('modemDetail.settings.networkUnknown')
    const name = modem.value?.registeredOperator?.name?.trim() ?? ''
    const code = modem.value?.registeredOperator?.code?.trim() ?? ''
    if (name && code) return `${name} (${code})`
    if (name || code) return name || code
    const simName = modem.value?.sim?.operatorName?.trim() ?? ''
    const simCode = modem.value?.sim?.operatorIdentifier?.trim() ?? ''
    if (simName && simCode) return `${simName} (${simCode})`
    return simName || simCode || unknown
  })

  const currentRegistrationState = computed(() => {
    if (modem.value?.airplaneMode) return t('modemDetail.settings.networkAirplaneModeStatus')
    const value = modem.value?.registrationState?.trim()
    return value && value.length > 0 ? value : t('modemDetail.settings.networkUnknown')
  })

  const currentAccessTechnology = computed(() => {
    if (modem.value?.airplaneMode) return t('modemDetail.settings.networkAirplaneModeStatus')
    const value = modem.value?.accessTechnology?.trim()
    return value && value.length > 0 ? value : t('modemDetail.settings.networkUnknown')
  })

  return {
    modem,
    isModemLoading,
    currentOperatorLabel,
    currentRegistrationState,
    currentAccessTechnology,
    fetchModem,
  }
}

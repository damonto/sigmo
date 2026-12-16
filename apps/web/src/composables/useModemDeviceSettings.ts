import { computed, ref, watch, type ComputedRef } from 'vue'
import { useI18n } from 'vue-i18n'

import { useModemApi } from '@/apis/modem'
import { sessionRevision } from '@/lib/authSession'
import type { ModemSettings } from '@/types/modem'

interface Options {
  modemId: ComputedRef<string>
  onSuccess?: (message: string) => void
}

/** Keeps the draft, its baseline and the follow-up read within one device visit. */
export const useModemDeviceSettings = ({ modemId, onSuccess }: Options) => {
  const { t } = useI18n()
  const modemApi = useModemApi()
  const settingsAlias = ref('')
  const settingsMss = ref('')
  const isSettingsLoading = ref(false)
  const isSettingsUpdating = ref(false)
  const baseline = ref<ModemSettings>()
  const isDirty = computed(
    () =>
      !!baseline.value &&
      (settingsAlias.value !== baseline.value.alias ||
        String(settingsMss.value) !== String(baseline.value.mss)),
  )
  const mssValue = computed(() => Number(settingsMss.value))
  const isMssValid = computed(
    () =>
      !!baseline.value &&
      Number.isInteger(mssValue.value) &&
      mssValue.value >= 64 &&
      mssValue.value <= 254,
  )
  let visit: AbortController | undefined

  function applySettings(settings?: ModemSettings) {
    baseline.value = settings
    settingsAlias.value = settings?.alias ?? ''
    settingsMss.value = settings ? String(settings.mss) : ''
  }

  const fetchSettings = async (id: string, signal: AbortSignal) => {
    isSettingsLoading.value = true
    try {
      const data = await modemApi.getSettings(id, signal)
      if (!signal.aborted && data) applySettings(data)
    } catch {
      // Keep a confirmed write on refresh failure. Initial failures offer a retry.
    } finally {
      if (!signal.aborted) isSettingsLoading.value = false
    }
  }

  watch(
    [modemId, sessionRevision],
    ([id], _, cleanup) => {
      applySettings()
      isSettingsUpdating.value = false
      isSettingsLoading.value = false
      if (!id || id === 'unknown') return
      const controller = new AbortController()
      visit = controller
      cleanup(() => controller.abort())
      void fetchSettings(id, controller.signal)
    },
    { immediate: true, flush: 'sync' },
  )

  const settingsUnavailable = computed(() => !baseline.value && !isSettingsLoading.value)

  function retrySettings() {
    const signal = visit?.signal
    if (!signal || signal.aborted || !settingsUnavailable.value) return
    return fetchSettings(modemId.value, signal)
  }

  const handleSettingsUpdate = async () => {
    const signal = visit?.signal
    if (
      !signal ||
      signal.aborted ||
      !isMssValid.value ||
      isSettingsLoading.value ||
      isSettingsUpdating.value
    )
      return
    const id = modemId.value
    const payload = { alias: settingsAlias.value.trim(), mss: mssValue.value }
    isSettingsUpdating.value = true
    try {
      await modemApi.updateSettings(id, payload)
      if (signal.aborted) return
      applySettings(payload)
      await fetchSettings(id, signal)
      if (!signal.aborted) onSuccess?.(t('modemDetail.settings.deviceSuccess'))
    } catch {
      // Retain the edited draft on a rejected write.
    } finally {
      if (!signal.aborted) isSettingsUpdating.value = false
    }
  }

  return {
    settingsUnavailable,
    retrySettings,
    settingsAlias,
    settingsMss,
    isSettingsLoading,
    isSettingsUpdating,
    isDirty,
    isMssValid,
    handleSettingsUpdate,
  }
}

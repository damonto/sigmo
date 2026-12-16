import { onUnmounted, ref, watch, type ComputedRef } from 'vue'
import { useI18n } from 'vue-i18n'

import { useVoLTEApi } from '@/apis/volte'
import type { ConnectionProgress } from '@/types/connectionProgress'
import type { UpdateVoLTESettingsRequest, VoLTEDataPath, VoLTEQMIDataPath } from '@/types/volte'

type Options = {
  modemId: ComputedRef<string>
  simId?: ComputedRef<string | undefined>
  enabled: ComputedRef<boolean>
  onSuccess?: (message: string) => void
  onError?: (message: string) => void
}

const pollIntervalMs = 5000

export const useModemVoLTE = ({ modemId, simId, enabled, onSuccess, onError }: Options) => {
  const { t } = useI18n()
  const api = useVoLTEApi()

  const volteEnabled = ref(false)
  const volteConnected = ref(false)
  const volteState = ref('')
  const volteProgress = ref<ConnectionProgress>()
  const volteDurationSeconds = ref(0)
  const volteModemRegistered = ref(false)
  const volteDataPath = ref<VoLTEDataPath>('qmap')
  const isVoLTELoading = ref(false)
  const isVoLTEUpdating = ref(false)
  let settingsEpoch = 0
  let fetchingEpoch: number | undefined
  const pollTimer = ref<number>()
  const durationTimer = ref<number>()

  const stopTimers = () => {
    if (pollTimer.value !== undefined) window.clearInterval(pollTimer.value)
    if (durationTimer.value !== undefined) window.clearInterval(durationTimer.value)
    pollTimer.value = undefined
    durationTimer.value = undefined
  }

  const reset = () => {
    stopTimers()
    volteEnabled.value = false
    volteConnected.value = false
    volteState.value = ''
    volteProgress.value = undefined
    isVoLTELoading.value = false
    volteDurationSeconds.value = 0
    volteModemRegistered.value = false
    volteDataPath.value = 'qmap'
  }

  const fetchSettings = async (id: string, silent = false) => {
    const epoch = settingsEpoch
    if (!enabled.value || fetchingEpoch === epoch) return
    fetchingEpoch = epoch
    if (!silent) isVoLTELoading.value = true
    try {
      const data = await api.settings(id)
      if (!enabled.value || modemId.value !== id || epoch !== settingsEpoch) return
      const settings = data
      volteEnabled.value = settings?.enabled ?? false
      volteConnected.value = settings?.connected ?? false
      volteState.value = settings?.state ?? ''
      volteProgress.value = settings?.progress
      volteDurationSeconds.value = settings?.durationSeconds ?? 0
      volteModemRegistered.value = settings?.modemRegistered ?? false
      volteDataPath.value = settings?.dataPath ?? 'qmap'
    } catch (err) {
      console.error('[useModemVoLTE] Failed to load settings:', err)
      if (!silent && epoch === settingsEpoch) onError?.(t('modemDetail.settings.volteLoadFailed'))
    } finally {
      if (fetchingEpoch === epoch) fetchingEpoch = undefined
      if (!silent && epoch === settingsEpoch) isVoLTELoading.value = false
    }
  }

  const updateVoLTE = async (nextEnabled: boolean) => {
    const id = modemId.value
    if (!enabled.value || !id || isVoLTEUpdating.value) return
    isVoLTEUpdating.value = true
    try {
      const payload: UpdateVoLTESettingsRequest = {
        enabled: nextEnabled,
      }
      if (volteDataPath.value !== 'mbim') {
        payload.dataPath = volteDataPath.value
      }
      await api.updateSettings(id, payload)
      await fetchSettings(id)
      onSuccess?.(
        t(
          nextEnabled
            ? 'modemDetail.settings.volteEnabledSuccess'
            : 'modemDetail.settings.volteDisabledSuccess',
        ),
      )
    } catch (err) {
      console.error('[useModemVoLTE] Failed to update settings:', err)
      onError?.(t('modemDetail.settings.volteUpdateFailed'))
    } finally {
      isVoLTEUpdating.value = false
    }
  }

  const updateDataPath = async (dataPath: VoLTEQMIDataPath) => {
    const id = modemId.value
    if (!enabled.value || !id || volteEnabled.value || isVoLTEUpdating.value) return
    isVoLTEUpdating.value = true
    try {
      await api.updateSettings(id, {
        enabled: false,
        dataPath,
      })
      await fetchSettings(id)
      onSuccess?.(t('modemDetail.settings.volteDataPathSuccess'))
    } catch (err) {
      console.error('[useModemVoLTE] Failed to update data path:', err)
      onError?.(t('modemDetail.settings.volteUpdateFailed'))
    } finally {
      isVoLTEUpdating.value = false
    }
  }

  watch(
    [modemId, enabled, () => simId?.value],
    async ([id, canUseVoLTE]) => {
      const epoch = ++settingsEpoch
      reset()
      if (!id || !canUseVoLTE) {
        return
      }
      await fetchSettings(id)
      if (!enabled.value || modemId.value !== id || epoch !== settingsEpoch) return
      pollTimer.value = window.setInterval(() => {
        if (document.visibilityState === 'visible' && !isVoLTEUpdating.value)
          void fetchSettings(id, true)
      }, pollIntervalMs)
    },
    { immediate: true },
  )

  watch(
    volteConnected,
    (connected) => {
      if (durationTimer.value !== undefined) window.clearInterval(durationTimer.value)
      durationTimer.value = undefined
      if (!connected) return
      durationTimer.value = window.setInterval(() => {
        volteDurationSeconds.value += 1
      }, 1000)
    },
    { immediate: true },
  )

  onUnmounted(() => {
    settingsEpoch += 1
    stopTimers()
  })

  return {
    volteEnabled,
    volteConnected,
    volteState,
    volteProgress,
    volteDurationSeconds,
    volteModemRegistered,
    volteDataPath,
    isVoLTELoading,
    isVoLTEUpdating,
    updateVoLTE,
    updateDataPath,
  }
}

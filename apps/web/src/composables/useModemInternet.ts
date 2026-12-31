import { computed, onScopeDispose, ref, watch, type ComputedRef } from 'vue'
import { useI18n } from 'vue-i18n'

import { sessionRevision } from '@/lib/authSession'
import { useInternetApi } from '@/apis/internet'
import { useModemPublicIP } from '@/composables/useModemPublicIP'
import { splitCustomDNS } from '@/types/internet'
import type {
  InternetAPNProfile,
  InternetConnectionPreferencesPayload,
  InternetConnectionResponse,
} from '@/types/internet'

type Options = {
  modemId: ComputedRef<string>
  simId?: ComputedRef<string | undefined>
  enabled?: ComputedRef<boolean>
  onSuccess?: (message: string) => void
  onError?: (message: string) => void
}

type FetchConnectionOptions = {
  silent?: boolean
}

const pollIntervalMs = 5000
function apnProfile(source?: InternetAPNProfile | null): InternetAPNProfile {
  return {
    ipType: source?.ipType || 'ipv4v6',
    apnAuth: source?.apnAuth === 'default' ? '' : source?.apnAuth || '',
    apnUsername: source?.apnUsername ?? '',
    apnPassword: source?.apnPassword ?? '',
  }
}

function secondaryProfile(connection: InternetConnectionResponse | null) {
  if (connection?.secondaryProfile) return apnProfile(connection.secondaryProfile)
  if (connection?.dualDialEnabled) return apnProfile(connection)
}

function sameProfile(a?: InternetAPNProfile, b?: InternetAPNProfile) {
  return (
    a?.ipType === b?.ipType &&
    a?.apnAuth === b?.apnAuth &&
    a?.apnUsername === b?.apnUsername &&
    a?.apnPassword === b?.apnPassword
  )
}

function submittedProfile(profile: InternetAPNProfile): InternetAPNProfile {
  return { ...profile, apnUsername: profile.apnUsername.trim() }
}

export const useModemInternet = ({ modemId, simId, enabled, onSuccess, onError }: Options) => {
  const { t } = useI18n()
  const internetApi = useInternetApi()
  const isInternetEnabled = computed(() => enabled?.value ?? true)

  const internetConnection = ref<InternetConnectionResponse | null>(null)
  const dualDialEnabled = ref(false)
  const internetSecondaryAPN = ref('')
  const internetAPN = ref('')
  const internetPrimaryProfile = ref(apnProfile())
  const internetSecondaryProfile = ref<InternetAPNProfile>()
  const internetDualDial = computed({
    get: () => dualDialEnabled.value,
    set(enabled: boolean) {
      if (enabled && !internetSecondaryProfile.value) {
        internetSecondaryAPN.value ||= internetAPN.value
        internetSecondaryProfile.value = { ...internetPrimaryProfile.value }
      }
      dualDialEnabled.value = enabled
    },
  })
  const customDNSDraft = ref<string | null>(null)
  const internetCustomDNS = computed({
    get: () => customDNSDraft.value ?? internetConnection.value?.customDNS?.join(', ') ?? '',
    set: (value: string) => (customDNSDraft.value = value),
  })
  const internetDefaultRoute = ref(false)
  const internetProxyEnabled = ref(false)
  const internetAlwaysOn = ref(false)
  const isInternetLoading = ref(false)
  const isInternetConnecting = ref(false)
  const isInternetDisconnecting = ref(false)
  const isInternetPreferencesUpdating = ref(false)
  const preferenceRequestEpoch = ref(0)
  const pollTimer = ref<number>()
  let connectionRead = 0

  const isInternetConnected = computed(() => internetConnection.value?.status === 'connected')
  const canConnectInternet = computed(() => {
    return (
      !isInternetConnected.value &&
      !isInternetConnecting.value &&
      (!internetDualDial.value || internetSecondaryAPN.value.trim() !== '')
    )
  })

  const isDirty = computed(() => {
    const saved = internetConnection.value
    return (
      internetDualDial.value !== (saved?.dualDialEnabled ?? false) ||
      internetSecondaryAPN.value !== (saved?.secondaryAPN ?? '') ||
      internetAPN.value !== (saved?.apn ?? '') ||
      !sameProfile(internetPrimaryProfile.value, apnProfile(saved)) ||
      !sameProfile(internetSecondaryProfile.value, secondaryProfile(saved)) ||
      internetCustomDNS.value !== (saved?.customDNS?.join(', ') ?? '') ||
      internetDefaultRoute.value !== (saved?.defaultRoute ?? false) ||
      internetProxyEnabled.value !== (saved?.proxyEnabled ?? false) ||
      internetAlwaysOn.value !== (saved?.alwaysOn ?? false)
    )
  })

  const advancePreferenceRequestEpoch = () => {
    preferenceRequestEpoch.value += 1
    return preferenceRequestEpoch.value
  }

  const stopPolling = () => {
    if (pollTimer.value === undefined) return
    window.clearInterval(pollTimer.value)
    pollTimer.value = undefined
  }

  const startPolling = () => {
    if (pollTimer.value !== undefined) return
    pollTimer.value = window.setInterval(() => {
      if (document.visibilityState === 'hidden') return
      if (
        !isInternetEnabled.value ||
        isInternetPreferencesUpdating.value ||
        isInternetDisconnecting.value ||
        isInternetLoading.value
      )
        return
      void fetchInternetConnection({ silent: true })
    }, pollIntervalMs)
  }

  const resetInternet = () => {
    stopPolling()
    internetConnection.value = null
    internetDualDial.value = false
    internetSecondaryAPN.value = ''
    internetAPN.value = ''
    internetPrimaryProfile.value = apnProfile()
    internetSecondaryProfile.value = undefined
    customDNSDraft.value = null
    internetDefaultRoute.value = false
    internetProxyEnabled.value = false
    internetAlwaysOn.value = false
  }

  const applyConnection = (
    connection: InternetConnectionResponse | null,
    preservePreferences = false,
  ) => {
    internetConnection.value = connection
    if (!preservePreferences) {
      dualDialEnabled.value = connection?.dualDialEnabled ?? false
      internetSecondaryAPN.value = connection?.secondaryAPN ?? ''
      internetAPN.value = connection?.apn ?? ''
      internetPrimaryProfile.value = apnProfile(connection)
      internetSecondaryProfile.value = secondaryProfile(connection)
      internetDefaultRoute.value = connection?.defaultRoute ?? false
      internetProxyEnabled.value = connection?.proxyEnabled ?? false
      internetAlwaysOn.value = connection?.alwaysOn ?? false
    }
  }

  const fetchInternetConnection = async (options?: FetchConnectionOptions) => {
    const targetId = modemId.value
    if (!targetId || !isInternetEnabled.value) {
      resetInternet()
      return
    }
    if (!options?.silent) {
      isInternetLoading.value = true
    }
    const requestEpoch = preferenceRequestEpoch.value
    const targetSIM = simId?.value
    const read = ++connectionRead
    const preservePreferences = isInternetPreferencesUpdating.value
    try {
      const data = await internetApi.getCurrentConnection(targetId)
      if (!isInternetEnabled.value || modemId.value !== targetId || simId?.value !== targetSIM)
        return
      if (read !== connectionRead || requestEpoch !== preferenceRequestEpoch.value) return
      const connection = data ?? null
      applyConnection(connection, preservePreferences || (options?.silent && isDirty.value))
    } catch (err) {
      console.error('[useModemInternet] Failed to fetch connection:', err)
    } finally {
      if (
        !options?.silent &&
        read === connectionRead &&
        requestEpoch === preferenceRequestEpoch.value
      ) {
        isInternetLoading.value = false
      }
    }
  }

  const handleInternetConnect = async () => {
    const targetId = modemId.value
    if (!targetId || !isInternetEnabled.value) return
    if (!canConnectInternet.value || isInternetLoading.value || isInternetDisconnecting.value)
      return
    const requestEpoch = advancePreferenceRequestEpoch()
    const targetSIM = simId?.value
    isInternetConnecting.value = true
    try {
      if (!internetConnection.value) {
        await fetchInternetConnection()
        if (requestEpoch !== preferenceRequestEpoch.value || simId?.value !== targetSIM) return
        if (!internetConnection.value || isInternetConnected.value) return
      }
      if (internetDualDial.value && !internetSecondaryAPN.value.trim()) return
      const data = await internetApi.connect(targetId, {
        ...(internetDualDial.value || internetSecondaryAPN.value || internetSecondaryProfile.value
          ? {
              dualDialEnabled: internetDualDial.value,
              secondaryAPN: internetSecondaryAPN.value.trim(),
              secondaryProfile:
                internetSecondaryProfile.value && submittedProfile(internetSecondaryProfile.value),
            }
          : {}),
        apn: internetAPN.value.trim(),
        ...submittedProfile(internetPrimaryProfile.value),
        customDNS: splitCustomDNS(internetCustomDNS.value),
        defaultRoute: internetDefaultRoute.value,
        proxyEnabled: internetProxyEnabled.value,
        alwaysOn: internetAlwaysOn.value,
      })
      if (requestEpoch !== preferenceRequestEpoch.value || simId?.value !== targetSIM) return
      const connection = data ?? null
      applyConnection(connection)
      customDNSDraft.value = null
      onSuccess?.(t('modemDetail.settings.internetConnectSuccess'))
    } catch (err) {
      console.error('[useModemInternet] Failed to connect:', err)
    } finally {
      if (requestEpoch === preferenceRequestEpoch.value) isInternetConnecting.value = false
    }
  }

  const handleInternetDisconnect = async () => {
    const targetId = modemId.value
    if (!targetId || !isInternetEnabled.value) return
    if (
      isInternetDisconnecting.value ||
      isInternetPreferencesUpdating.value ||
      isInternetLoading.value
    )
      return
    const requestEpoch = advancePreferenceRequestEpoch()
    isInternetDisconnecting.value = true
    try {
      await internetApi.disconnect(targetId)
      if (requestEpoch !== preferenceRequestEpoch.value) return
      await fetchInternetConnection()
      if (requestEpoch !== preferenceRequestEpoch.value) return
      onSuccess?.(t('modemDetail.settings.internetDisconnectSuccess'))
    } catch (err) {
      console.error('[useModemInternet] Failed to disconnect:', err)
    } finally {
      if (requestEpoch === preferenceRequestEpoch.value) isInternetDisconnecting.value = false
    }
  }

  const handleInternetPreferencesUpdate = async (next: InternetConnectionPreferencesPayload) => {
    const targetId = modemId.value
    if (!targetId || !isInternetEnabled.value || !isInternetConnected.value) return
    if (
      isInternetPreferencesUpdating.value ||
      isInternetDisconnecting.value ||
      isInternetLoading.value
    )
      return

    const mutationEpoch = advancePreferenceRequestEpoch()
    isInternetPreferencesUpdating.value = true
    const previous = {
      defaultRoute: internetDefaultRoute.value,
      proxyEnabled: internetProxyEnabled.value,
      alwaysOn: internetAlwaysOn.value,
    }
    internetDefaultRoute.value = next.defaultRoute
    internetProxyEnabled.value = next.proxyEnabled
    internetAlwaysOn.value = next.alwaysOn
    try {
      const data = await internetApi.updatePreferences(targetId, next)
      if (modemId.value !== targetId || preferenceRequestEpoch.value !== mutationEpoch) return
      applyConnection(data ?? null)
      if (next.customDNS !== undefined) customDNSDraft.value = null
      onSuccess?.(t('modemDetail.settings.internetPreferencesSuccess'))
    } catch (err) {
      if (modemId.value !== targetId || preferenceRequestEpoch.value !== mutationEpoch) return
      internetDefaultRoute.value = previous.defaultRoute
      internetProxyEnabled.value = previous.proxyEnabled
      internetAlwaysOn.value = previous.alwaysOn
      console.error('[useModemInternet] Failed to update connection preferences:', err)
      onError?.(t('modemDetail.settings.internetPreferencesUpdateFailed'))
    } finally {
      if (preferenceRequestEpoch.value === mutationEpoch) {
        isInternetPreferencesUpdating.value = false
      }
    }
  }

  watch(
    [modemId, isInternetEnabled, () => simId?.value, sessionRevision],
    async ([id, canUseInternet]) => {
      advancePreferenceRequestEpoch()
      isInternetLoading.value = false
      isInternetConnecting.value = false
      isInternetDisconnecting.value = false
      isInternetPreferencesUpdating.value = false
      resetInternet()
      if (!id || !canUseInternet) {
        return
      }
      await fetchInternetConnection()
    },
    { immediate: true, flush: 'sync' },
  )

  watch(
    [isInternetConnected, isInternetEnabled],
    ([connected, canUseInternet]) => {
      if (connected && canUseInternet) {
        startPolling()
        return
      }
      stopPolling()
    },
    { immediate: true },
  )

  onScopeDispose(() => {
    advancePreferenceRequestEpoch()
    stopPolling()
  })

  const internetPublicInfo = useModemPublicIP(
    modemId,
    computed(() => {
      const connection = internetConnection.value
      if (!isInternetEnabled.value || connection?.status !== 'connected') return ''
      return connection.sessionId
    }),
  )

  return {
    isDirty,
    internetConnection,
    internetPublicInfo,
    internetDualDial,
    internetSecondaryAPN,
    internetAPN,
    internetPrimaryProfile,
    internetSecondaryProfile,
    internetCustomDNS,
    internetDefaultRoute,
    internetProxyEnabled,
    internetAlwaysOn,
    isInternetLoading,
    isInternetConnecting,
    isInternetDisconnecting,
    isInternetPreferencesUpdating,
    isInternetConnected,
    canConnectInternet,
    handleInternetConnect,
    handleInternetDisconnect,
    handleInternetPreferencesUpdate,
  }
}

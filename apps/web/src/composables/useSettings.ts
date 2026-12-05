import { computed, ref, toRaw } from 'vue'

import { useSettingsApi } from '@/apis/settings'
import type { ApiFetchReturn } from '@/lib/fetch'
import type {
  CreateSettingsChannel,
  SettingsChannelInput,
  SettingsDraft,
  SettingsResponse,
} from '@/types/settings'

type SettingsSave = keyof SettingsDraft | 'channel'

const clone = <T>(value: T): T => {
  return structuredClone(toRaw(value))
}

const reconcileSelection = (
  draft: string[],
  previous: string[],
  saved: string[],
  channelIds: ReadonlySet<string>,
): string[] => {
  const unmodified = draft.length === previous.length && draft.every((id, i) => id === previous[i])
  return unmodified ? [...saved] : draft.filter((id) => channelIds.has(id))
}

export const useSettings = () => {
  const configApi = useSettingsApi()

  const settings = ref<SettingsResponse | null>(null)
  const values = ref<SettingsDraft | null>(null)
  const isLoading = ref(false)
  const savingSection = ref<SettingsSave | null>(null)
  const isSaving = computed(() => savingSection.value !== null)

  const acceptSettings = (response: SettingsResponse, savedSection?: SettingsSave) => {
    const previous = settings.value?.values
    const draft = values.value
    const { auth, notifications, proxy, channels } = response.values
    if (!draft || !previous) {
      values.value = { auth: clone(auth), notifications: clone(notifications), proxy: clone(proxy) }
    } else {
      const channelIds = new Set(Object.keys(channels))
      if (savedSection === 'auth') {
        draft.auth = clone(auth)
      } else {
        draft.auth.otpChannels = reconcileSelection(
          draft.auth.otpChannels,
          previous.auth.otpChannels,
          auth.otpChannels,
          channelIds,
        )
      }
      if (savedSection === 'notifications') {
        draft.notifications = clone(notifications)
      } else {
        draft.notifications.channels = reconcileSelection(
          draft.notifications.channels,
          previous.notifications.channels,
          notifications.channels,
          channelIds,
        )
      }
      if (savedSection === 'proxy') draft.proxy = clone(proxy)
    }
    settings.value = response
  }

  const fetchSettings = async () => {
    if (isLoading.value || isSaving.value) return
    isLoading.value = true
    try {
      const { data } = await configApi.getSettings()
      if (!data.value) return
      acceptSettings(data.value)
    } finally {
      isLoading.value = false
    }
  }

  const saveSettings = async (
    section: SettingsSave,
    request: (draft: SettingsDraft) => Promise<ApiFetchReturn<SettingsResponse>>,
  ) => {
    const draft = values.value
    if (!draft || isLoading.value || isSaving.value) return null
    savingSection.value = section
    try {
      const { data } = await request(draft)
      if (!data.value) return null
      acceptSettings(data.value, section)
      return data.value
    } finally {
      savingSection.value = null
    }
  }

  return {
    settings,
    values,
    isLoading,
    isSaving,
    isSavingAuth: computed(() => savingSection.value === 'auth'),
    isSavingProxy: computed(() => savingSection.value === 'proxy'),
    isSavingNotifications: computed(() => savingSection.value === 'notifications'),
    isSavingChannel: computed(() => savingSection.value === 'channel'),
    fetchSettings,
    saveAuth: () => saveSettings('auth', (draft) => configApi.updateAuth(draft.auth)),
    saveProxy: () => saveSettings('proxy', (draft) => configApi.updateProxy(draft.proxy)),
    createNotificationChannel: (payload: CreateSettingsChannel) =>
      saveSettings('channel', () => configApi.createNotificationChannel(payload)),
    updateNotificationChannel: (id: string, payload: SettingsChannelInput) =>
      saveSettings('channel', () => configApi.updateNotificationChannel(id, payload)),
    setNotificationChannelEnabled: (id: string, enabled: boolean) =>
      saveSettings('channel', () => configApi.setNotificationChannelEnabled(id, enabled)),
    deleteNotificationChannel: (id: string) =>
      saveSettings('channel', () => configApi.deleteNotificationChannel(id)),
    saveNotifications: () =>
      saveSettings('notifications', (draft) => configApi.updateNotifications(draft.notifications)),
  }
}

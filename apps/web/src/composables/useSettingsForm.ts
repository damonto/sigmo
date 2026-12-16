import { computed, type Ref } from 'vue'

import type { SettingsChannelOption, SettingsDraft, SettingsResponse } from '@/types/settings'

export type SettingsRootSection = 'proxy'

export const useSettingsForm = (
  settings: Ref<SettingsResponse | null>,
  values: Ref<SettingsDraft | null>,
) => {
  const schema = computed(() => settings.value?.schema)
  const authFields = computed(() => schema.value?.auth ?? [])
  const proxyFields = computed(() => schema.value?.proxy ?? [])
  const channelSchemas = computed(() => schema.value?.channels ?? [])
  const channels = computed(() => settings.value?.values.channels ?? {})
  const channelOptions = computed<SettingsChannelOption[]>(() =>
    Object.entries(channels.value)
      .map(([id, channel]) => ({
        id,
        name: channel.name,
        typeLabel:
          channelSchemas.value.find((schema) => schema.key === channel.type)?.label ?? channel.type,
        enabled: channel.enabled,
      }))
      .sort((a, b) => a.name.localeCompare(b.name) || a.id.localeCompare(b.id)),
  )
  const isReady = computed(() => values.value !== null && schema.value !== undefined)
  const authValues = computed(() => values.value?.auth ?? null)
  const proxyValues = computed(() => values.value?.proxy ?? null)

  const setRootValue = (section: SettingsRootSection, key: string, value: unknown) => {
    const proxy = values.value?.[section]
    if (!proxy) return
    if ((key === 'httpPort' || key === 'socks5Port') && typeof value === 'number')
      proxy[key] = value
    if ((key === 'listenAddress' || key === 'password') && typeof value === 'string')
      proxy[key] = value
  }

  const setAuthValue = (key: string, value: unknown) => {
    const auth = values.value?.auth
    if (!auth) return
    if (
      key === 'mode' &&
      (value === 'none' || value === 'otp' || value === 'oidc' || value === 'cloudflare_access')
    ) {
      auth.mode = value
    } else if (key === 'sessionMaxDays' && typeof value === 'number') auth.sessionMaxDays = value
    else if (
      ['otpChannels', 'oidcAllowedSubjects', 'accessAllowedSubjects'].includes(key) &&
      Array.isArray(value) &&
      value.every((item): item is string => typeof item === 'string')
    ) {
      switch (key) {
        case 'otpChannels':
          auth.otpChannels = value
          break
        case 'oidcAllowedSubjects':
          auth.oidcAllowedSubjects = value
          break
        case 'accessAllowedSubjects':
          auth.accessAllowedSubjects = value
          break
      }
    } else if (typeof value === 'string') {
      switch (key) {
        case 'oidcIssuer':
          auth.oidcIssuer = value
          break
        case 'oidcClientId':
          auth.oidcClientId = value
          break
        case 'oidcClientSecret':
          auth.oidcClientSecret = value
          break
        case 'accessTeamDomain':
          auth.accessTeamDomain = value
          break
        case 'accessAudience':
          auth.accessAudience = value
          break
      }
    }
  }

  return {
    authFields,
    authValues,
    channels,
    channelSchemas,
    channelOptions,
    isReady,
    proxyFields,
    proxyValues,
    setAuthValue,
    setRootValue,
  }
}

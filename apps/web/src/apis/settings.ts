import { fetchJson } from '@/lib/fetch'

import type {
  SettingsAuth,
  SettingsAuthTest,
  SettingsAuthTestResult,
  CreateSettingsChannel,
  SettingsChannelInput,
  SettingsOIDCTest,
  SettingsOIDCTestRequest,
  SettingsOIDCTestSession,
  SettingsProxy,
  SettingsNotifications,
  SettingsResponse,
} from '@/types/settings'

export const useSettingsApi = () => {
  const getSettings = () => {
    return fetchJson<SettingsResponse>('settings')
  }

  const updateAuth = (payload: SettingsAuth) => {
    return fetchJson<SettingsResponse>('settings/auth', {
      method: 'PUT',
      body: JSON.stringify(payload),
    })
  }

  const testAuth = (payload: SettingsAuthTest) => {
    return fetchJson<void>('settings/auth-tests', {
      method: 'POST',
      body: JSON.stringify(payload),
    })
  }

  const createOIDCTest = (payload: SettingsOIDCTestRequest) => {
    return fetchJson<SettingsOIDCTestSession>('settings/auth-tests/oidc', {
      method: 'POST',
      body: JSON.stringify(payload),
    })
  }

  const getOIDCTest = (id: string) => {
    return fetchJson<SettingsOIDCTest>(`settings/auth-tests/oidc/${encodeURIComponent(id)}`)
  }

  const testCloudflareAccess = (auth: SettingsAuth) => {
    return fetchJson<SettingsAuthTestResult>('settings/auth-tests/cloudflare-access', {
      method: 'POST',
      body: JSON.stringify(auth),
    })
  }

  const updateProxy = (payload: SettingsProxy) => {
    return fetchJson<SettingsResponse>('settings/proxy', {
      method: 'PUT',
      body: JSON.stringify(payload),
    })
  }

  const createNotificationChannel = (payload: CreateSettingsChannel) => {
    return fetchJson<SettingsResponse>('settings/channels', {
      method: 'POST',
      body: JSON.stringify(payload),
    })
  }

  const updateNotificationChannel = (id: string, payload: SettingsChannelInput) => {
    return fetchJson<SettingsResponse>(`settings/channels/${encodeURIComponent(id)}`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    })
  }

  const setNotificationChannelEnabled = (id: string, enabled: boolean) => {
    return fetchJson<SettingsResponse>(`settings/channels/${encodeURIComponent(id)}`, {
      method: 'PATCH',
      body: JSON.stringify({ enabled }),
    })
  }

  const deleteNotificationChannel = (id: string) => {
    return fetchJson<SettingsResponse>(`settings/channels/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    })
  }

  return {
    updateNotifications: (payload: SettingsNotifications) =>
      fetchJson<SettingsResponse>('settings/notifications', {
        method: 'PUT',
        body: JSON.stringify(payload),
      }),
    getSettings,
    createOIDCTest,
    getOIDCTest,
    testAuth,
    testCloudflareAccess,
    updateAuth,
    updateProxy,
    createNotificationChannel,
    updateNotificationChannel,
    setNotificationChannelEnabled,
    deleteNotificationChannel,
  }
}

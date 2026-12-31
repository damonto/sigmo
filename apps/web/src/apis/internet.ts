import { fetchJson } from '@/lib/fetch'

import {
  parseInternetConnection,
  parseInternetPublicResponse,
  parseInternetSpeedTestResponse,
  parseInternetTrafficResponse,
} from '@/types/internet'
import type {
  ConnectInternetPayload,
  InternetConnectionPreferencesPayload,
  InternetSpeedTestSize,
  InternetSpeedTestMode,
} from '@/types/internet'

export const useInternetApi = () => {
  const getCurrentConnection = async (id: string) => {
    const data = await fetchJson<unknown>(
      `modems/${encodeURIComponent(id)}/internet-connections/current`,
    )
    return parseInternetConnection(data)
  }

  const getPublic = async (id: string, signal: AbortSignal) => {
    const data = await fetchJson<unknown>(
      `modems/${encodeURIComponent(id)}/internet-connections/public`,
      { signal },
      true,
    )
    return parseInternetPublicResponse(data)
  }

  const getTraffic = async (id: string, signal: AbortSignal) => {
    const data = await fetchJson<unknown>(
      `modems/${encodeURIComponent(id)}/internet-connections/current/traffic`,
      { signal, cache: 'no-store' },
      true,
    )
    return parseInternetTrafficResponse(data)
  }

  const connect = async (id: string, payload: ConnectInternetPayload) => {
    const data = await fetchJson<unknown>(`modems/${encodeURIComponent(id)}/internet-connections`, {
      method: 'POST',
      body: JSON.stringify(payload),
    })
    return parseInternetConnection(data)
  }

  const disconnect = (id: string) => {
    return fetchJson<void>(`modems/${encodeURIComponent(id)}/internet-connections/current`, {
      method: 'DELETE',
    })
  }

  const updatePreferences = async (id: string, payload: InternetConnectionPreferencesPayload) => {
    const data = await fetchJson<unknown>(
      `modems/${encodeURIComponent(id)}/internet-connections/current/preferences`,
      {
        method: 'PUT',
        body: JSON.stringify(payload),
      },
    )
    return parseInternetConnection(data)
  }

  const getLatestSpeedTest = async (id: string, signal: AbortSignal) => {
    const data = await fetchJson<unknown>(
      `modems/${encodeURIComponent(id)}/internet-connections/speed-tests/latest`,
      { signal },
      true,
    )
    return parseInternetSpeedTestResponse(data)
  }

  const runSpeedTest = async (
    id: string,
    iccid: string,
    sizeMB: InternetSpeedTestSize,
    signal: AbortSignal,
    mode: InternetSpeedTestMode = 'single',
  ) => {
    const data = await fetchJson<unknown>(
      `modems/${encodeURIComponent(id)}/internet-connections/speed-tests`,
      { method: 'POST', body: JSON.stringify({ iccid, sizeMB, mode }), signal },
      true,
    )
    return parseInternetSpeedTestResponse(data)
  }

  return {
    getCurrentConnection,
    getPublic,
    getTraffic,
    connect,
    disconnect,
    updatePreferences,
    getLatestSpeedTest,
    runSpeedTest,
  }
}

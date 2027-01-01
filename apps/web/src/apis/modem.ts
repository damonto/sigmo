import { fetchJson } from '@/lib/fetch'

import type {
  ModemDetailResponse,
  ModemIdentity,
  ModemListResponse,
  ModemSettings,
  ModemSettingsResponse,
  WiFiCallingSettingsRequest,
  WiFiCallingEmergencyAddressWebsheetResponse,
  WiFiCallingSettingsResponse,
  WiFiCallingWebsheetResponse,
  WiFiProxy,
  WiFiProxyCheck,
  WiFiProxySettings,
} from '@/types/modem'

/**
 * Modem API
 * Centralized API definitions
 */
export const useModemApi = () => {
  /**
   * Fetch all modems
   * GET /api/v1/modems
   * Background refreshes use quiet mode to avoid repeated global notifications.
   */
  const getModems = (options: { quiet?: boolean } = {}) => {
    return fetchJson<ModemListResponse>('modems', undefined, options.quiet)
  }

  const getModemIdentities = () =>
    fetchJson<ModemIdentity[]>('modems?view=identity', undefined, true)

  /**
   * Fetch single modem by ID
   * GET /api/v1/modems/:id
   */
  const getModem = (id: string) => {
    return fetchJson<ModemDetailResponse>(`modems/${id}`)
  }

  const unlockSim = (id: string, pin: string) => {
    return fetchJson<void>(`modems/${id}/sim-unlocks`, {
      method: 'POST',
      body: JSON.stringify({ pin }),
    })
  }

  /**
   * Switch active SIM slot by physical slot number
   * PUT /api/v1/modems/:id/sim-slot-selection
   */
  const switchSimSlot = (id: string, slot: number) => {
    return fetchJson<void>(`modems/${id}/sim-slot-selection`, {
      method: 'PUT',
      body: JSON.stringify({ slot }),
    })
  }

  /**
   * Update MSISDN
   * PUT /api/v1/modems/:id/msisdn
   */
  const updateMsisdn = (id: string, number: string) => {
    return fetchJson<void>(`modems/${id}/msisdn`, {
      method: 'PUT',
      body: JSON.stringify({ number }),
    })
  }

  /**
   * Fetch modem settings
   * GET /api/v1/modems/:id/settings
   */
  const getSettings = async (id: string, signal?: AbortSignal): Promise<ModemSettingsResponse> => {
    const data = await fetchJson<unknown>(`modems/${id}/settings`, { signal })
    if (
      !data ||
      typeof data !== 'object' ||
      !('alias' in data) ||
      typeof data.alias !== 'string' ||
      !('mss' in data) ||
      typeof data.mss !== 'number' ||
      !Number.isInteger(data.mss)
    )
      throw new Error('Invalid modem settings response')
    return { alias: data.alias, mss: data.mss }
  }

  /**
   * Update modem settings
   * PUT /api/v1/modems/:id/settings
   */
  const updateSettings = (id: string, payload: ModemSettings) => {
    return fetchJson<void>(`modems/${id}/settings`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    })
  }

  /**
   * Fetch Wi-Fi Calling settings
   * GET /api/v1/modems/:id/wifi-calling/settings
   */
  const getWiFiCallingSettings = (id: string, options: { quiet?: boolean } = {}) => {
    return fetchJson<WiFiCallingSettingsResponse>(
      `modems/${id}/wifi-calling/settings`,
      undefined,
      options.quiet,
    )
  }

  /**
   * Update Wi-Fi Calling settings
   * PUT /api/v1/modems/:id/wifi-calling/settings
   */
  const updateWiFiCallingSettings = (id: string, payload: WiFiCallingSettingsRequest) => {
    return fetchJson<void>(`modems/${id}/wifi-calling/settings`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    })
  }

  const listWiFiProxies = () => fetchJson<WiFiProxy[]>('wifi-calling/proxies', undefined, true)

  const saveWiFiProxy = (proxyId: string, payload: WiFiProxySettings) => {
    const path = proxyId
      ? `wifi-calling/proxies/${encodeURIComponent(proxyId)}`
      : 'wifi-calling/proxies'
    return fetchJson<WiFiProxy>(
      path,
      {
        method: proxyId ? 'PUT' : 'POST',
        body: JSON.stringify(payload),
      },
      true,
    )
  }

  const checkWiFiProxy = (id: string, proxyId: string, signal: AbortSignal) =>
    fetchJson<WiFiProxyCheck>(
      `modems/${id}/wifi-calling/connectivity-checks`,
      {
        method: 'POST',
        body: JSON.stringify({ proxyId }),
        signal,
      },
      true,
    )

  const createWiFiCallingSession = (id: string) => {
    return fetchJson<void>(`modems/${id}/wifi-calling/sessions`, {
      method: 'POST',
    })
  }

  const deleteWiFiCallingSession = (id: string) => {
    return fetchJson<void>(`modems/${id}/wifi-calling/sessions/current`, {
      method: 'DELETE',
    })
  }

  const startWiFiCallingWebsheet = (id: string) => {
    return fetchJson<WiFiCallingWebsheetResponse>(`modems/${id}/wifi-calling/websheets`, {
      method: 'POST',
    })
  }

  const startWiFiCallingEmergencyAddressWebsheet = (id: string) => {
    return fetchJson<WiFiCallingEmergencyAddressWebsheetResponse>(
      `modems/${id}/wifi-calling/emergency-address-websheets`,
      {
        method: 'POST',
      },
    )
  }

  return {
    getModems,
    getModemIdentities,
    getModem,
    unlockSim,
    switchSimSlot,
    updateMsisdn,
    getSettings,
    updateSettings,
    getWiFiCallingSettings,
    updateWiFiCallingSettings,
    listWiFiProxies,
    saveWiFiProxy,
    checkWiFiProxy,
    createWiFiCallingSession,
    deleteWiFiCallingSession,
    startWiFiCallingWebsheet,
    startWiFiCallingEmergencyAddressWebsheet,
  }
}

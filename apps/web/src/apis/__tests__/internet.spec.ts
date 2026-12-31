import { beforeEach, describe, expect, it, vi } from 'vitest'

import { useInternetApi } from '@/apis/internet'

const connection = {
  status: 'connected',
  sessionId: 'session-1',
  apn: 'web',
  ipType: 'ipv4',
  apnUsername: '',
  apnPassword: '',
  apnAuth: '',
  defaultRoute: false,
  proxyEnabled: true,
  alwaysOn: true,
  proxy: { enabled: true },
  bearer: 1,
  ipv4Addresses: ['192.0.2.1/32'],
  ipv6Addresses: [],
  dns: [],
  customDNS: [],
  durationSeconds: 0,
  txBytes: 0,
  rxBytes: 0,
  routeMetric: 1000,
}

describe('useInternetApi', () => {
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('updates the current connection preferences resource', async () => {
    const fetchMock = vi.fn().mockResolvedValue(Response.json(connection))
    vi.stubGlobal('fetch', fetchMock)

    await useInternetApi().updatePreferences('modem-1', {
      defaultRoute: false,
      proxyEnabled: true,
      alwaysOn: true,
    })

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/internet-connections/current/preferences'),
      expect.objectContaining({
        method: 'PUT',
        body: JSON.stringify({
          defaultRoute: false,
          proxyEnabled: true,
          alwaysOn: true,
        }),
      }),
    )
  })

  it('validates both paths and limits unknown routing states to that family', async () => {
    const path = {
      apn: 'web',
      interfaceName: 'mux1',
      connected: true,
      ipv4Addresses: ['192.0.2.1/32'],
      ipv6Addresses: [],
      txBytes: 0,
      rxBytes: 125,
    }
    const dualDial = {
      primary: path,
      secondary: { ...path, interfaceName: 'mux3' },
      ipv4: 'active',
      ipv6: 'futureMode',
    }
    const secondaryProfile = {
      ipType: 'ipv6',
      apnAuth: 'chap',
      apnUsername: 'other',
      apnPassword: '',
    }
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        Response.json({
          ...connection,
          secondaryProfile,
          dualDial: {
            ...dualDial,
            primary: { ...path, rxBytesPerSecond: 50, txBytesPerSecond: 0 },
          },
        }),
      )
      .mockResolvedValueOnce(
        Response.json({ ...connection, dualDial: { ...dualDial, secondary: null } }),
      )
    vi.stubGlobal('fetch', fetchMock)
    const api = useInternetApi()
    const current = await api.getCurrentConnection('modem-1')
    expect(current.secondaryProfile).toEqual(secondaryProfile)
    expect(current.dualDial).toEqual({ ...dualDial, ipv6: 'unknown' })
    await expect(api.getCurrentConnection('modem-1')).rejects.toThrow()
  })

  it('posts the selected size in MB with the target SIM', async () => {
    const result = {
      iccid: 'sim-1',
      result: { downloadBps: 1_000_000, uploadBps: 500_000, testedAt: '2026-11-26T00:00:00Z' },
    }
    const fetchMock = vi.fn().mockResolvedValue(Response.json(result))
    vi.stubGlobal('fetch', fetchMock)

    const response = await useInternetApi().runSpeedTest(
      'modem-1',
      'sim-1',
      50,
      new AbortController().signal,
      'multi',
    )

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/internet-connections/speed-tests'),
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ iccid: 'sim-1', sizeMB: 50, mode: 'multi' }),
      }),
    )
    expect(response).toEqual(result)
  })
})

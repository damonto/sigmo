import { beforeEach, describe, expect, it, vi } from 'vitest'

import { useModemApi } from '@/apis/modem'

const notifier = vi.hoisted(() => ({ error: vi.fn() }))
vi.mock('@/lib/notify', () => ({ notifyError: notifier.error }))

describe('useModemApi', () => {
  beforeEach(() => {
    notifier.error.mockReset()
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('keeps background inventory errors quiet while reporting user request errors', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(new Response(null, { status: 503 })))
    await expect(useModemApi().getModems({ quiet: true })).rejects.toMatchObject({ status: 503 })
    expect(notifier.error).not.toHaveBeenCalled()

    vi.mocked(fetch).mockResolvedValueOnce(new Response(null, { status: 503 }))
    await expect(useModemApi().getModems()).rejects.toMatchObject({ status: 503 })
    expect(notifier.error).toHaveBeenCalledTimes(1)
  })

  it('rejects malformed settings before they can become editable', async () => {
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('{"alias":null,"mss":"128"}')))
    await expect(useModemApi().getSettings('a')).rejects.toThrow('Invalid modem settings')
  })

  it('requests only identities for the call monitor', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response('[{"id":"a","name":"Travel"}]'))
    vi.stubGlobal('fetch', fetchMock)
    expect(await useModemApi().getModemIdentities()).toEqual([{ id: 'a', name: 'Travel' }])
    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems?view=identity'),
      expect.any(Object),
    )
  })

  it('replaces the SIM slot selection with an explicit desired state', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)

    await useModemApi().switchSimSlot('modem-1', 2)

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/sim-slot-selection'),
      expect.objectContaining({ method: 'PUT', body: JSON.stringify({ slot: 2 }) }),
    )
  })

  it('loads Wi-Fi Calling settings from nested resources', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ enabled: true, connected: true }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    await useModemApi().getWiFiCallingSettings('modem-1')

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/wifi-calling/settings'),
      expect.any(Object),
    )
  })

  it('updates Wi-Fi Calling settings with nested resources', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)

    await useModemApi().updateWiFiCallingSettings('modem-1', {
      enabled: true,
      underlay: { mode: 'system' },
    })

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/wifi-calling/settings'),
      expect.objectContaining({
        method: 'PUT',
        body: JSON.stringify({ enabled: true, underlay: { mode: 'system' } }),
      }),
    )
  })

  it('creates a Wi-Fi Calling session resource', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 202 }))
    vi.stubGlobal('fetch', fetchMock)

    await useModemApi().createWiFiCallingSession('modem-1')

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/wifi-calling/sessions'),
      expect.objectContaining({ method: 'POST' }),
    )
  })

  it('deletes the current Wi-Fi Calling session resource', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)

    await useModemApi().deleteWiFiCallingSession('modem-1')

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/wifi-calling/sessions/current'),
      expect.objectContaining({ method: 'DELETE' }),
    )
  })

  it('starts a Wi-Fi Calling websheet resource', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ id: 'sheet-1', url: 'https://example.test' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    await useModemApi().startWiFiCallingWebsheet('modem-1')

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/wifi-calling/websheets'),
      expect.objectContaining({ method: 'POST' }),
    )
  })

  it('starts a Wi-Fi Calling emergency address websheet resource', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ id: 'sheet-1', url: 'https://example.test' }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    await useModemApi().startWiFiCallingEmergencyAddressWebsheet('modem-1')

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/wifi-calling/emergency-address-websheets'),
      expect.objectContaining({ method: 'POST' }),
    )
  })
})

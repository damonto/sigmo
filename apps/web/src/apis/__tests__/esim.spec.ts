import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { useEsimApi } from '@/apis/esim'
import * as notifications from '@/lib/notify'

describe('useEsimApi', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })
  beforeEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('replaces the active profile selection with an explicit ICCID', async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }))
    vi.stubGlobal('fetch', fetchMock)

    await useEsimApi().enableEsim('modem-1', 'se-1', '8986000000000000001')

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/secure-elements/se-1/active-esim-profile'),
      expect.objectContaining({
        method: 'PUT',
        body: JSON.stringify({ iccid: '8986000000000000001' }),
      }),
    )
  })

  it.each([
    ['esim_download_record_not_found', true],
    ['resource_not_found', false],
  ] as const)(
    'distinguishes missing download data from an unavailable endpoint (%s)',
    async (code, missing) => {
      const notify = vi.spyOn(notifications, 'notifyError').mockImplementation(() => {})
      const problem = {
        type: `https://sigmo.952007.xyz/problems/${code}`,
        title: 'Not Found',
        status: 404,
      }
      const response = new Response(JSON.stringify(problem), {
        status: 404,
        headers: { 'Content-Type': 'application/problem+json' },
      })
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue(response))
      const request = useEsimApi().getDownloadRecord(
        '8986000000000000001',
        new AbortController().signal,
      )
      if (missing) await expect(request).resolves.toBeNull()
      else await expect(request).rejects.toMatchObject({ status: 404, error_code: code })
      expect(notify).not.toHaveBeenCalled()
    },
  )

  it('loads eSIM transfer source resources', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ sources: [] }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    await useEsimApi().getTransferSources('modem-1')

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/esim-transfers/sources'),
      expect.any(Object),
    )
  })

  it('loads eSIM transfer source profile resources', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify([]), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      }),
    )
    vi.stubGlobal('fetch', fetchMock)

    await useEsimApi().getTransferProfiles('modem-1', {
      sourceType: 'modem',
      sourceId: 'source-1',
    })

    expect(fetchMock).toHaveBeenCalledWith(
      expect.stringContaining('/api/v1/modems/modem-1/esim-transfers/source-profiles'),
      expect.objectContaining({
        method: 'POST',
        body: JSON.stringify({ sourceType: 'modem', sourceId: 'source-1' }),
      }),
    )
  })

  it.each(['sources', 'profiles'])(
    'leaves %s errors to the active transfer dialog',
    async (resource) => {
      const notify = vi.spyOn(notifications, 'notifyError').mockImplementation(() => {})
      vi.stubGlobal(
        'fetch',
        vi.fn().mockResolvedValue(
          new Response(
            JSON.stringify({
              type: 'https://sigmo.952007.xyz/problems/transfer_esim_failed',
              title: 'Transfer failed',
              status: 409,
              detail: 'Source is busy',
            }),
            { status: 409, headers: { 'Content-Type': 'application/problem+json' } },
          ),
        ),
      )
      const api = useEsimApi()
      const request =
        resource === 'sources'
          ? api.getTransferSources('target')
          : api.getTransferProfiles('target', { sourceType: 'modem', sourceId: 'source' })

      await expect(request).rejects.toMatchObject({
        status: 409,
        error_code: 'transfer_esim_failed',
        message: 'Source is busy',
      })
      expect(notify).not.toHaveBeenCalled()
    },
  )
})

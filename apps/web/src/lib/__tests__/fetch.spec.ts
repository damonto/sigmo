import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const notifyHarness = vi.hoisted(() => ({
  error: vi.fn(),
}))

const routerHarness = vi.hoisted(() => ({
  replace: vi.fn(),
  routeName: 'home',
}))

vi.mock('@/lib/notify', () => ({
  notifyError: notifyHarness.error,
}))

import { fetchBlob, fetchJson, fetchJsonQuietly } from '@/lib/fetch'
import { invalidateSession, sessionRevision, setSessionExpiredHandler } from '@/lib/authSession'
import { problemResponse } from './httpProblem'

describe('useFetch global error handling', () => {
  beforeEach(() => {
    notifyHarness.error.mockReset()
    routerHarness.replace.mockReset()
    setSessionExpiredHandler(async () => {
      routerHarness.replace()
    })
    routerHarness.routeName = 'home'
    localStorage.clear()
    vi.spyOn(console, 'error').mockImplementation(() => undefined)
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(problemResponse(500, 'remote_error', 'request rejected')),
    )
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it('returns binary downloads without JSON decoding', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(new Response(new Uint8Array([0, 255, 17])))
    expect((await fetchBlob('contacts/one/avatar')).size).toBe(3)
  })

  it('shows API errors as a non-blocking global toast', async () => {
    await expect(fetchJson('modems/1/ussd')).rejects.toThrow('request rejected')

    expect(notifyHarness.error).toHaveBeenCalledWith(
      'Server Error',
      'The server could not complete the request.',
    )
  })

  it('does not show a global toast when the active SIM has no eUICC application', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      problemResponse(404, 'euicc_not_supported', 'no supported ISD-R AID found', 'req-2'),
    )

    await expect(fetchJson('modems/1/esim-profiles')).rejects.toThrow(
      'no supported ISD-R AID found',
    )

    expect(notifyHarness.error).not.toHaveBeenCalled()
  })

  it('keeps expected restart errors out of the global notifier', async () => {
    await expect(fetchJsonQuietly('update-installations/current')).rejects.toThrow(
      'request rejected',
    )

    expect(notifyHarness.error).not.toHaveBeenCalled()
  })

  it('reports network errors for user actions', async () => {
    vi.mocked(fetch).mockRejectedValueOnce(new TypeError('Failed to fetch'))

    await expect(fetchJson('modems')).rejects.toThrow('Failed to fetch')
    expect(notifyHarness.error).toHaveBeenCalledTimes(1)
  })

  it.each([false, true])('cancels the underlying request with quiet = %s', async (quiet) => {
    vi.mocked(fetch).mockImplementationOnce((_url, options) => {
      const signal = options?.signal
      return new Promise<Response>((_resolve, reject) => {
        signal?.addEventListener('abort', () => reject(signal.reason), { once: true })
      })
    })
    const controller = new AbortController()
    const response = fetchJson('modems/1/automations', { signal: controller.signal }, quiet)
    const canceled = expect(response).rejects.toMatchObject({ name: 'AbortError' })
    await vi.waitFor(() => expect(fetch).toHaveBeenCalledTimes(1))
    const sentSignal = vi.mocked(fetch).mock.calls[0]?.[1]?.signal
    controller.abort()

    expect(sentSignal?.aborted).toBe(true)
    await canceled
    expect(notifyHarness.error).not.toHaveBeenCalled()
    expect(routerHarness.replace).not.toHaveBeenCalled()
  })

  it('does not send a request with an already aborted signal', async () => {
    const controller = new AbortController()
    controller.abort()

    await expect(
      fetchJson('modems/1/automations', { signal: controller.signal }),
    ).rejects.toMatchObject({
      name: 'AbortError',
    })
    expect(fetch).not.toHaveBeenCalled()
  })

  it('localizes Worker errors without requiring a request ID', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(
      problemResponse(403, 'license_entitlement_inactive', 'authorization revoked or expired', ''),
    )

    await expect(fetchJson('settings/updates')).rejects.toThrow('authorization revoked or expired')
    expect(notifyHarness.error).toHaveBeenCalledWith(
      'Error',
      'The Sigmo Pro authorization is revoked or expired.',
    )
  })

  it('tells the server which language the UI is shown in', async () => {
    vi.spyOn(navigator, 'languages', 'get').mockReturnValue(['fr-FR', 'zh-CN'])
    vi.mocked(fetch).mockResolvedValueOnce(new Response(null, { status: 204 }))
    await fetchJson<void>('modems/1/messages/+1', { method: 'DELETE' })
    vi.mocked(fetch).mockResolvedValueOnce(new Response('{"ok":true}', { status: 200 }))
    await fetchJsonQuietly('update-installations/current')

    const sentLocales = vi
      .mocked(fetch)
      .mock.calls.map(([, init]) => new Headers(init?.headers).get('X-Sigmo-Locale'))
    expect(sentLocales).toEqual(['zh', 'zh'])
  })

  it('localizes error titles using the same locale as the request', async () => {
    vi.spyOn(navigator, 'languages', 'get').mockReturnValue(['zh-CN'])
    await expect(fetchJson('modems')).rejects.toThrow()
    expect(notifyHarness.error).toHaveBeenCalledWith('服务器错误', expect.any(String))
  })

  it('resolves empty successful responses without parsing errors', async () => {
    vi.mocked(fetch).mockResolvedValueOnce(new Response(null, { status: 204 }))

    const data = await fetchJson<void>('modems/1/messages/+1', { method: 'DELETE' })

    expect(data).toBeUndefined()
  })

  it.each([
    [401, 'invalid_session', true],
    [401, 'invalid_otp', false],
    [401, 'license_lease_expired', false],
    [503, 'invalid_session', false],
  ] as const)(
    'changes login only for a local token failure: %s %s',
    async (status, code, logout) => {
      const revision = sessionRevision()
      vi.mocked(fetch).mockResolvedValueOnce(problemResponse(status, code, 'rejected'))
      await expect(fetchJson('modems')).rejects.toMatchObject({ status, error_code: code })
      expect(sessionRevision()).toBe(revision + (logout ? 1 : 0))
      expect(routerHarness.replace).toHaveBeenCalledTimes(logout ? 1 : 0)
    },
  )

  it.each([true, false])('ignores stale authentication failures with quiet = %s', async (quiet) => {
    let finish = () => {}
    vi.mocked(fetch).mockReturnValueOnce(
      new Promise<Response>((resolve) => {
        finish = () => resolve(problemResponse(401, 'invalid_session', 'expired'))
      }),
    )
    const request = fetchJson('modems', undefined, quiet)
    await vi.waitFor(() => expect(fetch).toHaveBeenCalledOnce())
    invalidateSession()
    const revision = sessionRevision()
    finish()
    await expect(request).rejects.toMatchObject({ status: 401, error_code: 'invalid_session' })
    expect(sessionRevision()).toBe(revision)
    expect(routerHarness.replace).not.toHaveBeenCalled()
    expect(notifyHarness.error).not.toHaveBeenCalled()
  })

  it('shares one sign-in transition across quiet and interactive failures', async () => {
    let finish: (() => void) | undefined
    setSessionExpiredHandler(
      () =>
        new Promise<void>((resolve) => {
          routerHarness.replace()
          finish = resolve
        }),
    )
    const revision = sessionRevision()
    vi.mocked(fetch).mockImplementation(async () =>
      problemResponse(401, 'invalid_session', 'expired'),
    )
    const results = await Promise.allSettled([
      fetchJson('modems'),
      fetchJson('modems', undefined, true),
    ])
    finish?.()
    expect(results.map((result) => result.status)).toEqual(['rejected', 'rejected'])
    expect(routerHarness.replace).toHaveBeenCalledTimes(1)
    expect(sessionRevision()).toBe(revision + 1)
    expect(notifyHarness.error).toHaveBeenCalledTimes(1)
  })

  it('preserves login after an unrecognized proxy 401', async () => {
    const revision = sessionRevision()
    vi.mocked(fetch).mockResolvedValueOnce(
      new Response('<html>login</html>', { status: 401, headers: { 'Content-Type': 'text/html' } }),
    )
    await expect(fetchJson('modems')).rejects.toMatchObject({
      status: 401,
      error_code: 'unknown_error',
    })
    expect(sessionRevision()).toBe(revision)
    expect(routerHarness.replace).not.toHaveBeenCalled()
  })
})

import { computed, effectScope, ref } from 'vue'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { useModemInternet } from '@/composables/useModemInternet'
import type { InternetConnectionResponse } from '@/types/internet'

const api = vi.hoisted(() => ({
  getCurrentConnection: vi.fn(),
  getPublic: vi.fn(),
  connect: vi.fn(),
  disconnect: vi.fn(),
  updatePreferences: vi.fn(),
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({ t: (key: string) => key }),
}))

vi.mock('@/apis/internet', () => ({
  useInternetApi: () => api,
}))

const connected = (
  overrides: Partial<InternetConnectionResponse> = {},
): InternetConnectionResponse => ({
  status: 'connected',
  sessionId: 'session-1',
  apn: 'internet',
  ipType: 'ipv4v6',
  apnUsername: '',
  apnPassword: '',
  apnAuth: '',
  defaultRoute: true,
  proxyEnabled: false,
  alwaysOn: false,
  proxy: { enabled: false },
  interfaceName: 'wwan0',
  bearer: 1,
  ipv4Addresses: ['10.0.0.2/30'],
  ipv6Addresses: [],
  dns: ['1.1.1.1'],
  customDNS: [],
  durationSeconds: 10,
  txBytes: 20,
  rxBytes: 30,
  routeMetric: 10,
  ...overrides,
})

describe('useModemInternet', () => {
  afterEach(() => {
    vi.useRealTimers()
  })

  beforeEach(() => {
    vi.clearAllMocks()
    api.getCurrentConnection.mockResolvedValue({ data: { value: connected() } })
    api.getPublic.mockResolvedValue({})
    api.disconnect.mockResolvedValue({ data: { value: undefined } })
  })

  it('refreshes the public IP when the session changes on the same interface', async () => {
    vi.useFakeTimers()
    const scope = effectScope()
    try {
      api.getCurrentConnection
        .mockResolvedValueOnce({ data: { value: connected({ bearer: 0, sessionId: 'before' }) } })
        .mockResolvedValue({ data: { value: connected({ bearer: 0, sessionId: 'after' }) } })
      api.getPublic
        .mockResolvedValueOnce({ ip: '203.0.113.1' })
        .mockResolvedValue({ ip: '203.0.113.2' })
      const internet = scope.run(() => useModemInternet({ modemId: computed(() => 'modem-1') }))

      await vi.advanceTimersByTimeAsync(0)
      expect(internet?.internetPublicInfo.value?.ip).toBe('203.0.113.1')
      await vi.advanceTimersByTimeAsync(10_000)
      expect(internet?.internetPublicInfo.value?.ip).toBe('203.0.113.2')
      expect(api.getPublic).toHaveBeenCalledTimes(2)
    } finally {
      scope.stop()
    }
  })

  it('loads the new SIM preferences and ignores the previous SIM response', async () => {
    let resolvePrevious:
      ((response: { data: { value: InternetConnectionResponse } }) => void) | undefined
    api.getCurrentConnection
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolvePrevious = resolve
          }),
      )
      .mockResolvedValue({
        data: { value: connected({ status: 'disconnected', apn: 'new-apn', defaultRoute: false }) },
      })
    const simId = ref('old-iccid')
    const internet = useModemInternet({
      modemId: computed(() => 'modem-1'),
      simId: computed(() => simId.value),
    })

    simId.value = 'new-iccid'
    await vi.waitFor(() => expect(internet.internetAPN.value).toBe('new-apn'))
    resolvePrevious?.({ data: { value: connected({ apn: 'old-apn' }) } })
    await Promise.resolve()

    expect(internet.internetAPN.value).toBe('new-apn')
    expect(internet.internetDefaultRoute.value).toBe(false)
  })

  it('optimistically saves connected preferences and applies the response', async () => {
    let resolveUpdate:
      ((value: { data: { value: InternetConnectionResponse } }) => void) | undefined
    api.updatePreferences.mockReturnValue(
      new Promise((resolve) => {
        resolveUpdate = resolve
      }),
    )
    const onSuccess = vi.fn()
    const internet = useModemInternet({
      modemId: computed(() => 'modem-1'),
      onSuccess,
    })
    await vi.waitFor(() => expect(internet.isInternetConnected.value).toBe(true))

    const update = internet.handleInternetPreferencesUpdate({
      defaultRoute: false,
      proxyEnabled: true,
      alwaysOn: true,
    })

    expect(internet.internetDefaultRoute.value).toBe(false)
    expect(internet.internetProxyEnabled.value).toBe(true)
    expect(internet.internetAlwaysOn.value).toBe(true)
    expect(internet.isInternetPreferencesUpdating.value).toBe(true)
    expect(api.updatePreferences).toHaveBeenCalledWith('modem-1', {
      defaultRoute: false,
      proxyEnabled: true,
      alwaysOn: true,
    })

    resolveUpdate?.({
      data: {
        value: connected({
          defaultRoute: false,
          proxyEnabled: true,
          alwaysOn: true,
          routeMetric: 1000,
        }),
      },
    })
    await update

    expect(internet.internetConnection.value?.routeMetric).toBe(1000)
    expect(internet.isInternetPreferencesUpdating.value).toBe(false)
    expect(onSuccess).toHaveBeenCalledWith('modemDetail.settings.internetPreferencesSuccess')
  })

  it('retains the DNS edit on failure and shows the confirmed list after saving', async () => {
    vi.useFakeTimers()
    const scope = effectScope()
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const internet = scope.run(() => useModemInternet({ modemId: computed(() => 'modem-1') }))!
      await vi.advanceTimersByTimeAsync(0)
      const entered = '9.9.9.9, 2001:0db8::53'
      internet.internetCustomDNS.value = entered
      const next = {
        defaultRoute: true,
        proxyEnabled: false,
        alwaysOn: false,
        customDNS: ['9.9.9.9', '2001:0db8::53'],
      }
      api.updatePreferences.mockRejectedValueOnce(new Error('offline'))
      await internet.handleInternetPreferencesUpdate(next)
      expect(internet.internetCustomDNS.value).toBe(entered)
      await vi.advanceTimersByTimeAsync(5_000)
      expect(internet.internetCustomDNS.value).toBe(entered)

      const confirmed = ['9.9.9.9', '2001:db8::53']
      api.updatePreferences.mockResolvedValueOnce({
        data: { value: connected({ customDNS: confirmed, dns: confirmed }) },
      })
      await internet.handleInternetPreferencesUpdate(next)
      expect(internet.internetCustomDNS.value).toBe(confirmed.join(', '))
    } finally {
      consoleError.mockRestore()
      scope.stop()
    }
  })

  it('restores the previous preferences when saving fails', async () => {
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => {})
    const onError = vi.fn()
    api.updatePreferences.mockRejectedValue(new Error('offline'))
    const internet = useModemInternet({
      modemId: computed(() => 'modem-1'),
      onError,
    })
    await vi.waitFor(() => expect(internet.isInternetConnected.value).toBe(true))

    await internet.handleInternetPreferencesUpdate({
      defaultRoute: false,
      proxyEnabled: true,
      alwaysOn: true,
    })

    expect(internet.internetDefaultRoute.value).toBe(true)
    expect(internet.internetProxyEnabled.value).toBe(false)
    expect(internet.internetAlwaysOn.value).toBe(false)
    expect(onError).toHaveBeenCalledWith('modemDetail.settings.internetPreferencesUpdateFailed')
    consoleError.mockRestore()
  })

  it('discards a poll response started before saving preferences', async () => {
    vi.useFakeTimers()
    let resolvePoll: ((value: { data: { value: InternetConnectionResponse } }) => void) | undefined
    api.getCurrentConnection
      .mockResolvedValueOnce({ data: { value: connected() } })
      .mockReturnValueOnce(
        new Promise((resolve) => {
          resolvePoll = resolve
        }),
      )
    api.updatePreferences.mockResolvedValue({
      data: {
        value: connected({ defaultRoute: false, proxyEnabled: true, alwaysOn: true }),
      },
    })
    const internet = useModemInternet({ modemId: computed(() => 'modem-1') })
    await vi.advanceTimersByTimeAsync(0)
    await Promise.resolve()
    expect(internet.isInternetConnected.value).toBe(true)

    await vi.advanceTimersByTimeAsync(5000)
    expect(api.getCurrentConnection).toHaveBeenCalledTimes(2)
    await internet.handleInternetPreferencesUpdate({
      defaultRoute: false,
      proxyEnabled: true,
      alwaysOn: true,
    })
    resolvePoll?.({ data: { value: connected() } })
    await Promise.resolve()

    expect(internet.internetDefaultRoute.value).toBe(false)
    expect(internet.internetProxyEnabled.value).toBe(true)
    expect(internet.internetAlwaysOn.value).toBe(true)
  })

  it('does not roll back preferences onto a newly selected modem', async () => {
    let rejectUpdate: ((reason?: unknown) => void) | undefined
    api.getCurrentConnection
      .mockResolvedValueOnce({ data: { value: connected() } })
      .mockResolvedValueOnce({
        data: {
          value: connected({ defaultRoute: false, proxyEnabled: true, alwaysOn: true }),
        },
      })
    api.updatePreferences.mockReturnValueOnce(
      new Promise((_, reject) => {
        rejectUpdate = reject
      }),
    )
    const modemId = ref('modem-1')
    const onError = vi.fn()
    const internet = useModemInternet({
      modemId: computed(() => modemId.value),
      onError,
    })
    await vi.waitFor(() => expect(internet.isInternetConnected.value).toBe(true))

    const update = internet.handleInternetPreferencesUpdate({
      defaultRoute: false,
      proxyEnabled: false,
      alwaysOn: false,
    })
    modemId.value = 'modem-2'
    await vi.waitFor(() => expect(api.getCurrentConnection).toHaveBeenCalledTimes(2))
    rejectUpdate?.(new Error('offline'))
    await update

    expect(internet.internetDefaultRoute.value).toBe(false)
    expect(internet.internetProxyEnabled.value).toBe(true)
    expect(internet.internetAlwaysOn.value).toBe(true)
    expect(onError).not.toHaveBeenCalled()
  })
})

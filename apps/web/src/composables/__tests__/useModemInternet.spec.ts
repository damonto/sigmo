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
    api.getCurrentConnection.mockResolvedValue(connected())
    api.getPublic.mockResolvedValue({})
    api.disconnect.mockResolvedValue(undefined)
  })

  it('copies the current primary APN once and keeps the two drafts independent', async () => {
    vi.useFakeTimers()
    const scope = effectScope()
    try {
      api.getCurrentConnection.mockResolvedValue(
        connected({ status: 'disconnected', sessionId: '', dualDialSupported: true }),
      )
      api.connect.mockResolvedValue(
        connected({ dualDialEnabled: true, secondaryAPN: 'two.example' }),
      )
      const state = scope.run(() => useModemInternet({ modemId: computed(() => 'modem-1') }))
      if (!state) throw new Error('missing internet state')
      await vi.advanceTimersByTimeAsync(0)
      const primary = {
        ipType: 'ipv4',
        apnUsername: 'alice',
        apnPassword: 'primary',
        apnAuth: 'pap',
      }
      state.internetAPN.value = 'edited.apn'
      state.internetPrimaryProfile.value = primary
      state.internetDualDial.value = true
      expect(state.internetSecondaryProfile.value).toEqual(primary)
      expect(state.internetSecondaryAPN.value).toBe('edited.apn')
      state.internetAPN.value = 'another.apn'
      expect(state.internetSecondaryAPN.value).toBe('edited.apn')
      state.internetSecondaryAPN.value = ''
      state.internetDualDial.value = false
      state.internetDualDial.value = true
      expect(state.internetSecondaryAPN.value).toBe('')
      state.internetSecondaryAPN.value = '  '
      expect(state.canConnectInternet.value).toBe(false)
      await state.handleInternetConnect()
      expect(api.connect).not.toHaveBeenCalled()
      const secondary = { ...primary, ipType: 'ipv6', apnPassword: '', apnAuth: 'chap' }
      state.internetSecondaryProfile.value = secondary
      state.internetSecondaryAPN.value = '  two.example '
      state.internetDualDial.value = false
      state.internetPrimaryProfile.value.apnUsername = 'bob'
      state.internetDualDial.value = true
      expect(state.internetSecondaryProfile.value).toEqual(secondary)
      expect(state.internetSecondaryAPN.value).toBe('  two.example ')
      await vi.advanceTimersByTimeAsync(5000)
      expect(state.isDirty.value).toBe(true)
      expect(api.updatePreferences).not.toHaveBeenCalled()
      await state.handleInternetConnect()
      expect(api.connect).toHaveBeenCalledWith(
        'modem-1',
        expect.objectContaining({
          dualDialEnabled: true,
          apnUsername: 'bob',
          secondaryAPN: 'two.example',
          secondaryProfile: secondary,
        }),
      )
      expect(state.isDirty.value).toBe(false)
    } finally {
      scope.stop()
    }
  })

  it.each([
    { secondaryAPN: '', expected: 'internet' },
    { secondaryAPN: 'saved.apn', expected: 'saved.apn' },
  ])(
    'submits $expected when enabling dual dial with saved name "$secondaryAPN" and no secondary profile',
    async ({ secondaryAPN, expected }) => {
      api.getCurrentConnection.mockResolvedValue(
        connected({ status: 'disconnected', secondaryAPN }),
      )
      api.connect.mockResolvedValue(connected({ dualDialEnabled: true, secondaryAPN: expected }))
      const scope = effectScope()
      try {
        const state = scope.run(() => useModemInternet({ modemId: computed(() => 'modem-1') }))
        if (!state) throw new Error('missing internet state')
        await vi.waitFor(() => expect(state.internetConnection.value?.status).toBe('disconnected'))
        state.internetDualDial.value = true
        expect(state.canConnectInternet.value).toBe(true)
        await state.handleInternetConnect()
        expect(api.connect).toHaveBeenCalledWith(
          'modem-1',
          expect.objectContaining({
            dualDialEnabled: true,
            apn: 'internet',
            secondaryAPN: expected,
          }),
        )
      } finally {
        scope.stop()
      }
    },
  )

  it('restores a saved independent profile even when dual dial is off and clears it on SIM change', async () => {
    const sim = ref('first')
    const secondary = { ipType: 'ipv6', apnAuth: 'chap', apnUsername: 'user', apnPassword: '' }
    api.getCurrentConnection
      .mockResolvedValueOnce(
        connected({
          status: 'disconnected',
          secondaryProfile: secondary,
          secondaryAPN: 'saved.apn',
        }),
      )
      .mockResolvedValue(connected({ status: 'disconnected', apn: 'new.apn', ipType: 'ipv4' }))
    const scope = effectScope()
    try {
      const state = scope.run(() =>
        useModemInternet({ modemId: computed(() => 'modem-1'), simId: computed(() => sim.value) }),
      )
      if (!state) throw new Error('missing internet state')
      await vi.waitFor(() => expect(state.internetSecondaryProfile.value).toEqual(secondary))
      state.internetDualDial.value = true
      expect(state.internetSecondaryAPN.value).toBe('saved.apn')
      expect(state.internetSecondaryProfile.value).toEqual(secondary)
      sim.value = 'second'
      await vi.waitFor(() => expect(state.internetAPN.value).toBe('new.apn'))
      expect(state.internetSecondaryProfile.value).toBeUndefined()
      expect(state.internetSecondaryAPN.value).toBe('')
      state.internetDualDial.value = true
      expect(state.internetSecondaryAPN.value).toBe('new.apn')
      expect(state.internetSecondaryProfile.value).toEqual({
        ...state.internetPrimaryProfile.value,
        ipType: 'ipv4',
      })
    } finally {
      scope.stop()
    }
  })

  it('refreshes the public IP when the session changes on the same interface', async () => {
    vi.useFakeTimers()
    const scope = effectScope()
    try {
      api.getCurrentConnection
        .mockResolvedValueOnce(connected({ bearer: 0, sessionId: 'before' }))
        .mockResolvedValue(connected({ bearer: 0, sessionId: 'after' }))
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
    let resolvePrevious: ((response: InternetConnectionResponse) => void) | undefined
    api.getCurrentConnection
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolvePrevious = resolve
          }),
      )
      .mockResolvedValue(connected({ status: 'disconnected', apn: 'new-apn', defaultRoute: false }))
    const simId = ref('old-iccid')
    const internet = useModemInternet({
      modemId: computed(() => 'modem-1'),
      simId: computed(() => simId.value),
    })

    simId.value = 'new-iccid'
    await vi.waitFor(() => expect(internet.internetAPN.value).toBe('new-apn'))
    resolvePrevious?.(connected({ apn: 'old-apn' }))
    await Promise.resolve()

    expect(internet.internetAPN.value).toBe('new-apn')
    expect(internet.internetDefaultRoute.value).toBe(false)
  })

  it('optimistically saves connected preferences and applies the response', async () => {
    let resolveUpdate: ((value: InternetConnectionResponse) => void) | undefined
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

    resolveUpdate?.(
      connected({
        defaultRoute: false,
        proxyEnabled: true,
        alwaysOn: true,
        routeMetric: 1000,
      }),
    )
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
      api.updatePreferences.mockResolvedValueOnce(
        connected({ customDNS: confirmed, dns: confirmed }),
      )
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
    let resolvePoll: ((value: InternetConnectionResponse) => void) | undefined
    api.getCurrentConnection.mockResolvedValueOnce(connected()).mockReturnValueOnce(
      new Promise((resolve) => {
        resolvePoll = resolve
      }),
    )
    api.updatePreferences.mockResolvedValue(
      connected({ defaultRoute: false, proxyEnabled: true, alwaysOn: true }),
    )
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
    resolvePoll?.(connected())
    await Promise.resolve()

    expect(internet.internetDefaultRoute.value).toBe(false)
    expect(internet.internetProxyEnabled.value).toBe(true)
    expect(internet.internetAlwaysOn.value).toBe(true)
  })

  it('does not roll back preferences onto a newly selected modem', async () => {
    let rejectUpdate: ((reason?: unknown) => void) | undefined
    api.getCurrentConnection
      .mockResolvedValueOnce(connected())
      .mockResolvedValueOnce(connected({ defaultRoute: false, proxyEnabled: true, alwaysOn: true }))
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

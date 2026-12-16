import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { computed, ref } from 'vue'
import { afterEach, expect, it, vi } from 'vitest'
import { useModemResource } from '@/composables/useModemResource'
import { useCapabilities } from '@/composables/useCapabilities'
import { useModems } from '@/composables/useModems'
import { invalidateSession } from '@/lib/authSession'

const api = vi.hoisted(() => ({
  getModem: vi.fn(),
  getSettings: vi.fn(),
  updateSettings: vi.fn(),
  getNotifications: vi.fn(),
  deleteNotification: vi.fn(),
  getCapabilities: vi.fn(),
  getModems: vi.fn(),
}))
vi.mock('@/apis/modem', () => ({ useModemApi: () => api }))
vi.mock('@/apis/notification', () => ({ useNotificationApi: () => api }))
vi.mock('@/apis/capability', () => ({ useCapabilityApi: () => api }))
vi.mock('@/composables/useAppUpdate', () => ({ useAppUpdate: () => ({ updating: ref(false) }) }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
afterEach(() => {
  vi.unstubAllGlobals()
  vi.resetAllMocks()
})
const deferred = <T>() => {
  let resolve: ((value: T) => void) | undefined
  const promise = new Promise<T>((ready) => {
    resolve = ready
  })
  if (!resolve) throw new Error('missing callback')
  return { promise, resolve }
}
function start<T>(fn: () => T) {
  let result: T | undefined
  mount({
    template: '<div/>',
    setup() {
      result = fn()
    },
  })
  if (!result) throw new Error('missing result')
  return result
}
it('clears inventory after a session change', async () => {
  api.getModems.mockResolvedValue([{ id: 'old' }])
  const state = start(() => useModems())
  await state.fetchModems()
  invalidateSession()
  await flushPromises()
  expect(state.modems.value).toEqual([])
})
it('retries a failed capabilities refresh on the next load', async () => {
  api.getCapabilities
    .mockResolvedValueOnce({ features: ['volte'] })
    .mockRejectedValueOnce(new Error('simulated'))
    .mockResolvedValue({ features: ['volte'] })
  const s = useCapabilities()
  await s.fetchCapabilities()
  expect(s.hasFeature('volte')).toBe(true)
  await s.fetchCapabilities(true)
  await s.fetchCapabilities()
  expect(api.getCapabilities).toHaveBeenCalledTimes(3)
  expect(s.hasFeature('volte')).toBe(true)
})
it('coalesces invalidations during an earlier read into one fresh request', async () => {
  const first = deferred<unknown>()
  api.getModem.mockReturnValueOnce(first.promise).mockResolvedValue({ id: 'cache', name: 'new' })
  const s = start(() => useModemResource(computed(() => 'cache')))
  const refresh = Promise.all([s.invalidate(), s.invalidate()])
  first.resolve({ id: 'cache', name: 'old' })
  await refresh
  await flushPromises()
  expect(api.getModem).toHaveBeenCalledTimes(2)
  expect(s.modem.value?.name).toBe('new')
})

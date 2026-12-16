import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { computed, ref } from 'vue'
import { afterEach, expect, it, vi } from 'vitest'
import { useModemDeviceSettings } from '@/composables/useModemDeviceSettings'
import { useModemOverview } from '@/composables/useModemOverview'
import { useModemNotifications } from '@/composables/useModemNotifications'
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
it('never sends A settings to B', async () => {
  const id = ref('A')
  const first = deferred<{ alias: string; mss: number }>()
  api.getSettings.mockReturnValueOnce(first.promise).mockResolvedValue({ alias: 'B', mss: 102 })
  const state = start(() => useModemDeviceSettings({ modemId: computed(() => id.value) }))
  id.value = 'B'
  await flushPromises()
  first.resolve({ alias: 'A', mss: 101 })
  await flushPromises()
  expect(api.getSettings.mock.calls.map(([id]) => id)).toEqual(['A', 'B'])
  expect(state.isMssValid.value).toBe(true)
  await state.handleSettingsUpdate()
  expect(api.updateSettings).toHaveBeenCalledWith('B', { alias: 'B', mss: 102 })
})
it('rejects a stale delete even when the same device is selected again', async () => {
  const id = ref('A')
  api.getNotifications.mockResolvedValue({
    ses: [{ id: 'seA', notifications: [{ sequenceNumber: '17', operation: 'op' }] }],
  })
  const state = start(() => useModemNotifications(computed(() => id.value)))
  await flushPromises()
  const row = state.items.value[0]
  if (!row) throw new Error('missing row')
  id.value = 'B'
  await state.deleteNotification(row)
  id.value = 'A'
  await flushPromises()
  await state.deleteNotification(row)
  expect(api.deleteNotification).not.toHaveBeenCalled()
  const current = state.items.value[0]
  if (!current) throw new Error('missing current row')
  await state.deleteNotification(current)
  expect(api.deleteNotification).toHaveBeenCalledWith('A', 'seA', '17')
})
it('disables submission during a new read and after a failure', async () => {
  const id = ref('A')
  api.getSettings
    .mockResolvedValueOnce({ alias: 'A', mss: 120 })
    .mockRejectedValueOnce(new Error('offline'))
  const state = start(() => useModemDeviceSettings({ modemId: computed(() => id.value) }))
  await flushPromises()
  id.value = 'B'
  await state.handleSettingsUpdate()
  await flushPromises()
  state.settingsMss.value = '120'
  await state.handleSettingsUpdate()
  expect(api.updateSettings).not.toHaveBeenCalled()
})
it('suppresses completion after logout and repeated submissions', async () => {
  const write = deferred<void>()
  const onSuccess = vi.fn()
  api.getSettings.mockResolvedValue({ alias: 'A', mss: 120 })
  api.updateSettings.mockReturnValue(write.promise)
  const state = start(() => useModemDeviceSettings({ modemId: computed(() => 'A'), onSuccess }))
  await flushPromises()
  const saved = state.handleSettingsUpdate()
  await state.handleSettingsUpdate()
  invalidateSession()
  write.resolve()
  await saved
  expect(api.updateSettings).toHaveBeenCalledTimes(1)
  expect(onSuccess).not.toHaveBeenCalled()
})
it('binds the overview to B before A finishes', async () => {
  const id = ref('A')
  const first = deferred<unknown>()
  api.getModem.mockReturnValueOnce(first.promise).mockResolvedValue({ id: 'B' })
  const state = start(() => useModemOverview(computed(() => id.value)))
  id.value = 'B'
  await flushPromises()
  first.resolve({ id: 'A' })
  await flushPromises()
  expect(api.getModem.mock.calls.map(([id]) => id)).toEqual(['A', 'B'])
  expect(state.modem.value?.id).toBe('B')
})

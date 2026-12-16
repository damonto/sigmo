import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, it, vi, expect } from 'vitest'
import { createMemoryHistory, createRouter, RouterView } from 'vue-router'
import i18n from '@/i18n'
import DeviceSettings from '@/views/ModemSettingsDeviceView.vue'
import Notifications from '@/views/ModemNotificationsView.vue'
const request = vi.hoisted(() => vi.fn())

vi.mock('@/lib/fetch', () => ({ fetchJson: request }))
vi.mock('@/composables/useFeedbackBanner', () => ({
  useFeedbackBanner: () => ({ showFeedback: vi.fn() }),
}))
enableAutoUnmount(afterEach)
afterEach(() => {
  vi.resetAllMocks()
})
const start = async (page: string) => {
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/modems/:id/settings/device', component: DeviceSettings },
      { path: '/modems/:id/notifications', component: Notifications },
    ],
  })
  await router.push('/modems/A/' + page)
  await router.isReady()
  const wrapper = mount(RouterView, {
    global: {
      plugins: [router, i18n],
      stubs: {
        ModemSettingsShell: { template: '<div><slot/></div>' },
        ModemNotificationsHeader: true,
        ModemSettingsHeader: true,
        ModemNotificationsDeleteDialog: true,
      },
    },
  })
  await flushPromises()
  await router.push('/modems/B/' + page)
  await flushPromises()
  return wrapper
}
it('keeps the current modem draft after the previous read completes', async () => {
  let release = () => {}
  const gate = new Promise<void>((done) => {
    release = done
  })

  request
    .mockImplementationOnce(async () => {
      await gate
      return { alias: 'alpha', mss: 100 }
    })
    .mockResolvedValue({ alias: 'beta', mss: 101 })
  const page = await start('settings/device')
  release()
  await flushPromises()
  expect(page.get<HTMLInputElement>('input#modem-alias').element.value).toBe('beta')
  expect(page.get('button').attributes('disabled')).toBeUndefined()
  await page.get('button').trigger('click')
  await flushPromises()
  expect(request.mock.calls[2]).toEqual([
    'modems/B/settings',
    { method: 'PUT', body: '{"alias":"beta","mss":101}' },
  ])
})
it('discards previous modem notifications when switching during a read', async () => {
  let release = () => {}
  const gate = new Promise<void>((done) => {
    release = done
  })

  request
    .mockImplementationOnce(async () => {
      await gate
      return {
        ses: [
          {
            id: 'seA',
            notifications: [{ sequenceNumber: '17', operation: 'op', iccid: 'ALPHA' }],
          },
        ],
      }
    })
    .mockResolvedValue(undefined)
  const page = await start('notifications')
  release()
  await flushPromises()
  expect(page.text()).not.toContain('ALPHA')
  expect(request.mock.calls.map(([path]) => path)).toEqual([
    'modems/A/notifications',
    'modems/B/notifications',
  ])
  expect(page.find('button').exists()).toBe(false)
})

it('offers a retry instead of an unsavable draft after an invalid response', async () => {
  request
    .mockResolvedValueOnce({ alias: 'alpha', mss: 100 })
    .mockResolvedValueOnce({ alias: 'bad data' })
    .mockResolvedValueOnce({ alias: 'beta', mss: 101 })
  const page = await start('settings/device')
  expect(page.get('[role="alert"]').text()).toBeTruthy()
  expect(page.find('#modem-alias').exists()).toBe(false)
  await page.get('button').trigger('click')
  await flushPromises()
  expect(request.mock.calls.map(([path]) => path)).toEqual([
    'modems/A/settings',
    'modems/B/settings',
    'modems/B/settings',
  ])
  expect(page.find('[role="alert"]').exists()).toBe(false)
  expect(page.get<HTMLInputElement>('#modem-alias').element.value).toBe('beta')
})

import { flushPromises, mount, enableAutoUnmount } from '@vue/test-utils'
import { createMemoryHistory, createRouter } from 'vue-router'
import { it, expect, afterEach } from 'vitest'
import { invalidateSession } from '@/lib/authSession'
import {
  confirmingLeave,
  protectPageWork,
  resolveNavigation,
  useNavigationGuard,
} from '@/composables/useNavigationGuard'

enableAutoUnmount(afterEach)
it('cancels or confirms a device switch and blocks navigation while busy', async () => {
  const component = { template: '<div/>' }
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { name: 'device', path: '/devices/:id', component },
      { name: 'home', path: '/', component },
    ],
  })
  router.beforeResolve(protectPageWork)
  await router.push('/devices/A')
  let busy = false
  mount({
    template: '<div/>',
    setup() {
      useNavigationGuard(
        () => busy,
        () => true,
      )
    },
  })
  const staleNavigation = router.push('/devices/B')
  await flushPromises()
  expect(confirmingLeave.value).toBe(true)
  invalidateSession()
  await staleNavigation
  expect(confirmingLeave.value).toBe(false)
  expect(router.currentRoute.value.params.id).toBe('A')

  for (const leave of [false, true]) {
    const navigation = router.push('/devices/B')
    await flushPromises()
    expect(confirmingLeave.value).toBe(true)
    resolveNavigation(leave)
    await navigation
    expect(router.currentRoute.value.params.id).toBe(leave ? 'B' : 'A')
  }
  busy = true
  await router.push('/')
  expect(router.currentRoute.value.params.id).toBe('B')
  expect(confirmingLeave.value).toBe(false)
})

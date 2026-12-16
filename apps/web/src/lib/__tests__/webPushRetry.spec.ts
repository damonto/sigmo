import { it, vi, expect } from 'vitest'
import { registerWebPushServiceWorker } from '@/lib/webPush'
it('worker registration retries a transient failure and shares successful requests', async () => {
  const register = vi
    .fn()
    .mockRejectedValueOnce(new Error('simulated offline'))
    .mockResolvedValue({})
  Object.defineProperty(window, 'isSecureContext', { configurable: true, value: true })
  Object.defineProperty(navigator, 'serviceWorker', { configurable: true, value: { register } })
  Object.defineProperty(window, 'Notification', { configurable: true, value: {} })
  Object.defineProperty(window, 'PushManager', { configurable: true, value: class {} })
  expect(await registerWebPushServiceWorker()).toBeNull()
  const result = await Promise.all([registerWebPushServiceWorker(), registerWebPushServiceWorker()])
  expect(result).toEqual([{}, {}])
  expect(register).toHaveBeenCalledTimes(2)
})

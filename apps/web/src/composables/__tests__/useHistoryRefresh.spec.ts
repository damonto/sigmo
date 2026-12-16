import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { afterEach, it, vi, expect } from 'vitest'
import { useCommunicationHistory } from '@/composables/useCommunicationHistory'

const api = vi.hoisted(() => ({
  lines: vi.fn(),
  threads: vi.fn(),
  thread: vi.fn(),
  messages: vi.fn(),
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('vue-router', () => ({ useRoute: () => ({ params: { threadId: 'one' } }) }))
vi.mock('@/apis/communication', () => ({ communicationApi: api }))
vi.mock('@/composables/useContacts', () => ({
  useContacts: () => ({ load: async () => {}, match: () => undefined }),
}))
enableAutoUnmount(afterEach)
it('after the last older page, an active thread responds to change and visibility events', async () => {
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
  api.lines.mockResolvedValue({ items: [] })
  api.thread.mockResolvedValue({ id: 'one' })
  api.messages
    .mockResolvedValueOnce({ items: [{ id: 2 }], nextCursor: 'more' })
    .mockResolvedValueOnce({ items: [{ id: 1 }], nextCursor: '' })
    .mockResolvedValue({ items: [{ id: 3 }], nextCursor: '' })
  let thread: ReturnType<typeof useCommunicationHistory> | undefined
  mount({
    template: '<div/>',
    setup() {
      thread = useCommunicationHistory('thread')
    },
  })
  await flushPromises()
  if (!thread) throw new Error('missing history')
  expect(thread.cursor.value).toBe('more')
  await thread.load(true)
  expect(api.messages).toHaveBeenNthCalledWith(2, 'one', 'more')
  expect(thread.messages.value.map((item) => item.id)).toEqual([1, 2])
  expect(thread.cursor.value).toBe('')
  expect(thread.loading.value).toBe(false)
  window.dispatchEvent(new Event('sigmo:communication-changed'))
  document.dispatchEvent(new Event('visibilitychange'))
  await flushPromises()
  expect(api.messages.mock.calls.length).toBeGreaterThan(2)
  expect(thread.messages.value.map((item) => item.id)).toEqual([1, 2, 3])
})

import { effectScope, nextTick, ref } from 'vue'
import { expect, it } from 'vitest'
import { useMessageScroll } from '@/composables/useMessageScroll'

it('preserves an older message and follows arrivals again after jumping to latest', async () => {
  const element = document.createElement('div')
  let height = 500
  Object.defineProperties(element, {
    scrollHeight: { get: () => height },
    clientHeight: { value: 100 },
  })
  const id = ref<number>()
  const scope = effectScope()
  const scroll = scope.run(() =>
    useMessageScroll(
      ref(element),
      () => id.value,
      () => 'thread',
      async () => {
        height += 100
      },
    ),
  )
  if (!scroll) throw new Error('Missing scroll binding')
  try {
    id.value = 2
    await nextTick()
    expect(element.scrollTop).toBe(500)
    element.scrollTop = 42
    scroll.updateScrollPosition()
    await scroll.loadOlder()
    expect(element.scrollTop).toBe(142)
    id.value = 3
    await nextTick()
    expect(scroll.hasNewMessages.value).toBe(true)
    expect(element.scrollTop).toBe(142)
    scroll.scrollToBottom()
    expect(scroll.hasNewMessages.value).toBe(false)
    height += 20
    id.value = 4
    await nextTick()
    expect(element.scrollTop).toBe(620)
  } finally {
    scope.stop()
  }
})

it('anchors prepended rows to the latest scroll position during a pending read', async () => {
  const element = document.createElement('div')
  let height = 500
  Object.defineProperty(element, 'scrollHeight', { get: () => height })
  let finish = () => {}
  const request = new Promise<void>((resolve) => {
    finish = resolve
  })
  const scope = effectScope()
  const scroll = scope.run(() =>
    useMessageScroll(
      ref(element),
      () => 1,
      () => 'thread',
      () => request,
    ),
  )
  if (!scroll) throw new Error('Missing scroll binding')
  try {
    const loading = scroll.loadOlder()
    element.scrollTop = 90
    scroll.updateScrollPosition()
    height += 200
    finish()
    await loading
    expect(element.scrollTop).toBe(290)
  } finally {
    scope.stop()
  }
})

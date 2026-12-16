import { nextTick, ref, watch, type Ref } from 'vue'

/** Follow new arrivals only at the bottom. Preserve the viewport when prepending history. */
export function useMessageScroll(
  container: Readonly<Ref<HTMLElement | null>>,
  latest: () => string | number | undefined,
  owner: () => string,
  fetchOlder: () => Promise<void>,
) {
  const hasNewMessages = ref(false)
  let atBottom = true
  let anchor: { height: number; top: number } | undefined
  const updateScrollPosition = () => {
    const element = container.value
    if (!element) return
    // Follow scrolling during a slow request until Vue prepends the new rows.
    if (anchor && element.scrollHeight === anchor.height) anchor.top = element.scrollTop
    atBottom = element.scrollHeight - element.scrollTop - element.clientHeight < 80
    if (atBottom) hasNewMessages.value = false
  }
  const scrollToBottom = () => {
    const element = container.value
    anchor = undefined
    if (element) element.scrollTop = element.scrollHeight
    atBottom = true
    hasNewMessages.value = false
  }
  watch(
    owner,
    () => {
      anchor = undefined
      atBottom = true
      hasNewMessages.value = false
    },
    { flush: 'sync' },
  )
  watch(
    latest,
    (id, previous) => {
      if (id === undefined) hasNewMessages.value = false
      else if (previous === undefined || atBottom) scrollToBottom()
      else hasNewMessages.value = true
    },
    { flush: 'post' },
  )
  const loadOlder = async () => {
    const element = container.value
    if (!element || anchor) return
    const start = { height: element.scrollHeight, top: element.scrollTop }
    anchor = start
    try {
      await fetchOlder()
      await nextTick()
      if (anchor !== start || element !== container.value) return
      element.scrollTop = start.top + (element.scrollHeight - start.height)
      updateScrollPosition()
    } finally {
      if (anchor === start) anchor = undefined
    }
  }
  return { hasNewMessages, updateScrollPosition, scrollToBottom, loadOlder }
}

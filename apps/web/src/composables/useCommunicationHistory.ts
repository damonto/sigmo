import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute } from 'vue-router'

import { communicationApi } from '@/apis/communication'
import { useContacts } from '@/composables/useContacts'
import { sessionRevision } from '@/lib/authSession'
import { formatPhoneDisplay } from '@/lib/phoneNumberInput'
import type { MessageThread, ThreadMessage, SIMLine } from '@/types/communication'
import type { CallRecord } from '@/types/call'

const REFRESH_PAGE_LIMIT = 20

interface ThreadRefresh {
  cursor: string
  incoming: Map<number, ThreadMessage>
  visited: Set<string>
}

/** A page's generation prevents old searches and routes from replacing current history. */
export const useCommunicationHistory = (kind: 'messages' | 'thread' | 'calls') => {
  const { t } = useI18n()
  const route = useRoute()
  const contacts = useContacts()
  const search = ref('')
  const loading = ref(true)
  const error = ref('')
  const cursor = ref('')
  const threads = ref<MessageThread[]>([])
  const messages = ref<ThreadMessage[]>([])
  const calls = ref<CallRecord[]>([])
  const missedOnly = ref(false)
  const unreadOnly = ref(false)
  const visibleThreads = computed(() =>
    unreadOnly.value
      ? threads.value.filter((thread) => thread.unreadCount > 0 || thread.markedUnread)
      : threads.value,
  )
  const lines = ref<SIMLine[]>([])
  const linesByProfileId = computed(
    () => new Map(lines.value.map((line) => [line.profileId, line])),
  )
  const sourceLine = (profileID: string) => linesByProfileId.value.get(profileID)
  const thread = ref<MessageThread>()
  const threadID = computed(() =>
    kind === 'thread' && typeof route.params.threadId === 'string' ? route.params.threadId : '',
  )
  const participant = computed(() => thread.value?.participant ?? '')
  const formatNumber = (number: string, profileID = '') =>
    formatPhoneDisplay(number, sourceLine(profileID)?.region)
  const visibleCalls = computed(() =>
    missedOnly.value
      ? calls.value.filter(
          (call) => call.direction === 'incoming' && !!call.endedAt && !call.answeredAt,
        )
      : calls.value,
  )
  let generation = 0
  let disposed = false
  const acknowledgements = new Set<number>()
  let expanded = false
  let refreshPending = false
  let continuation: ThreadRefresh | undefined
  let visit = 0
  const resetHistory = () => {
    generation++
    visit++
    expanded = false
    refreshPending = false
    continuation = undefined
    acknowledgements.clear()
    threads.value = []
    messages.value = []
    calls.value = []
    cursor.value = ''
    thread.value = undefined
    error.value = ''
  }
  watch(
    sessionRevision,
    () => {
      resetHistory()
      lines.value = []
      loading.value = false
    },
    { flush: 'sync' },
  )
  const loadMetadata = async (current: number) => {
    // Names and line labels enrich history; unavailable metadata must not hide it.
    const [, inventory] = await Promise.allSettled([contacts.load(), communicationApi.lines(true)])
    if (current === generation && inventory.status === 'fulfilled')
      lines.value = inventory.value.items
  }

  async function loadThread(id: string, current: number, more: boolean) {
    if (!id) return
    const detail = await communicationApi.thread(id)
    if (current !== generation) return
    const known = new Map(messages.value.map((item) => [item.id, item]))
    const initial = known.size === 0
    const batch: ThreadRefresh = (!more && continuation) || {
      cursor: more ? cursor.value : '',
      incoming: new Map(),
      visited: new Set(),
    }
    if (!more) continuation = undefined

    // Connect new arrivals to retained history before publishing a contiguous timeline.
    for (let pages = 1; ; pages++) {
      batch.visited.add(batch.cursor)
      const { items, nextCursor } = await communicationApi.messages(id, batch.cursor)
      if (current !== generation) return
      const previousSize = batch.incoming.size
      for (const item of items) batch.incoming.set(item.id, item)
      if (nextCursor && (batch.visited.has(nextCursor) || previousSize === batch.incoming.size))
        throw new Error(t('communication.invalidHistoryResponse'))
      batch.cursor = nextCursor
      if (more || initial || !nextCursor || items.some((item) => known.has(item.id))) break
      if (pages >= REFRESH_PAGE_LIMIT) {
        // Resume large bursts on the next poll instead of re-reading the same first pages.
        continuation = batch
        return
      }
    }
    for (const [id, item] of batch.incoming) {
      const previous = known.get(id)
      known.set(id, previous?.read && !item.read ? { ...item, read: true } : item)
    }
    thread.value = detail
    messages.value = [...known.values()].sort(
      (a, b) => Date.parse(a.timestamp) - Date.parse(b.timestamp) || a.id - b.id,
    )
    if (more || initial) cursor.value = batch.cursor
  }

  const load = async (more = false) => {
    if (disposed || (more && (loading.value || !cursor.value))) return
    const current = ++generation
    loading.value = true
    error.value = ''
    try {
      if (!more) void loadMetadata(current)
      if (kind === 'calls') {
        const page = await communicationApi.calls({
          q: search.value,
          missed: missedOnly.value ? 'true' : '',
          cursor: more ? cursor.value : '',
        })
        if (current !== generation) return
        calls.value = more ? [...calls.value, ...page.items] : page.items
        cursor.value = page.nextCursor
      } else if (kind === 'thread') {
        await loadThread(threadID.value, current, more)
      } else {
        const page = await communicationApi.threads({
          q: search.value,
          cursor: more ? cursor.value : '',
        })
        if (current !== generation) return
        threads.value = more ? [...threads.value, ...page.items] : page.items
        cursor.value = page.nextCursor
      }
      if (kind !== 'thread') expanded = more
    } catch (reason) {
      if (current === generation)
        error.value = reason instanceof Error ? reason.message : String(reason)
    } finally {
      if (current === generation) {
        loading.value = false
        if (refreshPending) {
          refreshPending = false
          refreshVisible()
        }
      }
    }
  }
  const deleteCurrent = async (id: string) => {
    const owner = visit
    try {
      if (kind === 'calls') await communicationApi.deleteCall(id)
      else await communicationApi.deleteThread(id)
      if (owner !== visit) return false
      if (kind !== 'thread') await load()
      return true
    } catch (reason) {
      if (owner === visit) error.value = reason instanceof Error ? reason.message : String(reason)
      return false
    }
  }
  const acknowledge = async (id: number) => {
    const thread = threadID.value
    const message = messages.value.find((item) => item.id === id)
    if (
      !thread ||
      !message ||
      message.read ||
      acknowledgements.has(id) ||
      !message.incoming ||
      document.visibilityState !== 'visible'
    )
      return
    const owner = visit
    acknowledgements.add(id)
    try {
      await communicationApi.read(thread, [id])
      const row = messages.value.find((item) => item.id === id)
      if (owner === visit && row) row.read = true
    } catch (reason) {
      if (owner === visit) error.value = reason instanceof Error ? reason.message : String(reason)
    } finally {
      if (owner === visit) acknowledgements.delete(id)
    }
  }
  watch(
    [threadID, search, missedOnly],
    async () => {
      resetHistory()
      const owner = visit
      loading.value = true
      await nextTick()
      if (owner === visit) await load()
    },
    { immediate: true },
  )
  let refreshTimer: ReturnType<typeof setInterval> | undefined
  const refreshVisible = () => {
    if (document.visibilityState !== 'visible' || expanded) return
    if (loading.value) refreshPending = true
    else void load()
  }
  onMounted(() => {
    window.addEventListener('sigmo:communication-changed', refreshVisible)
    document.addEventListener('visibilitychange', refreshVisible)
    refreshTimer = setInterval(refreshVisible, 15_000)
  })
  onBeforeUnmount(() => {
    disposed = true
    resetHistory()
    clearInterval(refreshTimer)
    window.removeEventListener('sigmo:communication-changed', refreshVisible)
    document.removeEventListener('visibilitychange', refreshVisible)
  })
  return {
    lines,
    search,
    loading,
    error,
    cursor,
    threads,
    visibleThreads,
    unreadOnly,
    messages,
    visibleCalls,
    missedOnly,
    threadID,
    participant,
    participantLabel: computed(() =>
      formatNumber(participant.value, thread.value?.latestMessage.profileId),
    ),
    originalModemID: computed(() => thread.value?.latestMessage.modemId ?? ''),
    load,
    deleteCurrent,
    acknowledge,
    formatNumber,
    sourceLabel: (profileID: string, label = '') => {
      const line = sourceLine(profileID)
      return label || line?.label || formatPhoneDisplay(line?.number ?? '') || profileID
    },
    sourceLine,
    lineDeleted: (id: string) =>
      ['deleted', 'assigned'].includes(sourceLine(id)?.deletionState ?? ''),
    match: contacts.match,
  }
}

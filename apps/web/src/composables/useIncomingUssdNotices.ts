import { ref, watch } from 'vue'

import { useUssdApi } from '@/apis/ussd'
import { sessionRevision } from '@/lib/authSession'
import type { UssdNotice } from '@/types/ussd'

/** Keeps the selected modem and SIM's incoming prompts in sync while the view is mounted. */
export function useIncomingUssdNotices(line: {
  readonly modemId: string
  readonly profileId: string
}) {
  const api = useUssdApi()
  const notices = ref<UssdNotice[]>([])
  const drafts = ref<Record<string, string>>({})
  const sending = ref<string>()
  let replyRevision = 0
  watch(
    [() => line.modemId, () => line.profileId, sessionRevision],
    ([id, profile], _, cleanup) => {
      notices.value = []
      drafts.value = {}
      sending.value = undefined
      if (!id || !profile) return
      const controller = new AbortController()
      let timer: ReturnType<typeof setTimeout>
      cleanup(() => {
        controller.abort()
        clearTimeout(timer)
      })
      const poll = async () => {
        const revision = replyRevision
        try {
          const result = await api.incoming(id, controller.signal)
          if (!controller.signal.aborted && revision === replyRevision) {
            notices.value = result.filter((notice) => notice.profileId === profile)
            for (const key of Object.keys(drafts.value)) {
              if (!notices.value.some((notice) => notice.id === key && notice.replyAllowed))
                delete drafts.value[key]
            }
          }
        } catch {
          if (!controller.signal.aborted && revision === replyRevision) notices.value = []
        } finally {
          if (!controller.signal.aborted) timer = setTimeout(poll, 5000)
        }
      }
      void poll()
    },
    { immediate: true },
  )

  const respond = async (notice: UssdNotice) => {
    const code = drafts.value[notice.id]?.trim()
    if (!code || sending.value) return
    sending.value = notice.id
    try {
      await api.respond(line.modemId, notice.id, code)
      if (sending.value !== notice.id) return
      // A GET started before the reply may still advertise this prompt as open.
      replyRevision++
      notices.value = notices.value.map((n) =>
        n.id === notice.id ? { ...n, replyAllowed: false } : n,
      )
      delete drafts.value[notice.id]
    } catch {
      // The shared API client displays the error. The next poll reconciles the prompt.
    } finally {
      if (sending.value === notice.id) sending.value = undefined
    }
  }

  return { notices, drafts, sending, respond }
}

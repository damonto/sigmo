import { ref, shallowRef, watch } from 'vue'

import { useEsimApi } from '@/apis/esim'
import { sessionRevision } from '@/lib/authSession'
import type { EsimDownloadRecord } from '@/types/esim'

/** Loads the current profile's download information while its details are open. */
export function useEsimDownloadRecord(iccid: () => string) {
  const { getDownloadRecord } = useEsimApi()
  const record = shallowRef<EsimDownloadRecord | null>()
  const failed = ref(false)
  const attempt = ref(0)
  watch(
    [iccid, sessionRevision, attempt],
    async ([id], _, onCleanup) => {
      const controller = new AbortController()
      onCleanup(() => controller.abort())
      record.value = undefined
      failed.value = false
      try {
        const value = id ? await getDownloadRecord(id, controller.signal) : null
        if (!controller.signal.aborted) record.value = value
      } catch {
        if (!controller.signal.aborted) failed.value = true
      }
    },
    { immediate: true },
  )
  return {
    record,
    failed,
    retry: () => {
      attempt.value++
    },
  }
}

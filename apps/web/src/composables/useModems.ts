import { computed, getCurrentScope, onScopeDispose, ref, shallowRef, watch } from 'vue'

import { useModemApi } from '@/apis/modem'
import { createSIMKindRetry } from '@/composables/simKindRetry'
import { useAppUpdate } from '@/composables/useAppUpdate'
import { sessionRevision } from '@/lib/authSession'
import { SIM_KIND, type Modem } from '@/types/modem'

// Global modems state
const modems = ref<Modem[]>([])
const pendingRequest = shallowRef<{ revision: number; done: Promise<void> }>()
const simKindRetry = createSIMKindRetry()
const modemApi = useModemApi()
const { updating } = useAppUpdate()
let consumers = 0

const scheduleSIMKindRetry = () => {
  const pending =
    consumers > 0 &&
    !updating.value &&
    modems.value.some((modem) => modem.switching || modem.simKind === SIM_KIND.unknown)
  simKindRetry.schedule(pending, () => {
    // Retain cached inventory after background failures and let the next retry run.
    void loadModems(true).catch(() => undefined)
  })
}

watch(
  sessionRevision,
  () => {
    simKindRetry.reset()
    pendingRequest.value = undefined
    modems.value = []
  },
  { flush: 'sync' },
)

const loadModems = (quiet = false): Promise<void> => {
  const revision = sessionRevision()
  if (updating.value) return Promise.resolve()
  if (pendingRequest.value?.revision === revision) return pendingRequest.value.done
  const done = modemApi
    .getModems({ quiet })
    .then((data) => {
      if (pendingRequest.value?.done === done && revision === sessionRevision() && data)
        modems.value = data
    })
    .finally(() => {
      if (pendingRequest.value?.done === done) {
        pendingRequest.value = undefined
        scheduleSIMKindRetry()
      }
    })
  pendingRequest.value = { revision, done }
  return done
}

const fetchModems = () => {
  simKindRetry.reset()
  return loadModems()
}

/** Refreshes the list after a mutation and discards earlier list requests. */
export const refreshModemList = (): Promise<void> => {
  pendingRequest.value = undefined
  return fetchModems()
}

/**
 * Modem management composable
 * Error handling is centralized in lib/fetch.ts
 */
export const useModems = () => {
  if (getCurrentScope()) {
    consumers++
    if (consumers === 1) scheduleSIMKindRetry()
    watch(updating, scheduleSIMKindRetry, { flush: 'sync' })
    onScopeDispose(() => {
      consumers--
      if (consumers === 0) simKindRetry.reset()
    })
  }

  /**
   * Get modem by ID
   */
  const getModemById = (id: string) => modems.value.find((modem) => modem.id === id) ?? null

  /**
   * Computed properties
   */
  const isLoading = computed(() => pendingRequest.value !== undefined)

  return {
    // State
    modems,
    isLoading,

    // Actions
    fetchModems,
    getModemById,
  }
}

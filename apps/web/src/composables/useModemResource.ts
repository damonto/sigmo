import { computed, ref, shallowRef, watch, type ComputedRef, type Ref } from 'vue'

import { useModemApi } from '@/apis/modem'
import { sessionRevision } from '@/lib/authSession'
import { createSIMKindRetry } from '@/composables/simKindRetry'
import { SIM_KIND, type Modem } from '@/types/modem'
import type { Reminder } from '@/types/reminder'

interface ModemResourceState {
  modem: Ref<Modem | null>
  isLoading: Ref<boolean>
  error: Ref<string | null>
  load: () => Promise<void>
  refresh: () => Promise<void>
  invalidate: () => Promise<void>
  retain: () => void
  release: () => void
}

const resources = new Map<string, ModemResourceState>()
watch(sessionRevision, () => resources.clear(), { flush: 'sync' })

const usableModemID = (value: string) => {
  const id = value.trim()
  return id && id !== 'unknown' ? id : ''
}

const createResource = (
  id: string,
  modemApi: ReturnType<typeof useModemApi>,
): ModemResourceState => {
  const modem = ref<Modem | null>(null)
  const isLoading = ref(false)
  const error = ref<string | null>(null)
  let loaded = false
  let invalidated = false
  let request: Promise<void> | null = null
  let consumers = 0
  const simKindRetry = createSIMKindRetry()

  const scheduleSIMKindRetry = () => {
    const pending =
      consumers > 0 &&
      (modem.value?.switching === true || modem.value?.simKind === SIM_KIND.unknown)
    simKindRetry.schedule(pending, () => void load('retry'))
  }

  async function readSnapshot(revision: number) {
    try {
      const data = await modemApi.getModem(id)
      if (revision !== sessionRevision() || invalidated) return
      modem.value = data ?? null
      loaded = true
    } catch (err) {
      if (revision !== sessionRevision() || invalidated) return
      loaded = false
      error.value = err instanceof Error ? err.message : 'Load modem failed'
    }
  }

  async function readUntilCurrent(revision: number) {
    try {
      do {
        invalidated = false
        error.value = null
        await readSnapshot(revision)
      } while (invalidated && revision === sessionRevision())
    } finally {
      request = null
      isLoading.value = false
      if (revision === sessionRevision()) scheduleSIMKindRetry()
    }
  }

  function load(reason: 'initial' | 'retry' | 'refresh' | 'invalidate') {
    if (reason === 'refresh' || reason === 'invalidate') simKindRetry.reset()
    if (request) {
      // Only a write requires another read after the shared request settles.
      if (reason === 'invalidate') invalidated = true
      return request
    }
    if (reason === 'initial' && loaded) return Promise.resolve()
    isLoading.value = true
    request = readUntilCurrent(sessionRevision())
    return request
  }

  return {
    modem,
    isLoading,
    error,
    load: () => load('initial'),
    refresh: () => load('refresh'),
    invalidate: () => load('invalidate'),
    retain: () => {
      consumers++
      if (consumers === 1) scheduleSIMKindRetry()
    },
    release: () => {
      if (consumers === 0) return
      consumers--
      if (consumers === 0) simKindRetry.reset()
    },
  }
}

const resourceFor = (id: string, modemApi: ReturnType<typeof useModemApi>) => {
  const existing = resources.get(id)
  if (existing) return existing

  const resource = createResource(id, modemApi)
  resources.set(id, resource)
  return resource
}

/** Refreshes an affected device even after its original view has been rebound. */
export const invalidateModemResource = (id: string): Promise<void> =>
  resourceFor(id, useModemApi()).invalidate()

/**
 * Shares reads for one device and login. Invalidate after writes to discard stale reads.
 */
export const useModemResource = (modemId: ComputedRef<string>, refreshOnVisit = false) => {
  const modemApi = useModemApi()
  const current = shallowRef<ModemResourceState | null>(null)

  watch(
    [modemId, sessionRevision],
    ([value], _previous, onCleanup) => {
      const id = usableModemID(value)
      if (!id) {
        current.value = null
        return
      }

      current.value = resourceFor(id, modemApi)
      current.value.retain()
      onCleanup(current.value.release)
      if (refreshOnVisit) void current.value.refresh()
      else void current.value.load()
    },
    { immediate: true, flush: 'sync' },
  )

  function setPhysicalReminder(iccid: string, reminder?: Reminder) {
    const resource = current.value
    const snapshot = resource?.modem.value
    if (!resource || snapshot?.simKind !== SIM_KIND.physical || snapshot.sim.identifier !== iccid)
      return
    resource.modem.value = { ...snapshot, sim: { ...snapshot.sim, reminder } }
    if (resource.isLoading.value) void resource.invalidate()
  }

  const refresh = async () => {
    await current.value?.refresh()
  }

  return {
    modem: computed(() => current.value?.modem.value ?? null),
    isLoading: computed(() => current.value?.isLoading.value ?? false),
    error: computed(() => current.value?.error.value ?? null),
    refresh,
    setPhysicalReminder,
    invalidate: async () => {
      await current.value?.invalidate()
    },
  }
}

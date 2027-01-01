import { computed, ref, shallowRef, watch, type Ref } from 'vue'

import { sessionRevision } from '@/lib/authSession'
import { useEsimApi } from '@/apis/esim'
import type { EsimDiscoverItem, EsimInstallPayload, EsimTarget } from '@/types/esim'

interface Options {
  modemId: Readonly<Ref<string>>
  installDialogOpen: Ref<boolean>
  captureTarget: (seId: string) => EsimTarget | undefined
  startDownload: (payload: EsimInstallPayload, isTargetCurrent: () => boolean) => void
}

/** Starts a download from the event selected for the original secure element. */
export function useEsimDiscover({
  modemId,
  installDialogOpen,
  captureTarget,
  startDownload,
}: Options) {
  const esimApi = useEsimApi()

  const discoverDialogOpen = ref(false)
  const discoverOptions = ref<EsimDiscoverItem[]>([])
  const selectedDiscoverIndex = ref<number>()
  const isDiscoverLoading = ref(false)
  const discoverTarget = shallowRef<EsimTarget>()

  const selectedDownload = computed<EsimInstallPayload | undefined>(() => {
    const index = selectedDiscoverIndex.value
    const target = discoverTarget.value
    if (index === undefined || !target?.isCurrent()) return
    const entry = discoverOptions.value[index]
    if (!entry?.address.trim()) return
    return {
      seId: target.seId,
      smdp: entry.address,
      activationCode: entry.eventId,
      confirmationCode: '',
    }
  })
  const hasDiscoverSelection = computed(() => selectedDownload.value !== undefined)

  let generation = 0
  let restoreInstallDialog = false

  const openDiscoverDialog = async (seId: string) => {
    const targetId = modemId.value
    if (!targetId || targetId === 'unknown' || discoverDialogOpen.value) return
    const target = captureTarget(seId)
    if (!target) return
    const current = ++generation
    restoreInstallDialog = true
    installDialogOpen.value = false
    discoverDialogOpen.value = true
    discoverTarget.value = target
    isDiscoverLoading.value = true
    try {
      const data = await esimApi.discoverEsims(targetId, target.seId)
      if (current !== generation || !discoverDialogOpen.value) return
      discoverOptions.value = data ?? []
    } catch {
      if (current === generation) discoverDialogOpen.value = false
    } finally {
      if (current === generation) isDiscoverLoading.value = false
    }
  }

  const confirmDiscoverSelection = () => {
    const payload = selectedDownload.value
    const target = discoverTarget.value
    if (!payload || !target) return
    restoreInstallDialog = false
    discoverDialogOpen.value = false
    startDownload(payload, target.isCurrent)
  }

  watch(
    discoverDialogOpen,
    (open) => {
      if (open) return
      generation++
      isDiscoverLoading.value = false
      discoverOptions.value = []
      selectedDiscoverIndex.value = undefined
      discoverTarget.value = undefined
      if (restoreInstallDialog) installDialogOpen.value = true
      restoreInstallDialog = false
    },
    { flush: 'sync' },
  )

  watch(
    [modemId, sessionRevision],
    () => {
      restoreInstallDialog = false
      discoverDialogOpen.value = false
    },
    { flush: 'sync' },
  )

  return {
    discoverDialogOpen,
    discoverOptions,
    selectedDiscoverIndex,
    isDiscoverLoading,
    hasDiscoverSelection,
    openDiscoverDialog,
    confirmDiscoverSelection,
  }
}

import { computed, ref, watch, type Ref } from 'vue'

import { sessionRevision } from '@/lib/authSession'
import { useEsimApi } from '@/apis/esim'
import type { EsimDiscoverItem, EsimInstallPayload } from '@/types/esim'

interface Options {
  modemId: Readonly<Ref<string>>
  installDialogOpen: Ref<boolean>
  hasSecureElement: (seId: string) => boolean
  startDownload: (payload: EsimInstallPayload) => void
}

/** Starts a download from the event selected for the original secure element. */
export function useEsimDiscover({ modemId, installDialogOpen, hasSecureElement, startDownload }: Options) {
  const esimApi = useEsimApi()

  const discoverDialogOpen = ref(false)
  const discoverOptions = ref<EsimDiscoverItem[]>([])
  const selectedDiscoverIndex = ref<number>()
  const isDiscoverLoading = ref(false)
  const discoverSEID = ref('')

  const selectedDownload = computed<EsimInstallPayload | undefined>(() => {
    const index = selectedDiscoverIndex.value
    const seId = discoverSEID.value
    if (index === undefined || !hasSecureElement(seId)) return
    const entry = discoverOptions.value[index]
    if (!entry?.address.trim()) return
    return { seId, smdp: entry.address, activationCode: entry.eventId, confirmationCode: '' }
  })
  const hasDiscoverSelection = computed(() => selectedDownload.value !== undefined)

  let generation = 0
  let restoreInstallDialog = false

  const openDiscoverDialog = async (seId: string) => {
    const targetId = modemId.value
    if (!targetId || targetId === 'unknown') return
    if (!hasSecureElement(seId) || discoverDialogOpen.value) return
    const current = ++generation
    restoreInstallDialog = true
    installDialogOpen.value = false
    discoverDialogOpen.value = true
    discoverSEID.value = seId
    isDiscoverLoading.value = true
    try {
      const data = await esimApi.discoverEsims(targetId, seId)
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
    if (!payload) return
    restoreInstallDialog = false
    discoverDialogOpen.value = false
    startDownload(payload)
  }

  watch(
    discoverDialogOpen,
    (open) => {
      if (open) return
      generation++
      isDiscoverLoading.value = false
      discoverOptions.value = []
      selectedDiscoverIndex.value = undefined
      discoverSEID.value = ''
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

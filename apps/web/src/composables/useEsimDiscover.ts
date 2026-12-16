import { computed, ref, watch, type ComputedRef, type Ref } from 'vue'

import { sessionRevision } from '@/lib/authSession'
import { useEsimApi } from '@/apis/esim'
import type { EsimDiscoverItem } from '@/types/esim'

type Options = {
  modemId: ComputedRef<string> | Ref<string>
  installDialogOpen: Ref<boolean>
  applyDiscoverAddress: (address: string, seId: string) => void
}

export const useEsimDiscover = ({ modemId, installDialogOpen, applyDiscoverAddress }: Options) => {
  const esimApi = useEsimApi()

  const discoverDialogOpen = ref(false)
  const discoverOptions = ref<EsimDiscoverItem[]>([])
  const selectedDiscoverAddress = ref('')
  const isDiscoverLoading = ref(false)
  const restoreInstallDialog = ref(false)
  const discoverSEID = ref('')

  const hasDiscoverOptions = computed(() => discoverOptions.value.length > 0)
  const hasDiscoverSelection = computed(() => selectedDiscoverAddress.value.trim().length > 0)

  let generation = 0
  const resetDiscoverState = () => {
    discoverOptions.value = []
    selectedDiscoverAddress.value = ''
  }

  const openDiscoverDialog = async (seId: string) => {
    const targetId = modemId.value
    if (!targetId || targetId === 'unknown') return
    if (!seId.trim()) return
    if (isDiscoverLoading.value) return
    const current = ++generation
    restoreInstallDialog.value = true
    installDialogOpen.value = false
    discoverDialogOpen.value = true
    resetDiscoverState()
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
    const address = selectedDiscoverAddress.value.trim()
    if (!address) return
    restoreInstallDialog.value = false
    applyDiscoverAddress(address, discoverSEID.value)
    discoverDialogOpen.value = false
  }

  watch(discoverDialogOpen, (value) => {
    if (!value) {
      selectedDiscoverAddress.value = ''
      if (restoreInstallDialog.value) {
        installDialogOpen.value = true
        restoreInstallDialog.value = false
      }
      discoverSEID.value = ''
    }
  })

  watch(
    [modemId, sessionRevision],
    () => {
      generation++
      isDiscoverLoading.value = false
      discoverDialogOpen.value = false
      restoreInstallDialog.value = false
      discoverSEID.value = ''
      resetDiscoverState()
    },
    { flush: 'sync' },
  )

  return {
    discoverDialogOpen,
    discoverOptions,
    selectedDiscoverAddress,
    isDiscoverLoading,
    hasDiscoverOptions,
    hasDiscoverSelection,
    openDiscoverDialog,
    confirmDiscoverSelection,
  }
}

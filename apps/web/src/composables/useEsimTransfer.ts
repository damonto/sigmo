import { computed, onBeforeUnmount, ref, shallowRef, watch, type Ref } from 'vue'

import { useEsimApi } from '@/apis/esim'
import {
  TRANSFER_STAGE,
  TRANSFER_STATE,
  transferStages,
  type EsimTransferState,
} from '@/constants/esimTransfer'
import {
  useEsimTransferSession,
  type TransferDevices,
  type TransferUserInput,
} from '@/composables/useEsimTransferSession'
import { sessionRevision } from '@/lib/authSession'
import type {
  EsimDownloadPreview,
  EsimTransferProfile,
  EsimTransferSource,
  EsimTransferWebsheet,
} from '@/types/esim'

interface Options {
  isTargetCurrent?: (seId: string) => boolean
  onSettled?: (devices: TransferDevices) => void
}

export type TransferStatus = {
  state: EsimTransferState
  stage: string
  progress: number
  errorMessage: string
}

const RESET_TRANSFER = 'reset'
const WEBSHEET_CLOSED = 'websheet_closed'

export type TransferEvent =
  | { type: typeof RESET_TRANSFER | typeof WEBSHEET_CLOSED }
  | { type: typeof TRANSFER_STATE.progress; stage?: string }
  | { type: typeof TRANSFER_STATE.error; message: string }
  | {
      type: Exclude<
        EsimTransferState,
        typeof TRANSFER_STATE.idle | typeof TRANSFER_STATE.progress | typeof TRANSFER_STATE.error
      >
    }

const initialTransferStatus = (): TransferStatus => ({
  state: TRANSFER_STATE.idle,
  stage: '',
  progress: 0,
  errorMessage: '',
})

export const reduceEsimTransferStatus = (
  current: TransferStatus,
  event: TransferEvent,
): TransferStatus => {
  switch (event.type) {
    case RESET_TRANSFER:
      return initialTransferStatus()
    case TRANSFER_STATE.loadingSources:
      return { ...initialTransferStatus(), state: event.type }
    case TRANSFER_STATE.loadingProfiles:
    case TRANSFER_STATE.ready:
      return { ...current, state: event.type, errorMessage: '' }
    case TRANSFER_STATE.connecting:
      return {
        ...current,
        state: event.type,
        stage: TRANSFER_STAGE.preparing,
        progress: progressForStage(TRANSFER_STAGE.preparing, 0),
        errorMessage: '',
      }
    case TRANSFER_STATE.progress: {
      const stage = event.stage ?? current.stage
      return {
        ...current,
        state:
          current.state === TRANSFER_STATE.websheet
            ? TRANSFER_STATE.websheet
            : TRANSFER_STATE.progress,
        stage,
        progress: progressForStage(stage, current.progress),
      }
    }
    case TRANSFER_STATE.userInput:
    case TRANSFER_STATE.sourceDeletion:
    case TRANSFER_STATE.websheet:
      return { ...current, state: event.type }
    case WEBSHEET_CLOSED:
      return current.state === TRANSFER_STATE.websheet
        ? { ...current, state: TRANSFER_STATE.progress }
        : current
    case TRANSFER_STATE.completed:
      return { ...current, state: TRANSFER_STATE.completed, progress: 100, errorMessage: '' }
    case TRANSFER_STATE.error:
      if (
        current.state === TRANSFER_STATE.completed ||
        current.state === TRANSFER_STATE.error ||
        current.state === TRANSFER_STATE.idle
      ) {
        return current
      }
      return { ...current, state: TRANSFER_STATE.error, errorMessage: event.message }
  }
}

const progressForStage = (stage: string, current: number) =>
  transferStages.get(stage)?.progress ?? current

/** Binds discovery, prompts and terminal results to the originating device and login. */
export const useEsimTransfer = (modemId: Readonly<Ref<string>>, options?: Options) => {
  const esimApi = useEsimApi()
  const status = shallowRef(initialTransferStatus())
  const state = computed(() => status.value.state)
  const stage = computed(() => status.value.stage)
  const progress = computed(() => status.value.progress)
  const errorMessage = computed(() => status.value.errorMessage)
  const ccidError = ref('')
  const remote = ref(false)
  const sources = ref<EsimTransferSource[]>([])
  const profiles = ref<EsimTransferProfile[]>([])
  const selectedSource = ref<EsimTransferSource | null>(null)
  const selectedProfile = ref<EsimTransferProfile | null>(null)
  const sourceImei = ref('')
  const userInput = ref<TransferUserInput | null>(null)
  const userInputResponse = ref('')
  const sourceDeletionICCID = ref('')
  const previewProfile = ref<EsimDownloadPreview | null>(null)
  const recordNotSaved = ref(false)
  const carrierWebsheet = ref<EsimTransferWebsheet | null>(null)
  // Navigation and newer reads invalidate earlier discovery responses.
  let readRevision = 0

  const isCurrentRead = (revision: number, targetId: string) =>
    revision === readRevision && targetId === modemId.value

  const hasSources = computed(() => sources.value.length > 0)
  const downloadedName = computed(() => {
    const profile = previewProfile.value
    return (
      profile?.profileName ||
      profile?.serviceProviderName ||
      profile?.profileNickname ||
      selectedProfile.value?.name ||
      ''
    )
  })
  const needsSourceImei = computed(() => selectedSource.value?.requiresSourceImei ?? false)
  const canStartTransfer = computed(() => {
    if (
      state.value !== TRANSFER_STATE.ready ||
      remote.value ||
      !selectedSource.value ||
      !selectedProfile.value?.supported
    )
      return false
    if (!needsSourceImei.value) return true
    return sourceImei.value.trim().length > 0
  })

  const resetSelection = () => {
    profiles.value = []
    selectedProfile.value = null
    userInput.value = null
    userInputResponse.value = ''
    sourceDeletionICCID.value = ''
    previewProfile.value = null
    recordNotSaved.value = false
    carrierWebsheet.value = null
  }

  const applyTransferEvent = (event: TransferEvent) => {
    status.value = reduceEsimTransferStatus(status.value, event)
  }

  const resetAll = () => {
    readRevision++
    remote.value = false
    ccidError.value = ''
    sources.value = []
    selectedSource.value = null
    sourceImei.value = ''
    resetSelection()
    applyTransferEvent({ type: RESET_TRANSFER })
  }

  const session = useEsimTransferSession({
    isTargetCurrent: options?.isTargetCurrent,
    onSettled: options?.onSettled,
    onSourceSelected: (profile) => {
      selectedProfile.value = profile
      applyTransferEvent({ type: TRANSFER_STATE.progress, stage: TRANSFER_STAGE.preparing })
    },
    onProgress: (nextStage) => {
      applyTransferEvent({ type: TRANSFER_STATE.progress, stage: nextStage })
    },
    onPreview: (profile) => {
      previewProfile.value = profile
      applyTransferEvent({ type: TRANSFER_STATE.progress })
    },
    onUserInput: (input) => {
      userInput.value = input
      userInputResponse.value = ''
      applyTransferEvent({ type: TRANSFER_STATE.userInput })
    },
    onSourceDeletion: (iccid) => {
      sourceDeletionICCID.value = iccid
      applyTransferEvent({ type: TRANSFER_STATE.sourceDeletion })
    },
    onWebsheet: (websheet) => {
      carrierWebsheet.value = websheet
      applyTransferEvent({ type: TRANSFER_STATE.websheet })
    },
    onCompleted: (unsaved) => {
      recordNotSaved.value = unsaved
      applyTransferEvent({ type: TRANSFER_STATE.completed })
    },
    onError: (message, unsaved) => {
      recordNotSaved.value = unsaved === true
      applyTransferEvent({ type: TRANSFER_STATE.error, message })
    },
  })

  const loadSources = async () => {
    const targetId = modemId.value
    if (!targetId || targetId === 'unknown') return
    session.close()
    resetAll()
    const revision = readRevision
    applyTransferEvent({ type: TRANSFER_STATE.loadingSources })
    try {
      const data = await esimApi.getTransferSources(targetId)
      if (!isCurrentRead(revision, targetId)) return
      sources.value = data?.sources ?? []
      ccidError.value = data?.ccidError ?? ''
      applyTransferEvent({ type: TRANSFER_STATE.ready })
    } catch (err) {
      if (!isCurrentRead(revision, targetId)) return
      applyTransferEvent({
        type: TRANSFER_STATE.error,
        message: err instanceof Error ? err.message : '',
      })
    }
  }

  const selectSource = (source: EsimTransferSource) => {
    if (remote.value) return
    readRevision++
    selectedSource.value = source
    sourceImei.value = source.requiresSourceImei && modemId.value !== 'unknown' ? modemId.value : ''
    resetSelection()
  }

  const loadProfiles = async () => {
    if (remote.value) return
    const targetId = modemId.value
    const source = selectedSource.value
    if (!targetId || targetId === 'unknown' || !source) return
    const revision = ++readRevision
    applyTransferEvent({ type: TRANSFER_STATE.loadingProfiles })
    resetSelection()
    try {
      const data = await esimApi.getTransferProfiles(targetId, {
        sourceType: source.type,
        sourceId: source.id,
        sourceImei: sourceImei.value.trim(),
      })
      if (!isCurrentRead(revision, targetId)) return
      profiles.value = (data ?? []).filter((profile) => profile.supported === true)
      applyTransferEvent({ type: TRANSFER_STATE.ready })
    } catch (err) {
      if (!isCurrentRead(revision, targetId)) return
      applyTransferEvent({
        type: TRANSFER_STATE.error,
        message: err instanceof Error ? err.message : '',
      })
    }
  }

  const startTransfer = (seId: string) => {
    if (!canStartTransfer.value) return
    const targetId = modemId.value
    const source = selectedSource.value
    const profile = selectedProfile.value
    if (!targetId || targetId === 'unknown' || !seId.trim() || !source || !profile?.supported)
      return
    readRevision++
    session.close()
    applyTransferEvent({ type: TRANSFER_STATE.connecting })
    previewProfile.value = null
    session.start(targetId, {
      seId: seId.trim(),
      sourceType: source.type,
      sourceId: source.id,
      profileId: profile.id,
      sourceImei: sourceImei.value.trim(),
    })
  }

  const connectRemote = (seId: string, address: string) => {
    resetAll()
    remote.value = true
    applyTransferEvent({
      type: TRANSFER_STATE.progress,
      stage: TRANSFER_STAGE.waitingAuthorization,
    })
    session.connectRemote(modemId.value, seId, address.trim())
  }

  const submitUserInput = (accept: boolean) => {
    if (session.submitUserInput(accept, userInputResponse.value.trim()))
      applyTransferEvent({ type: TRANSFER_STATE.progress })
  }

  const confirmSourceDeletion = (accept: boolean) => {
    if (session.confirmSourceDeletion(accept)) applyTransferEvent({ type: TRANSFER_STATE.progress })
  }

  const completeWebsheet = () => {
    carrierWebsheet.value = null
    applyTransferEvent({ type: WEBSHEET_CLOSED })
  }

  const cancelTransfer = () => {
    session.cancel()
    resetAll()
  }

  watch(
    [modemId, sessionRevision],
    () => {
      session.close()
      resetAll()
    },
    { flush: 'sync' },
  )

  onBeforeUnmount(() => {
    readRevision++
    session.close()
  })

  return {
    state,
    stage,
    progress,
    errorMessage,
    ccidError,
    sources,
    profiles,
    selectedSource,
    selectedProfile,
    sourceImei,
    userInput,
    userInputResponse,
    sourceDeletionICCID,
    previewProfile,
    recordNotSaved,
    carrierWebsheet,
    hasSources,
    downloadedName,
    needsSourceImei,
    canStartTransfer,
    remote,
    connectRemote,
    loadSources,
    selectSource,
    loadProfiles,
    startTransfer,
    submitUserInput,
    confirmSourceDeletion,
    completeWebsheet,
    cancelTransfer,
    resetAll,
  }
}

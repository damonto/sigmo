import { computed, onBeforeUnmount, ref, watch, type Ref } from 'vue'

import { DOWNLOAD_STATE } from '@/constants/esimDownload'
import { ESIM_DOWNLOAD_STAGE, ESIM_MESSAGE } from '@/constants/esimProtocol'
import { sessionRevision } from '@/lib/authSession'
import { resolveAPIWebSocketURL } from '@/lib/apiUrl'
import {
  parseEsimDownloadMessage,
  type EsimDownloadMessage,
  type EsimDownloadPreview,
  type EsimInstallPayload,
} from '@/types/esim'

export type EsimDownloadState = (typeof DOWNLOAD_STATE)[keyof typeof DOWNLOAD_STATE]

export type EsimDownloadStage = 'initializing' | 'connecting' | 'installing' | ''

type DownloadErrorType = 'none' | 'failed' | 'disconnected' | 'targetChanged'

type DownloadCommand =
  | ({ type: typeof ESIM_MESSAGE.start } & EsimInstallPayload)
  | { type: typeof ESIM_MESSAGE.confirm; accept: boolean }
  | { type: typeof ESIM_MESSAGE.confirmationCode; code: string }
  | { type: typeof ESIM_MESSAGE.cancel }

type Options = {
  onCompleted?: (modemId: string) => void
}

const downloadStages = new Map<string, EsimDownloadStage>([
  [ESIM_DOWNLOAD_STAGE.authenticatingClient, 'initializing'],
  [ESIM_DOWNLOAD_STAGE.authenticatingServer, 'connecting'],
  [ESIM_DOWNLOAD_STAGE.installing, 'installing'],
])

const progressSteps: Record<Exclude<EsimDownloadStage, ''>, number> = {
  initializing: 10,
  connecting: 40,
  installing: 40,
}

const installingCeiling = 90
const installingTickMs = 400
const installingStep = 2
const compactEsimValue = (value: string) => value.replace(/\s+/g, '')

const normalizeInstallPayload = (payload: EsimInstallPayload): EsimInstallPayload => ({
  seId: payload.seId.trim(),
  smdp: compactEsimValue(payload.smdp),
  activationCode: compactEsimValue(payload.activationCode),
  confirmationCode: payload.confirmationCode.trim(),
})

/** Manages one download and checks the chosen card when the socket opens. */
export const useEsimDownload = (modemId: Ref<string>, options?: Options) => {
  const downloadState = ref<EsimDownloadState>(DOWNLOAD_STATE.idle)
  const downloadStage = ref<EsimDownloadStage>('')
  const progress = ref(0)
  const errorType = ref<DownloadErrorType>('none')
  const errorMessage = ref('')
  const notificationPending = ref(false)
  const recordNotSaved = ref(false)
  const previewProfile = ref<EsimDownloadPreview | null>(null)

  let ws: WebSocket | null = null
  let installingTimer: number | null = null

  const isActive = computed(() => {
    const state = downloadState.value
    return (
      state !== DOWNLOAD_STATE.idle &&
      state !== DOWNLOAD_STATE.completed &&
      state !== DOWNLOAD_STATE.error
    )
  })

  const downloadedName = computed(() => {
    const profile = previewProfile.value
    return profile?.profileName || profile?.serviceProviderName || profile?.profileNickname || ''
  })

  const resetState = () => {
    downloadState.value = DOWNLOAD_STATE.idle
    downloadStage.value = ''
    progress.value = 0
    errorType.value = 'none'
    errorMessage.value = ''
    notificationPending.value = false
    recordNotSaved.value = false
    previewProfile.value = null
  }

  const stopInstallingTimer = () => {
    if (installingTimer === null) return
    window.clearInterval(installingTimer)
    installingTimer = null
  }

  const closeWebSocket = () => {
    stopInstallingTimer()
    const previous = ws
    ws = null
    previous?.close()
  }

  const setProgress = (value: number) => {
    progress.value = Math.min(Math.max(value, 0), 100)
  }

  const setStage = (stage: EsimDownloadStage) => {
    if (stage === '') return
    if (downloadStage.value === stage) return
    downloadStage.value = stage
    stopInstallingTimer()

    setProgress(progressSteps[stage] ?? progress.value)
    if (stage === 'installing') {
      installingTimer = window.setInterval(() => {
        if (progress.value >= installingCeiling) {
          stopInstallingTimer()
          return
        }
        setProgress(Math.min(progress.value + installingStep, installingCeiling))
      }, installingTickMs)
    }
  }

  const sendMessage = (payload: DownloadCommand) => {
    if (ws?.readyState !== WebSocket.OPEN) return false
    try {
      ws.send(JSON.stringify(payload))
      return true
    } catch {
      return false
    }
  }

  const buildWsUrl = (id: string) => {
    return resolveAPIWebSocketURL(`modems/${id}/esim-downloads/sessions`)
  }

  const failDownload = (type: Exclude<DownloadErrorType, 'none'>, message = '') => {
    closeWebSocket()
    errorType.value = type
    errorMessage.value = message
    downloadState.value = DOWNLOAD_STATE.error
  }

  const handleServerMessage = (message: EsimDownloadMessage) => {
    if (!isActive.value) return
    switch (message.type) {
      case ESIM_MESSAGE.progress: {
        if (
          downloadState.value === DOWNLOAD_STATE.preview ||
          downloadState.value === DOWNLOAD_STATE.confirmation
        )
          return
        const nextStage = downloadStages.get(message.stage ?? '')
        if (nextStage) {
          downloadState.value = DOWNLOAD_STATE.progress
          setStage(nextStage)
        }
        return
      }
      case ESIM_MESSAGE.preview:
        previewProfile.value = message.profile
        downloadState.value = DOWNLOAD_STATE.preview
        stopInstallingTimer()
        return
      case ESIM_MESSAGE.confirmationCodeRequired:
        downloadState.value = DOWNLOAD_STATE.confirmation
        stopInstallingTimer()
        return
      case ESIM_MESSAGE.completed: {
        // A synchronous result observer can switch modems, log out, or start another download.
        const completedModemId = modemId.value
        const revision = sessionRevision()
        closeWebSocket()
        notificationPending.value = message.notificationPending === true
        recordNotSaved.value = message.recordNotSaved === true
        setProgress(100)
        downloadState.value = DOWNLOAD_STATE.completed
        if (sessionRevision() === revision) options?.onCompleted?.(completedModemId)
        return
      }
      case ESIM_MESSAGE.error:
        recordNotSaved.value = message.recordNotSaved === true
        failDownload('failed', message.message?.trim())
        return
    }
  }

  const startDownload = (payload: EsimInstallPayload, isTargetCurrent: () => boolean) => {
    if (!modemId.value || modemId.value === 'unknown') return
    closeWebSocket()
    resetState()
    const normalizedPayload = normalizeInstallPayload(payload)

    downloadState.value = DOWNLOAD_STATE.connecting
    setStage('initializing')

    const conn = new WebSocket(buildWsUrl(modemId.value))
    ws = conn
    conn.onopen = () => {
      if (ws !== conn) return
      if (!isTargetCurrent()) {
        failDownload('targetChanged')
        return
      }
      if (!sendMessage({ ...normalizedPayload, type: ESIM_MESSAGE.start })) {
        failDownload('disconnected')
      }
    }
    conn.onmessage = (event) => {
      if (ws !== conn) return
      let message: EsimDownloadMessage | undefined
      try {
        message = parseEsimDownloadMessage(JSON.parse(event.data))
      } catch {
        failDownload('failed')
        return
      }
      if (message) handleServerMessage(message)
    }
    conn.onerror = () => {
      if (ws === conn && isActive.value) failDownload('failed')
    }
    conn.onclose = () => {
      if (ws === conn && isActive.value) failDownload('disconnected')
    }
  }

  const confirmPreview = (accept: boolean) => {
    if (downloadState.value !== DOWNLOAD_STATE.preview) return
    const sent = sendMessage({ type: ESIM_MESSAGE.confirm, accept })
    if (!accept) {
      sendMessage({ type: ESIM_MESSAGE.cancel })
      closeWebSocket()
      resetState()
      return
    }
    if (sent) downloadState.value = DOWNLOAD_STATE.progress
    else failDownload('disconnected')
  }

  const submitConfirmationCode = (code: string) => {
    const normalized = code.trim()
    if (!normalized || downloadState.value !== DOWNLOAD_STATE.confirmation) return
    if (sendMessage({ type: ESIM_MESSAGE.confirmationCode, code: normalized })) {
      downloadState.value = DOWNLOAD_STATE.progress
    } else {
      failDownload('disconnected')
    }
  }

  const cancelDownload = () => {
    sendMessage({ type: ESIM_MESSAGE.cancel })
    closeWebSocket()
    resetState()
  }

  const closeDialog = () => {
    closeWebSocket()
    resetState()
  }

  watch([modemId, sessionRevision], closeDialog, { flush: 'sync' })
  onBeforeUnmount(closeWebSocket)

  return {
    isActive,
    downloadState,
    downloadStage,
    progress,
    errorType,
    errorMessage,
    notificationPending,
    recordNotSaved,
    previewProfile,
    downloadedName,
    startDownload,
    confirmPreview,
    submitConfirmationCode,
    cancelDownload,
    closeDialog,
  }
}

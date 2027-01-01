import { computed, ref, watch, type ComputedRef } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEsimDownload } from './useEsimDownload'
import { useNavigationGuard } from './useNavigationGuard'
import { DOWNLOAD_STATE } from '@/constants/esimDownload'

interface DownloadResult {
  notificationPending?: boolean
  recordNotSaved: boolean
  tone: 'success' | 'error'
  title: string
  message: string
}

const downloadErrorLabel = {
  none: 'modemDetail.esim.downloadErrorFallback',
  failed: 'modemDetail.esim.downloadErrorFallback',
  disconnected: 'modemDetail.esim.downloadDisconnected',
  targetChanged: 'errors.conflict',
} as const

/** Presents a single download attempt and prevents navigation until it settles. */
export function useEsimDownloadDialogs(
  modemId: ComputedRef<string>,
  invalidateEsimProfiles: (id: string) => Promise<void>,
) {
  const { t } = useI18n()
  const confirmationCode = ref('')
  const {
    isActive: downloadActive,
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
  } = useEsimDownload(modemId, { onCompleted: invalidateEsimProfiles })

  useNavigationGuard(() => downloadActive.value)

  const isProgressModalOpen = computed(
    () =>
      downloadState.value === DOWNLOAD_STATE.connecting ||
      downloadState.value === DOWNLOAD_STATE.progress,
  )
  const isPreviewModalOpen = computed(() => downloadState.value === DOWNLOAD_STATE.preview)
  const isConfirmationModalOpen = computed(
    () => downloadState.value === DOWNLOAD_STATE.confirmation,
  )
  const isResultModalOpen = computed(
    () =>
      downloadState.value === DOWNLOAD_STATE.completed ||
      downloadState.value === DOWNLOAD_STATE.error,
  )
  const stageLabel = computed(() => {
    if (downloadStage.value === 'initializing')
      return t('modemDetail.esim.downloadStageInitializing')
    if (downloadStage.value === 'connecting') return t('modemDetail.esim.downloadStageConnecting')
    if (downloadStage.value === 'installing') return t('modemDetail.esim.downloadStageInstalling')
    return t('modemDetail.esim.downloadConnecting')
  })

  const progressTitle = computed(() => t('modemDetail.esim.downloadTitle'))
  const downloadResult = computed<DownloadResult | undefined>((previous) => {
    if (downloadState.value === DOWNLOAD_STATE.error) {
      return {
        tone: 'error',
        recordNotSaved: recordNotSaved.value,
        title: t('modemDetail.esim.downloadErrorTitle'),
        message: errorMessage.value || t(downloadErrorLabel[errorType.value]),
      }
    }
    if (downloadState.value === DOWNLOAD_STATE.completed) {
      const name = downloadedName.value || t('modemDetail.esim.downloadCompletedFallbackName')
      return {
        tone: 'success',
        notificationPending: notificationPending.value,
        recordNotSaved: recordNotSaved.value,
        title: t('modemDetail.esim.downloadCompletedTitle'),
        message: t('modemDetail.esim.downloadCompletedMessage', { name }),
      }
    }
    // Keep the icon and text stable while the result dialog fades out.
    return downloadState.value === DOWNLOAD_STATE.idle ? previous : undefined
  })

  const confirmationTitle = computed(() => t('modemDetail.esim.downloadConfirmationTitle'))
  const confirmationHint = computed(() => t('modemDetail.esim.downloadConfirmationHint'))
  const confirmationPlaceholder = computed(() =>
    t('modemDetail.esim.downloadConfirmationPlaceholder'),
  )

  watch(isConfirmationModalOpen, () => {
    confirmationCode.value = ''
  })

  return {
    confirmationCode,
    isProgressModalOpen,
    isPreviewModalOpen,
    isConfirmationModalOpen,
    isResultModalOpen,
    stageLabel,
    progressTitle,
    downloadResult,
    confirmationTitle,
    confirmationHint,
    confirmationPlaceholder,
    submitConfirmationCode,
    confirmPreview,
    closeDialog,
    progress,
    previewProfile,
    startDownload,
    cancelDownload,
  }
}

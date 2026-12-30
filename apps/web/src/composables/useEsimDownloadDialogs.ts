import { computed, ref, watch, type ComputedRef } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEsimDownload } from './useEsimDownload'
import { useNavigationGuard } from './useNavigationGuard'

interface DownloadResult {
  notificationPending?: boolean
  recordNotSaved: boolean
  tone: 'success' | 'error'
  title: string
  message: string
}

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
  } = useEsimDownload(modemId, {
    onCompleted: () => {
      if (!modemId.value || modemId.value === 'unknown') return
      void invalidateEsimProfiles(modemId.value)
    },
  })

  useNavigationGuard(() => downloadActive.value)

  const isProgressModalOpen = computed(
    () => downloadState.value === 'connecting' || downloadState.value === 'progress',
  )
  const isPreviewModalOpen = computed(() => downloadState.value === 'preview')
  const isConfirmationModalOpen = computed(() => downloadState.value === 'confirmation')
  const isResultModalOpen = computed(
    () => downloadState.value === 'completed' || downloadState.value === 'error',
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
    if (downloadState.value === 'error') {
      const fallback =
        errorType.value === 'disconnected'
          ? t('modemDetail.esim.downloadDisconnected')
          : t('modemDetail.esim.downloadErrorFallback')
      return {
        tone: 'error',
        recordNotSaved: recordNotSaved.value,
        title: t('modemDetail.esim.downloadErrorTitle'),
        message: errorMessage.value || fallback,
      }
    }
    if (downloadState.value === 'completed') {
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
    return downloadState.value === 'idle' ? previous : undefined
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

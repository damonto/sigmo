import { ESIM_DOWNLOAD_STAGE } from './esimProtocol'

export const TRANSFER_STATE = {
  idle: 'idle',
  loadingSources: 'loading_sources',
  loadingProfiles: 'loading_profiles',
  ready: 'ready',
  connecting: 'connecting',
  progress: 'progress',
  userInput: 'user_input',
  sourceDeletion: 'source_deletion',
  websheet: 'websheet',
  completed: 'completed',
  error: 'error',
} as const

export type EsimTransferState = (typeof TRANSFER_STATE)[keyof typeof TRANSFER_STATE]

export const TRANSFER_PEER_VERSION = 1

export const TRANSFER_REQUEST_PHASE = {
  authorization: 'authorization',
  decided: 'decided',
  running: 'running',
  ended: 'ended',
} as const

export const TRANSFER_REQUEST_OUTCOME = {
  completed: 'completed',
  failed: 'failed',
  uncertain: 'uncertain',
} as const

export const TRANSFER_STAGE = {
  ...ESIM_DOWNLOAD_STAGE,
  waitingAuthorization: 'waiting_authorization',
  preparing: 'preparing',
  carrier: 'carrier',
  websheet: 'websheet',
  downloading: 'downloading',
  enabling: 'enabling',
  completing: 'completing',
  deleting: 'deleting',
} as const

export const TRANSFER_CLIENT_ERROR = {
  invalidResponse: 'invalid transfer response',
  connectionClosed: 'connection closed',
  targetChanged: 'transfer target changed',
} as const

export const TRANSFER_ERROR_CODE = {
  remoteFailed: 'transfer_remote_failed',
  remoteUnsupported: 'transfer_remote_unsupported',
  resultUncertain: 'transfer_result_uncertain',
} as const

export const transferStages = new Map<string, { labelKey: string; progress?: number }>([
  [TRANSFER_STAGE.waitingAuthorization, { labelKey: 'esimPeer.waitingAuthorization' }],
  [TRANSFER_STAGE.preparing, { labelKey: 'modemDetail.esim.transferStagePreparing', progress: 10 }],
  [TRANSFER_STAGE.carrier, { labelKey: 'modemDetail.esim.transferStageCarrier', progress: 25 }],
  [TRANSFER_STAGE.websheet, { labelKey: 'modemDetail.esim.transferStageWebsheet', progress: 35 }],
  [
    TRANSFER_STAGE.downloading,
    { labelKey: 'modemDetail.esim.transferStageDownloading', progress: 45 },
  ],
  [
    TRANSFER_STAGE.authenticatingClient,
    { labelKey: 'modemDetail.esim.downloadStageInitializing', progress: 45 },
  ],
  [
    TRANSFER_STAGE.authenticatingServer,
    { labelKey: 'modemDetail.esim.downloadStageConnecting', progress: 60 },
  ],
  [
    TRANSFER_STAGE.installing,
    { labelKey: 'modemDetail.esim.downloadStageInstalling', progress: 75 },
  ],
  [TRANSFER_STAGE.enabling, { labelKey: 'modemDetail.esim.transferStageEnabling', progress: 88 }],
  [TRANSFER_STAGE.deleting, { labelKey: 'modemDetail.esim.transferStageDeleting', progress: 90 }],
  [
    TRANSFER_STAGE.completing,
    { labelKey: 'modemDetail.esim.transferStageCompleting', progress: 95 },
  ],
])

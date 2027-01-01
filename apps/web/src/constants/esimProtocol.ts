/** Message discriminators for the eSIM download and transfer WebSocket protocols. */
export const ESIM_MESSAGE = {
  start: 'start',
  progress: 'progress',
  preview: 'preview',
  confirm: 'confirm',
  confirmationCode: 'confirmation_code',
  confirmationCodeRequired: 'confirmation_code_required',
  requests: 'requests',
  source: 'source',
  sourceSelected: 'source_selected',
  userInput: 'user_input',
  sourceDeletion: 'source_deletion',
  websheet: 'websheet',
  completed: 'completed',
  error: 'error',
  cancel: 'cancel',
} as const

export const ESIM_TRANSFER_SOURCE = {
  modem: 'modem',
  ccid: 'ccid',
  sigmo: 'sigmo',
} as const

export const ESIM_TRANSFER_PROFILE = {
  esim: 'esim',
  physical: 'physical',
} as const

/** Provisioning stages reported during both direct downloads and transfers. */
export const ESIM_DOWNLOAD_STAGE = {
  authenticatingClient: 'Authenticating Client',
  authenticatingServer: 'Authenticating Server',
  installing: 'Installing',
} as const

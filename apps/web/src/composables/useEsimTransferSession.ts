import { ESIM_MESSAGE, ESIM_TRANSFER_SOURCE } from '@/constants/esimProtocol'
import {
  TRANSFER_CLIENT_ERROR,
  TRANSFER_ERROR_CODE,
  TRANSFER_PEER_VERSION,
} from '@/constants/esimTransfer'
import { resolveAPIWebSocketURL } from '@/lib/apiUrl'
import { sessionRevision } from '@/lib/authSession'
import { parseTransferMessage, type TransferMessage } from '@/types/esimPeer'
import type { EsimDownloadPreview, EsimTransferProfile, EsimTransferSource } from '@/types/esim'
import type { CarrierWebsheetInfo } from '@/types/websheet'

/** Carrier prompt as validated by the transfer protocol. */
export type TransferUserInput = Extract<
  TransferMessage,
  { type: typeof ESIM_MESSAGE.userInput }
>['input']

/** Local devices affected by a submitted transfer, captured before navigation. */
export interface TransferDevices {
  targetId: string
  sourceId?: string
}

interface TransferStartMessage {
  seId: string
  sourceType: EsimTransferSource['type']
  sourceId: string
  profileId: string
  sourceImei: string
}

interface Handlers {
  isTargetCurrent?: (seId: string) => boolean
  onSourceSelected: (profile: EsimTransferProfile) => void
  onProgress: (stage: string) => void
  onPreview: (profile: EsimDownloadPreview) => void
  onUserInput: (input: TransferUserInput) => void
  onSourceDeletion: (iccid: string) => void
  onWebsheet: (websheet: CarrierWebsheetInfo) => void
  onCompleted: (recordNotSaved: boolean) => void
  onError: (message: string, recordNotSaved?: boolean) => void
  onSettled?: (devices: TransferDevices) => void
}

type TransferHandshake =
  | ({ type: typeof ESIM_MESSAGE.start } & TransferStartMessage)
  | {
      type: typeof ESIM_MESSAGE.source
      version: typeof TRANSFER_PEER_VERSION
      sourceType: typeof ESIM_TRANSFER_SOURCE.sigmo
      sourceUrl: string
      seId: string
    }

type TransferCommand =
  | TransferHandshake
  | { type: typeof ESIM_MESSAGE.userInput; accept: boolean; response: string }
  | { type: typeof ESIM_MESSAGE.sourceDeletion; accept: boolean }
  | { type: typeof ESIM_MESSAGE.cancel }

interface Session {
  socket: WebSocket
  revision: number
  devices: TransferDevices
  submitted: boolean
  pending?: typeof ESIM_MESSAGE.sourceDeletion | typeof ESIM_MESSAGE.userInput
}

/** Owns one socket. Closing a submitted session triggers a single read-only reconciliation. */
export const useEsimTransferSession = (handlers: Handlers) => {
  let active: Session | undefined

  const close = (current: Session | undefined) => {
    if (!current || active !== current) return
    active = undefined
    current.socket.close()
    if (current.submitted && current.revision === sessionRevision())
      handlers.onSettled?.(current.devices)
  }

  const disconnected = (current: Session) => {
    handlers.onError(
      current.submitted
        ? TRANSFER_ERROR_CODE.resultUncertain
        : TRANSFER_CLIENT_ERROR.connectionClosed,
    )
    close(current)
  }

  const send = (payload: TransferCommand): boolean => {
    if (!active) return false
    if (active.socket.readyState !== WebSocket.OPEN) {
      disconnected(active)
      return false
    }
    try {
      active.socket.send(JSON.stringify(payload))
      return true
    } catch {
      disconnected(active)
      return false
    }
  }

  const connect = (devices: TransferDevices, initial: TransferHandshake) => {
    close(active)
    const remote = initial.type === ESIM_MESSAGE.source
    const path = `modems/${devices.targetId}/esim-transfers/sessions`
    const socket = new WebSocket(resolveAPIWebSocketURL(path))
    const current: Session = { socket, devices, revision: sessionRevision(), submitted: false }
    active = current
    let deletionRequested = false
    const invalid = () => {
      handlers.onError(TRANSFER_CLIENT_ERROR.invalidResponse)
      close(current)
    }

    socket.onopen = () => {
      if (active !== current) return
      if (handlers.isTargetCurrent && !handlers.isTargetCurrent(initial.seId)) {
        handlers.onError(TRANSFER_CLIENT_ERROR.targetChanged)
        close(current)
        return
      }
      // A remote transfer starts only when the source owner approves a profile.
      if (send(initial) && !remote) current.submitted = true
    }
    socket.onmessage = (event) => {
      if (active !== current) return
      let message: TransferMessage
      try {
        message = parseTransferMessage(JSON.parse(event.data))
      } catch {
        invalid()
        return
      }
      if (current.pending && message.type !== ESIM_MESSAGE.error) return invalid()
      switch (message.type) {
        case ESIM_MESSAGE.sourceSelected:
          if (!remote || current.submitted) return invalid()
          current.submitted = true
          handlers.onSourceSelected(message.sourceProfile)
          return
        case ESIM_MESSAGE.progress:
          handlers.onProgress(message.stage)
          return
        case ESIM_MESSAGE.error:
          if (message.code === TRANSFER_ERROR_CODE.resultUncertain) current.submitted = true
          handlers.onError(message.code || message.message || '', message.recordNotSaved)
          close(current)
          return
      }
      if (remote && !current.submitted) return invalid()
      switch (message.type) {
        case ESIM_MESSAGE.preview:
          handlers.onPreview(message.profile)
          return
        case ESIM_MESSAGE.userInput:
          current.pending = message.type
          handlers.onUserInput(message.input)
          return
        case ESIM_MESSAGE.sourceDeletion:
          if (remote || deletionRequested) return invalid()
          deletionRequested = true
          current.pending = message.type
          handlers.onSourceDeletion(message.iccid)
          return
        case ESIM_MESSAGE.websheet:
          handlers.onWebsheet(message.websheet)
          return
        case ESIM_MESSAGE.completed:
          handlers.onCompleted(message.recordNotSaved === true)
          close(current)
          return
      }
    }
    socket.onerror = socket.onclose = () => {
      if (active === current) disconnected(current)
    }
  }

  const start = (modemId: string, message: TransferStartMessage) => {
    const devices = {
      targetId: modemId,
      sourceId: message.sourceType === ESIM_TRANSFER_SOURCE.modem ? message.sourceId : undefined,
    }
    connect(devices, { ...message, type: ESIM_MESSAGE.start })
  }

  const connectRemote = (modemId: string, seId: string, sourceUrl: string) => {
    connect(
      { targetId: modemId },
      {
        type: ESIM_MESSAGE.source,
        version: TRANSFER_PEER_VERSION,
        sourceType: ESIM_TRANSFER_SOURCE.sigmo,
        sourceUrl,
        seId,
      },
    )
  }

  const submitUserInput = (accept: boolean, response: string) => {
    if (active?.pending !== ESIM_MESSAGE.userInput) return false
    active.pending = undefined
    return send({ type: ESIM_MESSAGE.userInput, accept, response })
  }

  const confirmSourceDeletion = (accept: boolean) => {
    if (active?.pending !== ESIM_MESSAGE.sourceDeletion) return false
    active.pending = undefined
    return send({ type: ESIM_MESSAGE.sourceDeletion, accept })
  }

  const cancel = () => {
    const current = active
    if (current?.socket.readyState === WebSocket.OPEN) send({ type: ESIM_MESSAGE.cancel })
    close(current)
  }

  return {
    start,
    connectRemote,
    submitUserInput,
    confirmSourceDeletion,
    cancel,
    close: () => close(active),
  }
}

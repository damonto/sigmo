import { z } from 'zod'

import { ESIM_MESSAGE, ESIM_TRANSFER_PROFILE, ESIM_TRANSFER_SOURCE } from '@/constants/esimProtocol'
import type { CarrierWebsheetInfo } from '@/types/websheet'
import type { Reminder } from '@/types/reminder'

/** Installed eSIM metadata; older servers may omit the last known number. */
export type EsimProfileApiResponse = {
  number?: string
  seId: string
  seLabel: string
  seEid?: string
  name: string
  serviceProviderName: string
  iccid: string
  isdPAID?: string
  icon: string
  profileName: string
  profileNickname?: string
  profileState: number
  profileStateName: string
  profileClass: string
  profileOwner: EsimProfileOwner
  regionCode?: string
  reminder?: Reminder
}

export type EsimProfileGroup = {
  id: string
  label: string
  aid?: string
  eid?: string
  profiles: EsimProfileApiResponse[]
}

export type EsimProfilesResponse = {
  ses: EsimProfileGroup[]
}

export type EsimDiscoverItem = {
  eventId: string
  address: string
}

export type EsimDiscoverResponse = EsimDiscoverItem[]

/** The secure element selected for one operation, checked against the current SIM inventory. */
export interface EsimTarget {
  readonly seId: string
  isCurrent(): boolean
}

/** Activation parameters for one download on the selected secure element. */
export interface EsimInstallPayload {
  seId: string
  smdp: string
  activationCode: string
  confirmationCode: string
}

/** The latest successful installation of the requested ICCID on this server. */
export const esimDownloadRecordSchema = z.object({
  iccid: z.string(),
  name: z.string(),
  smdp: z.string(),
  matchingId: z.string(),
  confirmationCode: z.string(),
  downloadedAt: z.string(),
})

export type EsimDownloadRecord = z.infer<typeof esimDownloadRecordSchema>

const profileOwnerSchema = z.object({
  mcc: z.string(),
  mnc: z.string(),
  gid1: z.string().optional(),
  gid2: z.string().optional(),
})

export type EsimProfileOwner = z.infer<typeof profileOwnerSchema>

export const esimDownloadPreviewSchema = z.object({
  iccid: z.string(),
  serviceProviderName: z.string(),
  profileName: z.string(),
  profileNickname: z.string().optional(),
  profileState: z.string(),
  profileOwner: profileOwnerSchema,
  icon: z.string().optional(),
  regionCode: z.string().optional(),
})

export type EsimDownloadPreview = z.infer<typeof esimDownloadPreviewSchema>

const downloadMessageSchema = z.discriminatedUnion('type', [
  z.object({ type: z.literal(ESIM_MESSAGE.progress), stage: z.string().optional() }),
  z.object({ type: z.literal(ESIM_MESSAGE.preview), profile: esimDownloadPreviewSchema }),
  z.object({ type: z.literal(ESIM_MESSAGE.confirmationCodeRequired) }),
  z.object({
    type: z.literal(ESIM_MESSAGE.completed),
    notificationPending: z.boolean().optional(),
    recordNotSaved: z.boolean().optional(),
  }),
  z.object({
    type: z.literal(ESIM_MESSAGE.error),
    message: z.string().optional(),
    recordNotSaved: z.boolean().optional(),
  }),
])
const downloadHeaderSchema = z.object({ type: z.string() })
const DOWNLOAD_MESSAGE_TYPES = new Set<string>(
  downloadMessageSchema.options.map((option) => option.shape.type.value),
)

export type EsimDownloadMessage = z.infer<typeof downloadMessageSchema>

/** Ignores future message types and validates the payload of each known download event. */
export function parseEsimDownloadMessage(value: unknown): EsimDownloadMessage | undefined {
  const { type } = downloadHeaderSchema.parse(value)
  return DOWNLOAD_MESSAGE_TYPES.has(type) ? downloadMessageSchema.parse(value) : undefined
}

/** Display metadata for an installed eSIM, including its last known number. */
export type EsimProfile = {
  number?: string
  id: string
  seId: string
  seLabel: string
  seEid?: string
  name: string
  iccid: string
  isdPAID?: string
  enabled: boolean
  serviceProviderName: string
  profileName: string
  profileNickname?: string
  profileStateName: string
  profileClass: string
  profileOwner: EsimProfileOwner
  regionCode: string
  logoUrl?: string
  reminder?: Reminder
}

export const esimTransferSourceSchema = z.object({
  type: z.enum([ESIM_TRANSFER_SOURCE.modem, ESIM_TRANSFER_SOURCE.ccid]),
  id: z.string(),
  name: z.string(),
  detail: z.string().optional(),
  requiresSourceImei: z.boolean(),
})

export type EsimTransferSource = z.infer<typeof esimTransferSourceSchema>

export type EsimTransferSourcesResponse = {
  sources: EsimTransferSource[]
  ccidError?: string
}

export const esimTransferProfileSchema = z.object({
  id: z.string(),
  seId: z.string().optional(),
  type: z.enum(ESIM_TRANSFER_PROFILE),
  name: z.string(),
  serviceProviderName: z.string().optional(),
  iccid: z.string(),
  icon: z.string().optional(),
  regionCode: z.string().optional(),
  enabled: z.boolean(),
  supported: z.boolean(),
  unsupportedReason: z.string().optional(),
  carrierName: z.string().optional(),
})

export type EsimTransferProfile = z.infer<typeof esimTransferProfileSchema>

export type EsimTransferWebsheet = CarrierWebsheetInfo

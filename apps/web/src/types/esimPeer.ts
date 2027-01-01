import { z } from 'zod'
import { ESIM_MESSAGE, ESIM_TRANSFER_PROFILE } from '@/constants/esimProtocol'
import { TRANSFER_PEER_VERSION, TRANSFER_REQUEST_PHASE } from '@/constants/esimTransfer'
import { resolveAPIURL } from '@/lib/apiUrl'
import {
  esimDownloadPreviewSchema,
  esimTransferProfileSchema,
  esimTransferSourceSchema,
  type EsimTransferSource,
} from '@/types/esim'

/** A source and its eSIMs, disclosed only to authenticated source-side clients. */
const sourceOptionSchema = z.object({
  source: esimTransferSourceSchema,
  profiles: z.array(esimTransferProfileSchema),
})

export type EsimTransferSourceOption = z.infer<typeof sourceOptionSchema>

/** The source owner selects one profile for the original connection and target. */
export interface EsimTransferSelection {
  sourceType: EsimTransferSource['type']
  sourceId: string
  profileId: string
  sourceImei?: string
}

const requestSchema = z.object({
  id: z.string(),
  revision: z.number().int(),
  phase: z.string(),
  remoteAddress: z.string(),
  target: z.object({ name: z.string(), imei: z.string(), eid: z.string() }),
  sources: z.array(sourceOptionSchema).optional(),
  sourceName: z.string().optional(),
  profile: esimTransferProfileSchema.optional(),
  stage: z.string().optional(),
  outcome: z.string().optional(),
  expiresAt: z.string(),
})
/** Incoming request; only the authorization phase accepts a source selection and decision. */
export type EsimTransferRequest = z.infer<typeof requestSchema>
/** Decodes the snapshot used by global approval subscriptions. */
export const parseTransferRequests = (value: unknown): EsimTransferRequest[] =>
  z
    .object({
      type: z.literal(ESIM_MESSAGE.requests),
      requests: z.array(requestSchema).optional(),
    })
    .parse(value).requests ?? []

const websheetSchema = z
  .object({
    id: z.string().min(1),
    embedUrl: z.string().min(1),
    title: z.string().optional(),
    url: z.string(),
    method: z.string(),
  })
  .refine(({ id, embedUrl }) => {
    // Only the backend's websheet for this session can be embedded.
    const path = 'websheets/' + encodeURIComponent(id)
    try {
      const supplied = resolveAPIURL(embedUrl)
      return supplied === resolveAPIURL(path) || supplied === resolveAPIURL('/api/v1/' + path)
    } catch {
      return false
    }
  })

const transferMessageSchema = z.discriminatedUnion('type', [
  z.object({
    type: z.literal(ESIM_MESSAGE.sourceSelected),
    version: z.literal(TRANSFER_PEER_VERSION),
    sourceProfile: esimTransferProfileSchema.extend({
      id: z.string().min(1),
      iccid: z.string().min(1),
      type: z.literal(ESIM_TRANSFER_PROFILE.esim),
      supported: z.literal(true),
    }),
    sourceName: z.string().optional(),
  }),
  z.object({ type: z.literal(ESIM_MESSAGE.progress), stage: z.string().min(1) }),
  z.object({ type: z.literal(ESIM_MESSAGE.preview), profile: esimDownloadPreviewSchema }),
  z.object({
    type: z.literal(ESIM_MESSAGE.userInput),
    input: z.object({
      text: z.string(),
      acceptLabel: z.string().optional(),
      rejectLabel: z.string().optional(),
      freeText: z.boolean(),
      freeTextHint: z.string().optional(),
    }),
  }),
  z.object({ type: z.literal(ESIM_MESSAGE.sourceDeletion), iccid: z.string().trim().min(1) }),
  z.object({ type: z.literal(ESIM_MESSAGE.websheet), websheet: websheetSchema }),
  z.object({ type: z.literal(ESIM_MESSAGE.completed), recordNotSaved: z.boolean().optional() }),
  z.object({
    type: z.literal(ESIM_MESSAGE.error),
    code: z.string().optional(),
    message: z.string().optional(),
    recordNotSaved: z.boolean().optional(),
  }),
])

/** A validated event with the payload required by its type. */
export type TransferMessage = z.infer<typeof transferMessageSchema>

/** Rejects incomplete messages before a transfer can enter an interactive step. */
export const parseTransferMessage = (value: unknown): TransferMessage =>
  transferMessageSchema.parse(value)

/** Only a pending request may submit a source-side approval decision. */
export const isTransferApproval = (request: EsimTransferRequest | undefined): boolean =>
  request?.phase === TRANSFER_REQUEST_PHASE.authorization

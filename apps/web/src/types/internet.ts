import { z } from 'zod'

const policySchema = z
  .enum(['active', 'unavailable', 'defaultConflict', 'routeConflict', 'hashConflict', 'unknown'])
  .catch('unknown')

const pathSchema = z.object({
  apn: z.string(),
  interfaceName: z.string(),
  connected: z.boolean(),
  ipv4Addresses: z.array(z.string()),
  ipv6Addresses: z.array(z.string()),
  rxBytes: z.int().nonnegative(),
  txBytes: z.int().nonnegative(),
})
const dualDialSchema = z.object({
  primary: pathSchema,
  secondary: pathSchema,
  ipv4: policySchema,
  ipv6: policySchema,
})
/** Independent IP family policy status and session traffic for both PDNs. */
export type DualDialStatus = z.infer<typeof dualDialSchema>

const trafficSampleSchema = z.object({
  elapsedMilliseconds: z.int().nonnegative(),
  rxBytes: z.int().nonnegative(),
  txBytes: z.int().nonnegative(),
})

const trafficResponseSchema = z
  .object({
    dualDial: dualDialSchema.optional(),
    connected: z.boolean(),
    sessionId: z.string(),
    sample: trafficSampleSchema.nullable(),
  })
  .refine(
    ({ connected, sessionId, sample }) =>
      connected ? sessionId !== '' : sessionId === '' && sample === null,
    'Traffic samples require an active connection session',
  )

/** Byte totals and sample time for one Sigmo-managed connection. */
export type InternetTrafficSample = z.infer<typeof trafficSampleSchema>
export type InternetTrafficResponse = z.infer<typeof trafficResponseSchema>

/** Validates the counters before they are used to calculate rates and chart coordinates. */
export const parseInternetTrafficResponse = (value: unknown): InternetTrafficResponse =>
  trafficResponseSchema.parse(value)

const proxySchema = z.object({
  enabled: z.boolean(),
  username: z.string().optional(),
  password: z.string().optional(),
  httpAddress: z.string().optional(),
  socks5Address: z.string().optional(),
})

const apnProfileSchema = z.object({
  ipType: z.string(),
  apnUsername: z.string(),
  apnPassword: z.string(),
  apnAuth: z.string(),
})

/** Per-PDN parameters. Empty credential fields are preserved as explicit choices. */
export type InternetAPNProfile = z.infer<typeof apnProfileSchema>

const connectionSchema = z.object({
  status: z.enum(['connected', 'disconnected']),
  sessionId: z.string(),
  dualDialSupported: z.boolean().optional(),
  dualDial: dualDialSchema.optional(),
  dualDialEnabled: z.boolean().optional(),
  secondaryAPN: z.string().optional(),
  secondaryProfile: apnProfileSchema.optional(),
  apn: z.string(),
  ipType: z.string(),
  apnUsername: z.string(),
  apnPassword: z.string(),
  apnAuth: z.string(),
  defaultRoute: z.boolean(),
  proxyEnabled: z.boolean(),
  alwaysOn: z.boolean(),
  proxy: proxySchema,
  interfaceName: z.string().optional(),
  bearer: z.number().nonnegative(),
  ipv4Addresses: z.array(z.string()),
  ipv6Addresses: z.array(z.string()),
  dns: z.array(z.string()),
  customDNS: z.array(z.string()),
  durationSeconds: z.int().nonnegative(),
  txBytes: z.int().nonnegative(),
  rxBytes: z.int().nonnegative(),
  routeMetric: z.int(),
})

/** Current device state and saved preferences, including optional dual dial support. */
export type InternetConnectionResponse = z.infer<typeof connectionSchema>
export type InternetConnectionStatus = InternetConnectionResponse['status']
export type InternetProxy = z.infer<typeof proxySchema>

/** Decode both connection reads and writes before updating the form. */
export const parseInternetConnection = (value: unknown): InternetConnectionResponse =>
  connectionSchema.parse(value)

const publicIPResponseSchema = z.object({
  ip: z
    .string()
    .trim()
    .pipe(z.union([z.literal(''), z.ipv4(), z.ipv6()]))
    .optional(),
  country: z.string().optional(),
  organization: z.string().optional(),
  isp: z.string().optional(),
})

/** Public address and associated provider of the modem connection. */
export type InternetPublicResponse = z.infer<typeof publicIPResponseSchema>

/** Validates optional provider fields before they are used in the egress card. */
export const parseInternetPublicResponse = (value: unknown): InternetPublicResponse =>
  publicIPResponseSchema.parse(value)

/** TCP connection choices for each direction of a speed test. */
export const INTERNET_SPEED_TEST_MODES = ['single', 'multi'] as const
const modeSchema = z.enum(INTERNET_SPEED_TEST_MODES)
export type InternetSpeedTestMode = z.infer<typeof modeSchema>
const speedTestResultSchema = z.object({
  mode: modeSchema.optional(),
  downloadBps: z.int().positive(),
  uploadBps: z.int().positive(),
  testedAt: z.iso.datetime(),
})

const speedTestResponseSchema = z.object({
  iccid: z.string(),
  result: speedTestResultSchema.nullable(),
})

/** Supported total payload sizes in decimal MB, starting with the default. */
export const INTERNET_SPEED_TEST_SIZES = [10, 25, 50, 100] as const
export type InternetSpeedTestSize = (typeof INTERNET_SPEED_TEST_SIZES)[number]

/** Last successful measurements for the active SIM. */
export type InternetSpeedTestResult = z.infer<typeof speedTestResultSchema>
export type InternetSpeedTestResponse = z.infer<typeof speedTestResponseSchema>

/** Validates rates and the completion time before rendering a saved test. */
export const parseInternetSpeedTestResponse = (value: unknown): InternetSpeedTestResponse =>
  speedTestResponseSchema.parse(value)

export type ConnectInternetPayload = {
  dualDialEnabled?: boolean
  secondaryAPN?: string
  secondaryProfile?: InternetAPNProfile
  apn: string
  ipType: string
  apnUsername: string
  apnPassword: string
  apnAuth: string
  customDNS?: string[]
  defaultRoute: boolean
  proxyEnabled: boolean
  alwaysOn: boolean
}

export type InternetConnectionPreferencesPayload = Pick<
  ConnectInternetPayload,
  'defaultRoute' | 'proxyEnabled' | 'alwaysOn' | 'customDNS'
>

/** Splits the DNS editor without changing IP literals before server validation. */
export const splitCustomDNS = (text: string): string[] => text.split(/[,，\s]+/u).filter(Boolean)

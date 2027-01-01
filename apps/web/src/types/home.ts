import type { SIMKind } from '@/types/modem'

export type HomeModemItem = {
  id: string
  name: string
  icon?: string
  plmn?: string
  regionCode: string
  operatorName: string
  registeredOperatorName: string
  registeredOperatorCode: string
  registrationState: string
  accessTechnology: string | null
  simKind: SIMKind
  switching?: boolean
  number: string
  signalQuality: number
  airplaneMode: boolean
  wifiCallingConnected: boolean
}

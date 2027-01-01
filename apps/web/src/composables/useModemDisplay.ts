import {
  Ban,
  MessageSquare,
  SignalHigh,
  SignalLow,
  SignalMedium,
  SignalZero,
  type LucideIcon,
} from '@lucide/vue'

import { SIM_KIND, type Modem, type SIMKind } from '@/types/modem'

/** Returns the first usable device label, falling back to the modem ID. */
export const displayModemName = (modem: Modem) =>
  modem.name.trim() || modem.sim.operatorName.trim() || modem.id

/** Returns the localized label key for the active slot's hardware type. */
export const simKindLabelKey = (kind?: SIMKind) => {
  switch (kind) {
    case SIM_KIND.euicc:
      return 'labels.esim'
    case SIM_KIND.physical:
      return 'labels.psim'
    default:
      return 'labels.simUnknown'
  }
}

/** Reports whether a device has cellular registration, a data bearer, or Wi-Fi Calling. */
export const isModemConnected = (modem: Modem) =>
  modem.wifiCallingConnected === true ||
  (!modem.airplaneMode && (modem.state === 'registered' || modem.state === 'connected'))

export const useModemDisplay = () => {
  /**
   * Get signal icon based on quality percentage (0-100)
   */
  const signalIcon = (percentage: number) => {
    if (percentage === 0) return SignalHigh
    if (percentage >= 70) return SignalHigh
    if (percentage >= 50) return SignalMedium
    if (percentage >= 30) return SignalLow
    return SignalZero
  }

  /**
   * Get signal color class based on quality percentage (0-100)
   */
  const signalTone = (percentage: number) => {
    if (percentage === 0) return 'text-muted-foreground'
    if (percentage >= 70) return 'text-emerald-500'
    if (percentage >= 50) return 'text-lime-500'
    if (percentage >= 30) return 'text-amber-500'
    return 'text-destructive'
  }

  /**
   * Format signal quality as percentage
   */
  const formatSignal = (percentage: number) => `${Math.round(percentage)}%`

  /**
   * Get registration state icon based on state
   */
  const registrationStateIcon = (state: string): LucideIcon | null => {
    const normalized = state.trim()
    if (normalized === 'Denied') return Ban
    if (normalized.includes('SMS Only')) return MessageSquare
    return null
  }

  /**
   * Get registration state label (first letter)
   */
  const registrationStateLabel = (state: string): string | null => {
    const normalized = state.trim()
    if (normalized === 'Roaming' || normalized.includes('Roaming')) return 'R'
    return null
  }

  /**
   * Get registration state color class
   */
  const registrationStateTone = (state: string): string => {
    const normalized = state.trim()
    if (normalized === 'Denied') return 'text-destructive'
    if (normalized.includes('SMS Only')) return 'text-blue-500'
    if (normalized === 'Roaming' || normalized.includes('Roaming')) return 'text-amber-500'
    return 'text-muted-foreground'
  }

  /**
   * Get signal color override based on registration state
   */
  const getSignalColorOverride = (state: string): string | null => {
    const normalized = state.trim()
    if (normalized === 'Emergency Only') return 'text-destructive'
    if (normalized === 'Unknown' || normalized === 'Idle' || !normalized) {
      return 'text-muted-foreground'
    }
    return null
  }

  /**
   * Check if registration state should show icon
   */
  const shouldShowRegistrationIcon = (state: string): boolean => {
    const normalized = state.trim()
    return (
      normalized === 'Denied' ||
      normalized.includes('SMS Only') ||
      normalized === 'Roaming' ||
      normalized.includes('Roaming')
    )
  }

  return {
    formatSignal,
    signalIcon,
    signalTone,
    registrationStateIcon,
    registrationStateLabel,
    registrationStateTone,
    shouldShowRegistrationIcon,
    getSignalColorOverride,
  }
}

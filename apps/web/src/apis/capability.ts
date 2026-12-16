import { fetchJson } from '@/lib/fetch'

import type { CapabilitiesResponse } from '@/types/capability'

export const useCapabilityApi = () => {
  const getCapabilities = async (): Promise<CapabilitiesResponse> => {
    const data = await fetchJson<unknown>('capabilities')
    if (
      !data ||
      typeof data !== 'object' ||
      !('features' in data) ||
      !Array.isArray(data.features) ||
      !data.features.every((item: unknown): item is string => typeof item === 'string')
    )
      throw new Error('Invalid capabilities response')
    return { features: data.features }
  }

  return {
    getCapabilities,
  }
}

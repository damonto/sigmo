import { computed, ref } from 'vue'

import { useMCPApi } from '@/apis/mcp'
import { useModemApi } from '@/apis/modem'
import type { CreateMCPAPIKey, MCPAPIKey, MCPAuditEvent, MCPSettings } from '@/types/mcp'
import type { Modem } from '@/types/modem'

export const useMCPSettings = () => {
  const api = useMCPApi()
  const modemApi = useModemApi()
  const settings = ref<MCPSettings | null>(null)
  const apiKeys = ref<MCPAPIKey[]>([])
  const auditEvents = ref<MCPAuditEvent[]>([])
  const modems = ref<Modem[]>([])
  const sections = ['service', 'keys', 'audit', 'devices'] as const
  type Section = (typeof sections)[number]
  const status = ref<Record<Section, 'pending' | 'loading' | 'ready' | 'failed'>>({
    service: 'pending',
    keys: 'pending',
    audit: 'pending',
    devices: 'pending',
  })
  const failures = computed(() => sections.filter((section) => status.value[section] === 'failed'))
  const isLoading = computed(() => sections.some((section) => status.value[section] === 'loading'))
  const canCreate = computed(
    () =>
      status.value.service === 'ready' &&
      status.value.keys === 'ready' &&
      status.value.devices === 'ready',
  )
  const isSaving = ref(false)
  const isCreating = ref(false)
  const revokingId = ref('')

  const permissionGroups = computed(() => {
    const groups = new Map<string, string[]>()
    for (const permission of settings.value?.permissions ?? []) {
      const values = groups.get(permission.module) ?? []
      values.push(permission.name)
      groups.set(permission.module, values)
    }
    return [...groups.entries()].map(([module, permissions]) => ({ module, permissions }))
  })

  const loadSection = async (section: Section) => {
    if (status.value[section] === 'loading' || status.value[section] === 'ready') return
    status.value[section] = 'loading'
    try {
      switch (section) {
        case 'service': {
          const result = await api.getSettings()
          if (!result || !Array.isArray(result.permissions)) throw new Error('Invalid MCP settings')
          settings.value = result
          break
        }
        case 'keys': {
          const result = await api.getAPIKeys()
          if (!Array.isArray(result?.apiKeys)) throw new Error('Invalid API keys')
          apiKeys.value = result.apiKeys
          break
        }
        case 'audit': {
          const result = await api.getAuditEvents()
          if (!Array.isArray(result?.events)) throw new Error('Invalid audit events')
          auditEvents.value = result.events
          break
        }
        case 'devices': {
          const result = await modemApi.getModems()
          if (!Array.isArray(result)) throw new Error('Invalid modem list')
          modems.value = result
          break
        }
      }
      status.value[section] = 'ready'
    } catch {
      status.value[section] = 'failed'
    }
  }
  const load = () => Promise.all(sections.map(loadSection))

  const setEnabled = async (enabled: boolean) => {
    if (isSaving.value) return false
    isSaving.value = true
    try {
      const data = await api.updateSettings(enabled)
      if (!data) return false
      settings.value = data
      return true
    } finally {
      isSaving.value = false
    }
  }

  const createAPIKey = async (payload: CreateMCPAPIKey) => {
    if (!canCreate.value || isCreating.value) return null
    isCreating.value = true
    try {
      const data = await api.createAPIKey(payload)
      if (!data) return null
      apiKeys.value = [data.apiKey, ...apiKeys.value]
      return data
    } finally {
      isCreating.value = false
    }
  }

  const revokeAPIKey = async (id: string) => {
    if (revokingId.value) return false
    revokingId.value = id
    try {
      await api.revokeAPIKey(id)
      const key = apiKeys.value.find((value) => value.id === id)
      if (key) key.status = 'revoked'
      return true
    } finally {
      revokingId.value = ''
    }
  }

  return {
    apiKeys,
    canCreate,
    failures,
    status,
    loadSection,
    auditEvents,
    createAPIKey,
    downloadSkill: api.downloadSkill,
    isCreating,
    isLoading,
    isSaving,
    load,
    modems,
    permissionGroups,
    revokeAPIKey,
    revokingId,
    setEnabled,
    settings,
  }
}

import { ref } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import { useEsimDiscover } from '@/composables/useEsimDiscover'

const api = vi.hoisted(() => ({
  discoverEsims: vi.fn(),
}))

vi.mock('@/apis/esim', () => ({
  useEsimApi: () => api,
}))

describe('useEsimDiscover', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  it('downloads the selected event when two entries share an address', async () => {
    const entries = [
      { address: 'smdp.example.com', eventId: '0001' },
      { address: 'smdp.example.com', eventId: '0002' },
    ]
    api.discoverEsims.mockResolvedValue(entries)
    const startDownload = vi.fn()
    const target = { seId: 'se1', isCurrent: () => true }
    const installDialogOpen = ref(true)
    const discover = useEsimDiscover({
      modemId: ref('modem-1'),
      installDialogOpen,
      captureTarget: (id) => (id === target.seId ? target : undefined),
      startDownload,
    })

    await discover.openDiscoverDialog('se1')

    expect(api.discoverEsims).toHaveBeenCalledWith('modem-1', 'se1')
    expect(installDialogOpen.value).toBe(false)
    expect(discover.discoverDialogOpen.value).toBe(true)
    expect(discover.discoverOptions.value).toEqual(entries)
    discover.selectedDiscoverIndex.value = 1
    discover.confirmDiscoverSelection()
    expect(startDownload).toHaveBeenCalledExactlyOnceWith(
      { seId: 'se1', smdp: 'smdp.example.com', activationCode: '0002', confirmationCode: '' },
      target.isCurrent,
    )
    expect(installDialogOpen.value).toBe(false)
    expect(discover.discoverDialogOpen.value).toBe(false)
  })

  it('keeps the selection bound to the secure element used for discovery', async () => {
    api.discoverEsims.mockResolvedValue([{ address: 'smdp.example.com', eventId: '0001' }])
    const originalCardPresent = ref(true)
    const captureTarget = vi.fn((seId: string) => ({
      seId,
      isCurrent: () => originalCardPresent.value,
    }))
    const startDownload = vi.fn()
    const installDialogOpen = ref(true)
    const discover = useEsimDiscover({
      modemId: ref('modem-1'),
      installDialogOpen,
      captureTarget,
      startDownload,
    })

    await discover.openDiscoverDialog('original')
    discover.selectedDiscoverIndex.value = 0
    expect(discover.hasDiscoverSelection.value).toBe(true)
    originalCardPresent.value = false
    expect(discover.hasDiscoverSelection.value).toBe(false)
    discover.confirmDiscoverSelection()
    expect(startDownload).not.toHaveBeenCalled()
    expect(captureTarget).toHaveBeenCalledExactlyOnceWith('original')
    discover.discoverDialogOpen.value = false
    expect(installDialogOpen.value).toBe(true)
  })
})

import { computed, shallowRef, type Ref } from 'vue'

import type { EsimTarget } from '@/types/esim'
import type { Modem } from '@/types/modem'
import type { SEItem, SEsResponse } from '@/types/se'

interface InstallInventory {
  deviceId: string
  slot: number
  iccid: string
  elements: SEItem[]
}

/** Binds the form's card choices and any ensuing download or transfer to the original SIM. */
export function useEsimInstallSelection(
  modem: Readonly<Ref<Modem | undefined>>,
  seInfo: Readonly<Ref<SEsResponse | null>>,
  onConflict: () => void,
) {
  const inventory = shallowRef<InstallInventory>()
  const open = computed({
    get: () => inventory.value !== undefined,
    set(value: boolean) {
      if (!value) {
        inventory.value = undefined
        return
      }
      const device = modem.value
      const elements = seInfo.value?.ses
      if (!inventory.value && device && elements?.length) {
        inventory.value = {
          deviceId: device.id,
          slot: device.sim.slot,
          iccid: device.sim.identifier,
          elements: elements.map((element) => ({ ...element })),
        }
      }
    },
  })

  const captureTarget = (seId: string): EsimTarget | undefined => {
    const offered = inventory.value
    if (!offered) return
    const element = offered.elements.find((se) => se.id === seId.trim())
    if (element) {
      const { id, eid = '' } = element
      // Element IDs can be reused on a replacement card.
      const isCurrent = () => {
        const current = modem.value
        return (
          current?.id === offered.deviceId &&
          current.sim.slot === offered.slot &&
          current.sim.identifier === offered.iccid &&
          seInfo.value?.ses.some((se) => se.id === id && (se.eid ?? '') === eid) === true
        )
      }
      if (isCurrent()) return { seId: id, isCurrent }
    }
    open.value = false
    onConflict()
  }

  return { open, elements: computed(() => inventory.value?.elements ?? []), captureTarget }
}

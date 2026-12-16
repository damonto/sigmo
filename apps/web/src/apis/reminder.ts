import { fetchJson } from '@/lib/fetch'
import type { Reminder, ReminderPayload } from '@/types/reminder'

const physicalPath = (modemId: string, iccid: string) =>
  `modems/${modemId}/sims/${encodeURIComponent(iccid)}/reminder`

const esimPath = (modemId: string, seId: string, iccid: string) =>
  `modems/${modemId}/secure-elements/${encodeURIComponent(seId)}/esim-profiles/${encodeURIComponent(iccid)}/reminder`

async function saveReminder(path: string, payload: ReminderPayload): Promise<Reminder> {
  const saved = await fetchJson<Reminder>(path, { method: 'PUT', body: JSON.stringify(payload) })
  return (
    saved ?? {
      nextAt: payload.scheduledAt,
      repeatDays: payload.repeatDays,
      content: payload.content,
    }
  )
}

/** Normalizes successful empty writes for both physical and embedded SIMs. */
export const useReminderApi = () => ({
  savePhysicalReminder: (modemId: string, iccid: string, payload: ReminderPayload) =>
    saveReminder(physicalPath(modemId, iccid), payload),
  deletePhysicalReminder: (modemId: string, iccid: string) =>
    fetchJson<void>(physicalPath(modemId, iccid), { method: 'DELETE' }),
  saveEsimReminder: (modemId: string, seId: string, iccid: string, payload: ReminderPayload) =>
    saveReminder(esimPath(modemId, seId, iccid), payload),
  deleteEsimReminder: (modemId: string, seId: string, iccid: string) =>
    fetchJson<void>(esimPath(modemId, seId, iccid), { method: 'DELETE' }),
})

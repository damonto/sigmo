import type { CallRecord } from '@/types/call'

export const terminalStates = new Set(['ended', 'failed'])
export const currentStates = new Set([
  'dialing',
  'ringing',
  'answering',
  'early_media',
  'active',
  'confirmed',
  'ending',
])

export const normalizeCall = (call: CallRecord): CallRecord => ({
  ...call,
  hold: call.hold || 'none',
})

export const mergeCall = (items: CallRecord[], call: CallRecord) => {
  call = normalizeCall(call)
  const index = items.findIndex((item) => item.callID === call.callID)
  if (index === -1) {
    return [call, ...items]
  }
  const previous = items[index]
  if (
    previous &&
    ((terminalStates.has(previous.state) && !terminalStates.has(call.state)) ||
      Date.parse(previous.updatedAt) > Date.parse(call.updatedAt))
  )
    return items
  const next = items.slice()
  next[index] = call
  return next.sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt))
}

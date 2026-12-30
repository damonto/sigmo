import { enableAutoUnmount, mount } from '@vue/test-utils'
import { computed, ref } from 'vue'
import { afterEach, expect, it, vi } from 'vitest'
import { useEsimDownload } from '@/composables/useEsimDownload'
import { useEsimDownloadDialogs } from '@/composables/useEsimDownloadDialogs'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

enableAutoUnmount(afterEach)
afterEach(() => {
  vi.unstubAllGlobals()
  vi.useRealTimers()
  Socket.all = []
})
function start<T>(fn: () => T) {
  let result: T | undefined
  mount({
    template: '<div/>',
    setup() {
      result = fn()
    },
  })
  if (!result) throw new Error('missing result')
  return result
}
class Socket {
  static OPEN = 1
  static all: Socket[] = []
  readyState = 1
  onmessage: ((event: { data: string }) => void) | null = null
  onerror: (() => void) | null = null
  onopen: (() => void) | null = null
  sent: string[] = []
  onclose: (() => void) | null = null
  constructor() {
    Socket.all.push(this)
  }
  close() {
    this.readyState = 3
  }
  send(value: string) {
    this.sent.push(value)
  }
}
it('a delayed close after cancel cannot disconnect the next download', () => {
  vi.stubGlobal('WebSocket', Socket)
  const state = start(() => useEsimDownload(ref('test')))
  const payload = { seId: 'dummy', smdp: '', activationCode: '', confirmationCode: '' }
  state.startDownload(payload)
  state.cancelDownload()
  state.startDownload(payload)
  expect(state.downloadState.value).toBe('connecting')
  Socket.all[0]?.onclose?.()
  expect(state.errorType.value).toBe('none')
  expect(Socket.all[1]?.readyState).toBe(1)
})

it('stops installation timers and ignores stale callbacks after switching', () => {
  vi.useFakeTimers()
  vi.stubGlobal('WebSocket', Socket)
  const id = ref('A')
  const onCompleted = vi.fn()
  const state = start(() => useEsimDownload(id, { onCompleted }))
  const payload = { seId: 'test', smdp: '', activationCode: '', confirmationCode: '' }
  state.startDownload(payload)
  const previous = Socket.all[0]
  if (!previous) throw new Error('missing socket')
  previous.onmessage?.({ data: JSON.stringify({ type: 'progress', stage: 'Installing' }) })
  expect(state.isActive.value).toBe(true)
  state.cancelDownload()
  vi.advanceTimersByTime(1200)
  expect(state.progress.value).toBe(0)
  state.startDownload(payload)
  previous.onerror?.()
  previous.onmessage?.({ data: JSON.stringify({ type: 'completed' }) })
  previous.onopen?.()
  expect(onCompleted).not.toHaveBeenCalled()
  expect(Socket.all[1]?.sent).toEqual([])
  expect(state.downloadState.value).toBe('connecting')
  id.value = 'B'
  expect(state.downloadState.value).toBe('idle')
  expect(Socket.all[1]?.readyState).toBe(3)
})

it('refreshes inventory once and shows both warnings after a confirmed installation', () => {
  vi.stubGlobal('WebSocket', Socket)
  const refreshProfiles = vi.fn().mockResolvedValue(undefined)
  const state = start(() => useEsimDownloadDialogs(computed(() => 'test'), refreshProfiles))
  state.startDownload({
    seId: 'se1',
    smdp: 'smdp.example',
    activationCode: '',
    confirmationCode: '',
  })
  const socket = Socket.all[0]
  if (!socket) throw new Error('missing download socket')
  const completion = {
    data: JSON.stringify({ type: 'completed', notificationPending: true, recordNotSaved: true }),
  }
  socket.onmessage?.(completion)
  socket.onmessage?.(completion)
  expect(refreshProfiles).toHaveBeenCalledExactlyOnceWith('test')
  expect(state.downloadResult.value).toMatchObject({
    tone: 'success',
    notificationPending: true,
    recordNotSaved: true,
  })
})

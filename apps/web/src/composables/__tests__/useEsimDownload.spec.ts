import { enableAutoUnmount, mount } from '@vue/test-utils'
import { computed, ref, watch } from 'vue'
import { afterEach, expect, it, vi } from 'vitest'
import { useEsimDownload } from '@/composables/useEsimDownload'
import { useEsimDownloadDialogs } from '@/composables/useEsimDownloadDialogs'
import { invalidateSession } from '@/lib/authSession'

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
  message(payload: unknown) {
    this.onmessage?.({ data: JSON.stringify(payload) })
  }
}

function openDownload() {
  vi.stubGlobal('WebSocket', Socket)
  const state = start(() => useEsimDownload(ref('target')))
  state.startDownload(
    { seId: 'se', smdp: 'smdp.example', activationCode: '', confirmationCode: '' },
    () => true,
  )
  const socket = Socket.all[0]
  if (!socket) throw new Error('missing download socket')
  socket.onopen?.()
  return { state, socket }
}

it.each([
  { type: 'preview' },
  { type: 'error', message: 42 },
  { type: 'completed', recordNotSaved: 'false' },
])('closes the download on a malformed $type event', (frame) => {
  vi.useFakeTimers()
  const { state, socket } = openDownload()
  socket.message({ type: 'progress', stage: 'Installing' })
  socket.message(frame)
  expect(state.downloadState.value).toBe('error')
  expect(state.errorType.value).toBe('failed')
  expect(socket.readyState).toBe(3)
  expect(vi.getTimerCount()).toBe(0)
  state.confirmPreview(true)
  expect(socket.sent).toHaveLength(1)
})

it('keeps prompts open across progress and fails an undelivered reply', () => {
  const { state, socket } = openDownload()
  socket.message({ type: 'future_event', profile: { newField: true } })
  expect(state.downloadState.value).toBe('connecting')
  socket.message({
    type: 'preview',
    profile: {
      iccid: '8901',
      profileName: 'Travel',
      serviceProviderName: 'Example',
      profileState: 'disabled',
      profileOwner: { mcc: '208', mnc: '09' },
    },
  })
  socket.message({ type: 'progress', stage: 'Authenticating Server' })
  expect(state.downloadState.value).toBe('preview')
  state.confirmPreview(true)
  expect(JSON.parse(socket.sent[1] ?? '')).toEqual({ type: 'confirm', accept: true })
  socket.message({ type: 'confirmation_code_required' })
  socket.message({ type: 'progress', stage: 'Installing' })
  expect(state.downloadState.value).toBe('confirmation')
  socket.readyState = 2
  state.submitConfirmationCode('1234')
  expect(state.downloadState.value).toBe('error')
  expect(state.errorType.value).toBe('disconnected')
  expect(socket.sent).toHaveLength(2)
})

it('a delayed close after cancel cannot disconnect the next download', () => {
  vi.stubGlobal('WebSocket', Socket)
  const state = start(() => useEsimDownload(ref('test')))
  const payload = { seId: 'dummy', smdp: '', activationCode: '', confirmationCode: '' }
  state.startDownload(payload, () => true)
  state.cancelDownload()
  state.startDownload(payload, () => true)
  expect(state.downloadState.value).toBe('connecting')
  Socket.all[0]?.onclose?.()
  expect(state.errorType.value).toBe('none')
  expect(Socket.all[1]?.readyState).toBe(1)
})

it('rejects a changed download target before sending the start command', () => {
  vi.stubGlobal('WebSocket', Socket)
  const refreshProfiles = vi.fn()
  const state = start(() =>
    useEsimDownloadDialogs(
      computed(() => 'target'),
      refreshProfiles,
    ),
  )
  const eid = ref('original')
  state.startDownload(
    { seId: 'default', smdp: 'smdp.example', activationCode: '', confirmationCode: '' },
    () => eid.value === 'original',
  )
  const socket = Socket.all[0]
  if (!socket) throw new Error('missing download socket')
  eid.value = 'replacement'
  socket.onopen?.()
  expect(socket.sent).toEqual([])
  expect(socket.readyState).toBe(3)
  expect(state.downloadResult.value?.message).toBe('errors.conflict')
  expect(refreshProfiles).not.toHaveBeenCalled()
})

it('stops installation timers and ignores stale callbacks after switching', () => {
  vi.useFakeTimers()
  vi.stubGlobal('WebSocket', Socket)
  const id = ref('A')
  const onCompleted = vi.fn()
  const state = start(() => useEsimDownload(id, { onCompleted }))
  const payload = { seId: 'test', smdp: '', activationCode: '', confirmationCode: '' }
  state.startDownload(payload, () => true)
  const previous = Socket.all[0]
  if (!previous) throw new Error('missing socket')
  previous.onmessage?.({ data: JSON.stringify({ type: 'progress', stage: 'constructor' }) })
  expect(state.downloadStage.value).toBe('initializing')
  previous.onmessage?.({ data: JSON.stringify({ type: 'progress', stage: 'Installing' }) })
  expect(state.isActive.value).toBe(true)
  state.cancelDownload()
  vi.advanceTimersByTime(1200)
  expect(state.progress.value).toBe(0)
  state.startDownload(payload, () => true)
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
  const state = start(() =>
    useEsimDownloadDialogs(
      computed(() => 'test'),
      refreshProfiles,
    ),
  )
  const payload = { seId: 'se1', smdp: 'smdp.example', activationCode: '', confirmationCode: '' }
  state.startDownload(payload, () => true)
  const socket = Socket.all[0]
  if (!socket) throw new Error('missing download socket')
  socket.onopen?.()
  expect(socket.sent.map((message) => JSON.parse(message))).toEqual([{ type: 'start', ...payload }])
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

it('keeps the next download open and refreshes the original modem after a synchronous retry', () => {
  vi.stubGlobal('WebSocket', Socket)
  const modemId = ref('first')
  const refresh = vi.fn().mockResolvedValue(undefined)
  const state = start(() =>
    useEsimDownloadDialogs(
      computed(() => modemId.value),
      refresh,
    ),
  )
  const payload = { seId: 'se', smdp: 'smdp.example', activationCode: '', confirmationCode: '' }
  const stop = watch(
    state.isResultModalOpen,
    (open) => {
      if (open && modemId.value === 'first') {
        modemId.value = 'second'
        state.startDownload(payload, () => true)
      }
    },
    { flush: 'sync' },
  )
  try {
    state.startDownload(payload, () => true)
    const first = Socket.all[0]
    if (!first) throw new Error('missing first download')
    first.onopen?.()
    first.message({ type: 'completed' })
    expect(first.readyState).toBe(3)
    const second = Socket.all[1]
    if (!second) throw new Error('missing second download')
    expect(second.readyState).toBe(Socket.OPEN)
    expect(state.progress.value).toBe(10)
    expect(refresh.mock.calls).toEqual([['first']])

    first.message({ type: 'completed' })
    second.onopen?.()
    expect(second.sent.map((frame) => JSON.parse(frame))).toEqual([{ type: 'start', ...payload }])
    second.message({ type: 'completed' })
    expect(state.progress.value).toBe(100)
    expect(refresh.mock.calls).toEqual([['first'], ['second']])
  } finally {
    stop()
  }
})

it('discards a completion refresh when the result observer changes the login', () => {
  vi.stubGlobal('WebSocket', Socket)
  const refresh = vi.fn().mockResolvedValue(undefined)
  const state = start(() =>
    useEsimDownloadDialogs(
      computed(() => 'target'),
      refresh,
    ),
  )
  const stop = watch(
    state.isResultModalOpen,
    (open) => {
      if (open) invalidateSession()
    },
    { flush: 'sync' },
  )
  try {
    const payload = { seId: 'se', smdp: 'smdp.example', activationCode: '', confirmationCode: '' }
    state.startDownload(payload, () => true)
    const socket = Socket.all[0]
    if (!socket) throw new Error('missing download')
    socket.onopen?.()
    socket.message({ type: 'completed' })
    expect(state.isResultModalOpen.value).toBe(false)
    expect(refresh).not.toHaveBeenCalled()
  } finally {
    stop()
  }
})

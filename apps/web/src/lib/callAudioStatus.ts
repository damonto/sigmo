export type AudioStatus = 'idle' | 'preparing' | 'connecting' | 'ready' | 'closed' | 'error'

export type AudioStatusEvent =
  | { type: 'prepare' }
  | { type: 'idle_after_prepare' }
  | { type: 'connect' }
  | { type: 'ready' }
  | { type: 'closed' }
  | { type: 'error' }
  | { type: 'peer_closed' }

export const reduceAudioStatus = (current: AudioStatus, event: AudioStatusEvent): AudioStatus => {
  switch (event.type) {
    case 'prepare':
      return 'preparing'
    case 'idle_after_prepare':
      return current === 'preparing' ? 'idle' : current
    case 'connect':
      return 'connecting'
    case 'ready':
      return 'ready'
    case 'closed':
      return 'closed'
    case 'error':
      return 'error'
    case 'peer_closed':
      return current === 'error' ? 'error' : 'closed'
  }
}

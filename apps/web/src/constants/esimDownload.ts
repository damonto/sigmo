/** UI states for a direct eSIM download, including the two user prompts. */
export const DOWNLOAD_STATE = {
  idle: 'idle',
  connecting: 'connecting',
  progress: 'progress',
  preview: 'preview',
  confirmation: 'confirmation',
  completed: 'completed',
  error: 'error',
} as const

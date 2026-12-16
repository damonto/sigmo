import { detectLocale } from '@/i18n/locale'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'

import { createApiError, isLocalAuthenticationError } from './apiProblem'
import { expireSession, sessionRevision } from './authSession'
import { notifyError } from './notify'

export { createApiError } from './apiProblem'
export type { ApiError } from './apiProblem'

const titleFromStatus = (status?: number) => {
  const titles = detectLocale() === 'zh' ? zh.http : en.http
  switch (status) {
    case 400:
    case 422:
      return titles.invalid
    case 401:
      return titles.unauthorized
    case 404:
      return titles.missing
    case 408:
      return titles.timeout
    case 409:
      return titles.conflict
    case 429:
      return titles.rate
    default:
      if (typeof status === 'number' && status >= 500) {
        return titles.server
      }
      return titles.error
  }
}

export const localizeErrorMessage = (error: unknown, defaultMessage = 'An error occurred') => {
  if (error && typeof error === 'object') {
    if ('error_code' in error && typeof error.error_code === 'string') {
      const messages: Record<string, string> = detectLocale() === 'zh' ? zh.errors : en.errors
      const translated = messages[error.error_code]
      if (translated) return translated
    }
    if ('message' in error && typeof error.message === 'string') return error.message
  }
  return defaultMessage
}

/** Shows localized feedback without logging response bodies or form values. */
export const handleError = (error: unknown, defaultMessage = 'An error occurred') => {
  const status = error && typeof error === 'object' && 'status' in error ? error.status : undefined
  const title = titleFromStatus(typeof status === 'number' ? status : undefined)
  notifyError(title, localizeErrorMessage(error, defaultMessage))
}

/** Stale requests still reject, but cannot expire or notify a later session. */
export function handleResponseError(
  response: Response,
  data: unknown,
  { revision, quiet }: { revision: number; quiet: boolean },
) {
  const problem = createApiError(response, data)
  if (revision === sessionRevision()) {
    if (isLocalAuthenticationError(problem)) expireSession()
    // Removable cards may advertise eUICC support without exposing an ISD-R application.
    if (!quiet && problem.error_code !== 'euicc_not_supported') {
      handleError(problem)
      console.error('[API]', problem.status, problem.error_code, problem.request_id)
    }
  }
  return Object.assign(new Error(problem.message), problem)
}

import { detectLocale } from '@/i18n/locale'
import { API_ACCEPT } from './apiProblem'

/** Uses the UI language for server-generated notifications as well as API responses. */
export const requestHeaders = (options: RequestInit = {}) => {
  const headers = new Headers(options.headers)
  if (!headers.has('Accept')) headers.set('Accept', API_ACCEPT)
  headers.set('X-Sigmo-Locale', detectLocale())

  const hasBody = options.body !== undefined && options.body !== null
  if (hasBody && !(options.body instanceof FormData) && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }
  return headers
}

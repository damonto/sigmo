import { createFetch } from '@vueuse/core'

import { apiBaseUrl } from './apiUrl'
import { sessionRevision } from './authSession'
import { createApiError, fetchWithBoundedErrors } from './apiProblem'
import { handleError, handleResponseError } from './errorHandler'
import { requestHeaders } from './requestHeaders'

const baseUrl = apiBaseUrl()

const useFetch = createFetch({
  baseUrl,
  options: {
    immediate: false,
    fetch: fetchWithBoundedErrors,
    beforeFetch({ options }) {
      options.headers = requestHeaders(options)
      return { options }
    },
  },
  fetchOptions: { mode: 'same-origin', credentials: 'same-origin' },
})

function useApiRequest<T>(url: string, options: RequestInit = {}, quiet = false) {
  const revision = sessionRevision()
  return useFetch<T>(url, options, {
    async onFetchError({ response, error, data, context }) {
      const signal = context.options.signal
      signal?.throwIfAborted()
      if (!response) {
        if (!quiet && revision === sessionRevision()) handleError(error, 'Network error occurred')
        throw error || new Error('Request failed')
      }
      if (response.ok) return { response, error, data }
      const body = await response.text().catch(() => undefined)
      signal?.throwIfAborted()
      throw handleResponseError(response, body, { revision, quiet })
    },
  })
}

export async function fetchBlob(url: string): Promise<Blob> {
  const request = useApiRequest<Blob>(url).blob()
  await request.execute(true)
  if (!request.data.value) throw new Error('Empty download')
  return request.data.value
}

const parseResponseText = <T>(value: string | null) => {
  if (!value?.trim()) return undefined
  return JSON.parse(value) as T
}

export const fetchJson = async <T>(
  url: string,
  options?: RequestInit,
  quiet = false,
): Promise<T | undefined> => {
  const signal = options?.signal
  signal?.throwIfAborted()
  const request = useApiRequest<string>(url, options, quiet).text()

  // VueUse supplies its own signal on execute. Forward caller cancellation to it.
  const abort = () => request.abort(signal?.reason)
  signal?.addEventListener('abort', abort, { once: true })
  try {
    await request.execute(true)
    signal?.throwIfAborted()
    return parseResponseText<T>(request.data.value)
  } finally {
    signal?.removeEventListener('abort', abort)
  }
}

// Expected restart windows must not pass through the global error notifier.
export const fetchJsonQuietly = async <T>(url: string, options: RequestInit = {}): Promise<T> => {
  const response = await fetchWithBoundedErrors(`${baseUrl}/${url.replace(/^\/+/, '')}`, {
    ...options,
    headers: requestHeaders(options),
    mode: 'same-origin',
    credentials: 'same-origin',
  })
  if (!response.ok) {
    const error = createApiError(response, await response.text())
    throw Object.assign(new Error(error.message), error)
  }

  const data = parseResponseText<T>(await response.text())
  if (data === undefined) throw new Error('request returned an empty response')
  return data
}

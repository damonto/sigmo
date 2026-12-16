import { ref } from 'vue'

const revision = ref(0)

/** sessionRevision lets pending views discard data from a previous login. */
export const sessionRevision = (): number => revision.value

/** invalidateSession invalidates local view state without pretending to revoke a cookie. */
export const invalidateSession = (): void => {
  revision.value += 1
}

let onExpired: (() => Promise<void>) | undefined
let redirect: Promise<void> | undefined

/** Installs the application's single sign-in transition outside the request adapter. */
export function setSessionExpiredHandler(handler: () => Promise<void>) {
  onExpired = handler
}

/** Coalesces simultaneous expiry reports until the sign-in transition completes. */
export function expireSession() {
  if (redirect) return
  invalidateSession()
  if (onExpired) {
    redirect = onExpired()
      .catch(() => console.warn('Unable to open sign-in page'))
      .finally(() => {
        redirect = undefined
      })
  }
}

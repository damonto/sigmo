import { onScopeDispose, ref, watch } from 'vue'
import type { NavigationGuard } from 'vue-router'
import { sessionRevision } from '@/lib/authSession'

interface PageWork {
  busy: () => boolean
  dirty: () => boolean
}

let page: PageWork | undefined
let resolveLeave: ((leave: boolean) => void) | undefined
export const confirmingLeave = ref(false)

/** Completes exactly one pending navigation, including Escape and forced logout. */
export function resolveNavigation(leave: boolean) {
  const resolve = resolveLeave
  resolveLeave = undefined
  confirmingLeave.value = false
  resolve?.(leave && !page?.busy())
}

/** Checks the current page after access checks, including same-route device switches. */
export const protectPageWork: NavigationGuard = (to, from) => {
  if (to.name === 'auth' || (to.name === from.name && to.params.id === from.params.id)) return
  if (page?.busy() || resolveLeave) return false
  if (!page?.dirty()) return
  return new Promise<boolean>((resolve) => {
    resolveLeave = resolve
    confirmingLeave.value = true
  })
}

/** Protects the active route's explicit draft or operation, never a previous login. */
export function useNavigationGuard(busy: () => boolean, dirty: () => boolean = () => false) {
  const owner = { busy, dirty }
  page = owner
  const unload = (event: BeforeUnloadEvent) => {
    if (page !== owner || (!busy() && !dirty())) return
    event.preventDefault()
    event.returnValue = true
  }
  window.addEventListener('beforeunload', unload)
  watch(
    sessionRevision,
    () => {
      if (page === owner) resolveNavigation(false)
    },
    { flush: 'sync' },
  )
  onScopeDispose(() => {
    window.removeEventListener('beforeunload', unload)
    if (page !== owner) return
    page = undefined
    resolveNavigation(false)
  })
}

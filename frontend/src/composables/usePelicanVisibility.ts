import { ref, shallowRef } from 'vue'
import { getPelicanVisibility, type PelicanVisibility } from '@/api/pelicanShowcase'

/**
 * usePelicanVisibility.ts shares gallery visibility between route guards and
 * the sidebar for the current viewer. Readers can reuse one pending request
 * and a recent result instead of launching independent lookups whenever
 * navigation changes. A change of account clears the previous viewer's state.
 *
 * A pending response belongs to the viewer that started the read. Clearing
 * the session or publishing settings confirmed by the server cancels obsolete
 * work. This prevents an older response from making a hidden gallery visible
 * again after an administrator saves a change or the browser switches
 * accounts.
 */

export const PELICAN_VISIBILITY_INTERVAL = 30_000
export const pelicanViewerId = ref<number | null>(null)
export const pelicanVisibility = shallowRef<PelicanVisibility | null>(null)
let checkedAt = 0
let pending: { controller: AbortController; promise: Promise<PelicanVisibility | null> } | null =
  null

function cancelRead() {
  pending?.controller.abort()
  pending = null
}

export function clearPelicanVisibility() {
  cancelRead()
  pelicanVisibility.value = null
  pelicanViewerId.value = null
  checkedAt = 0
}

// setPelicanVisibility publishes confirmed settings immediately to the sidebar
// and the API instructions after a successful update.
export function setPelicanVisibility(settings: PelicanVisibility) {
  cancelRead()
  pelicanVisibility.value = {
    enabled: settings.enabled === true,
    api_enabled: settings.enabled === true && settings.api_enabled === true,
  }
  checkedAt = Date.now()
}

// readPelicanVisibility shares one pending lookup between the router and
// sidebar. Changing accounts cancels the previous request and prevents
// publication into a new session.
export function readPelicanVisibility(
  userId: number,
  force = false,
): Promise<PelicanVisibility | null> {
  if (pelicanViewerId.value !== userId) {
    clearPelicanVisibility()
    pelicanViewerId.value = userId
  }
  if (pending) return pending.promise
  if (!force && pelicanVisibility.value && Date.now() - checkedAt < PELICAN_VISIBILITY_INTERVAL)
    return Promise.resolve(pelicanVisibility.value)
  const controller = new AbortController()
  const promise = getPelicanVisibility(controller.signal)
    .then((settings) => {
      if (!controller.signal.aborted) {
        pelicanVisibility.value = {
          enabled: settings.enabled === true,
          api_enabled: settings.enabled === true && settings.api_enabled === true,
        }
        checkedAt = Date.now()
      }
      return pelicanViewerId.value === userId ? pelicanVisibility.value : null
    })
    .catch(() =>
      controller.signal.aborted && pelicanViewerId.value === userId
        ? pelicanVisibility.value
        : null,
    )
    .finally(() => {
      if (pending?.controller === controller) pending = null
    })
  pending = { controller, promise }
  return promise
}

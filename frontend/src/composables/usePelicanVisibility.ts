import { ref, shallowRef } from 'vue'
import { getPelicanVisibility, type PelicanVisibility } from '@/api/pelicanShowcase'

/**
 * usePelicanVisibility.ts shares showcase visibility between navigation guards,
 * the sidebar, and settings consumers. Reads are scoped to the current account,
 * so replacing that identity cancels pending transport and rejects obsolete
 * responses before they can publish another session's settings. Successful
 * writes publish the server-confirmed values used by the interface.
 *
 * Consumers reuse the same pending read rather than issuing competing requests
 * for one session. This keeps access decisions and navigation presentation tied
 * to the same visibility record while allowing a later account to begin its own
 * independent loading lifecycle.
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

// setPelicanVisibility publishes server-confirmed showcase settings and cancels
// pending visibility reads. API visibility requires the showcase itself to be
// enabled, and the refreshed timestamp lets later readers reuse the confirmed
// value.
export function setPelicanVisibility(settings: PelicanVisibility) {
  cancelRead()
  pelicanVisibility.value = {
    enabled: settings.enabled === true,
    api_enabled: settings.enabled === true && settings.api_enabled === true,
  }
  checkedAt = Date.now()
}

// readPelicanVisibility returns account-scoped showcase settings, sharing an
// active read between guards and sidebar consumers. A different user clears old
// settings and cancels the previous read; a fresh cached value is reused unless
// force requests a refresh.
//
// Only a nonaborted request publishes settings. Responses for a replaced
// account return null instead of that account's data, and failures also return
// null unless cancellation can reuse the current account's already confirmed
// visibility. Completion clears only the matching pending request.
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

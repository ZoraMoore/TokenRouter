import type { PelicanModel } from '@/api/pelicanTests'

/**
 * usePelicanResource.ts wraps keyed resource loading for pelican plans and
 * samples. Poll intervals follow the current run state, allowing queued or
 * running work to refresh more frequently while scheduled sampling and manual
 * review use slower background reads.
 */

export { useKeyedResource as usePelicanResource } from '@/composables/useKeyedResource'

export const PELICAN_SLOW_POLL_MS = 30_000
type PollablePlan = Pick<PelicanModel, 'run_state' | 'enabled'> &
  Partial<Pick<PelicanModel, 'latest' | 'artworks'>>

// pelicanPollDelay chooses the refresh interval for the supplied plan states.
// Queued or running plans use the fast interval, enabled plans and pending
// reviews use thirty seconds, and inactive completed lists return undefined.
export function pelicanPollDelay(plans: readonly PollablePlan[]): number | undefined {
  if (plans.some((plan) => plan.run_state === 'queued' || plan.run_state === 'running')) return 2500
  if (
    plans.some(
      (plan) =>
        plan.enabled ||
        plan.latest?.status === 'pending_review' ||
        plan.artworks?.some((art) => art.status === 'pending_review'),
    )
  )
    return PELICAN_SLOW_POLL_MS
}

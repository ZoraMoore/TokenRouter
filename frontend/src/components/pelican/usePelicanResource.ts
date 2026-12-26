import type { PelicanModel } from '@/api/pelicanTests'

/**
 * usePelicanResource.ts connects Pelican views to the shared keyed resource
 * reader and chooses how soon to poll again. Queued or running samples need
 * frequent updates, while scheduled work and reviews can use the longer
 * refresh interval.
 */

export { useKeyedResource as usePelicanResource } from '@/composables/useKeyedResource'

export const PELICAN_SLOW_POLL_MS = 30_000
type PollablePlan = Pick<PelicanModel, 'run_state' | 'enabled'> &
  Partial<Pick<PelicanModel, 'latest' | 'artworks'>>

// pelicanPollDelay uses a shorter interval for queued or running plans. Waiting
// for the next sample or a review uses a thirty-second interval.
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

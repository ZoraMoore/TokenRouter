import { ref, watch, type Ref } from 'vue'
import { adminAPI } from '@/api/admin'
import type { ProviderOperation } from '@/api/admin/providers'

/**
 * useProviderOperationPolling.ts refreshes pending provider operations while
 * their dialog is active. A selection can span several pages of accounts, so
 * each poll takes the queued and running items in bounded batches. Settled
 * results retain a position and operation ID to check against the current
 * selection before updating an entry.
 *
 * Closing the dialog aborts the current reads and clears the follow-up timer.
 * Completed operations and tasks requiring intervention leave the polling
 * set. A failed read can be reported without discarding successful results
 * from other items in the same batch.
 */

const POLL_INTERVAL_MS = 2500
const POLL_CONCURRENCY = 8

// isProviderOperationPending reports whether queued or running work needs
// polling. Operations requiring intervention remain available to the
// administrator.
export function isProviderOperationPending(operation: ProviderOperation): boolean {
  return operation.state === 'queued' || operation.state === 'running'
}

// useProviderOperationPolling refreshes tasks while the dialog is visible.
// Closing the dialog cancels in-flight reads and clears the next timer.
export function useProviderOperationPolling(
  operations: Ref<ProviderOperation[]>,
  enabled: () => boolean,
) {
  const refreshFailed = ref(false)

  watch(
    () => enabled() && operations.value.some(isProviderOperationPending),
    (active, _previous, onCleanup) => {
      refreshFailed.value = false
      if (!active) return

      const controller = new AbortController()
      let timer: ReturnType<typeof setTimeout> | undefined
      onCleanup(() => {
        controller.abort()
        clearTimeout(timer)
      })

      const poll = async () => {
        const pending = operations.value
          .map((operation, index) => ({ operation, index }))
          .filter(({ operation }) => isProviderOperationPending(operation))
        let failed = false
        // Limit concurrent requests by reading operations in batches when a
        // relogin selection spans several provider pages.
        for (
          let offset = 0;
          offset < pending.length && !controller.signal.aborted;
          offset += POLL_CONCURRENCY
        ) {
          const batch = pending.slice(offset, offset + POLL_CONCURRENCY)
          const results = await Promise.allSettled(
            batch.map(({ operation }) =>
              adminAPI.providers.getOperation(operation.id, controller.signal),
            ),
          )
          if (controller.signal.aborted) return
          results.forEach((result, position) => {
            const { operation, index } = batch[position]
            if (result.status === 'rejected') {
              failed = true
            } else if (operations.value[index]?.id === operation.id) {
              operations.value[index] = result.value
            }
          })
        }
        refreshFailed.value = failed
        if (operations.value.some(isProviderOperationPending))
          timer = setTimeout(poll, POLL_INTERVAL_MS)
      }

      void poll()
    },
    { immediate: true },
  )

  return refreshFailed
}

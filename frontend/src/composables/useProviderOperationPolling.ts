import { ref, watch, type Ref } from 'vue'
import { adminAPI } from '@/api/admin'
import type { ProviderOperation } from '@/api/admin/providers'

/**
 * useProviderOperationPolling.ts polls queued and running provider operations
 * while their owner is active. Requests are batched to bound concurrency for
 * large cross-page selections, and hiding the owner cancels pending requests and
 * timers until it becomes visible again.
 */

const POLL_INTERVAL_MS = 2500
const POLL_CONCURRENCY = 8

// isProviderOperationPending reports whether an operation remains queued or
// running. Tasks needing administrator attention are excluded because further
// action belongs to the administrator rather than automatic polling.
export function isProviderOperationPending(operation: ProviderOperation): boolean {
  return operation.state === 'queued' || operation.state === 'running'
}

// useProviderOperationPolling refreshes the owner's queued and running
// operations while active. Hiding the owner cancels requests and timers;
// visible refreshes batch identifiers to bound concurrency for large selections
// spanning multiple provider pages.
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
        // Relogin selections can span many pages, so load operations in batches
        // to bound the number of concurrent requests.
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

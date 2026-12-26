import { ref, shallowRef, watch } from 'vue'

/**
 * useKeyedResource.ts loads a resource for a reactive key and exposes the
 * data, loading state, failure flag and explicit refresh action. Changing the
 * key discards the previous resource. Increasing the revision for the same
 * key retains the last value so a refresh can run without blanking the view.
 *
 * Each read owns an abort controller and a possible follow-up timer. Watch
 * cleanup cancels both. Success, failure and completion check cancellation
 * before publishing state. A timer is scheduled only after the request
 * settles and only when there is data to guide the next delay. Failed
 * refreshes use a longer minimum delay.
 */

// useKeyedResource cancels a read when its key changes. Refreshing the same key
// retains the last successful value until a replacement arrives.
export function useKeyedResource<K, T>(
  keyFor: () => K | null,
  read: (key: K, signal: AbortSignal) => Promise<T>,
  pollDelay?: (data: T) => number | undefined,
) {
  const data = shallowRef<T | null>(null)
  const loading = ref(false)
  const failed = ref(false)
  const revision = ref(0)

  watch(
    [keyFor, revision],
    async ([key], previous, onCleanup) => {
      if (key !== previous?.[0]) data.value = null
      failed.value = false
      loading.value = key !== null
      if (key === null) return

      const controller = new AbortController()
      let timer: number | undefined
      onCleanup(() => {
        controller.abort()
        window.clearTimeout(timer)
      })
      try {
        const result = await read(key, controller.signal)
        if (!controller.signal.aborted) data.value = result
      } catch {
        if (!controller.signal.aborted) failed.value = true
      } finally {
        if (!controller.signal.aborted) {
          loading.value = false
          // Start the timer only after the request settles. Back off failed
          // refreshes while retaining the current key's data.
          const delay = data.value === null ? undefined : pollDelay?.(data.value)
          if (delay !== undefined) {
            timer = window.setTimeout(refresh, failed.value ? Math.max(delay, 10_000) : delay)
          }
        }
      }
    },
    { immediate: true },
  )

  function refresh() {
    revision.value++
  }

  return { data, loading, failed, refresh }
}

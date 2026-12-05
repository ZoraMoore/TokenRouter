import { ref, shallowRef, watch } from 'vue'

// useKeyedResource.ts loads and refreshes a resource selected by a reactive key.
// Changing keys cancels the previous request, while refreshing one key retains
// its existing data. Results publish only while their request remains active,
// preventing obsolete responses from replacing the currently selected resource.
//
// Each watcher execution owns its abort controller and polling timer. Cleanup
// cancels both before another execution takes over. Polling begins after a
// request completes, and failures retain already loaded data while using a
// slower retry interval to avoid overlapping reads or discarding usable results.

// useKeyedResource exposes data, loading state, failure state, and manual
// refresh for a reactive resource key. A null key disables loading; changing
// keys clears the previous data, while refreshing one key retains it. The
// composable must run inside a reactive scope that owns its watcher cleanup.
//
// Each request owns an abort controller and poll timer. Cleanup cancels both,
// and aborted responses cannot publish results or schedule another poll.
// Polling starts after completion, retaining existing data on failure and
// applying a minimum retry delay to failed polls.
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
          // Start the timer only after completion; failed polls slow down while
          // retaining the data already loaded for the same key.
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

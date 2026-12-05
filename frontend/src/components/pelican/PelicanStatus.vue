<template>
  <span
    class="badge whitespace-nowrap"
    :class="probe && status === 'suspected' ? 'badge-warning' : colors[status]"
  >
    {{ t(probe ? `pelicanTests.probe.status.${status}` : `pelicanTests.status.${status}`) }}
  </span>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { PelicanStatus } from '@/api/pelicanTests'

/**
 * PelicanStatus.vue maps pelican result states to translated labels and visual
 * treatments. Pending review and inconclusive observations remain distinct,
 * allowing the same result status presentation to be reused in administrator
 * tests and user artwork views.
 */

defineProps<{ status: PelicanStatus; probe?: boolean }>()
const { t } = useI18n()

// Samples awaiting review use a warning color; inconclusive samples use a
// neutral color to distinguish the two states.
const colors: Record<PelicanStatus, string> = {
  pending_review: 'badge-warning',
  passed: 'badge-success',
  suspected: 'badge-danger',
  inconclusive: 'badge-gray',
}
</script>

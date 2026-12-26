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
 * PelicanStatus.vue displays the translated status of a Pelican result with
 * its corresponding color. Results awaiting review use an attention color,
 * while samples without a conclusive verdict remain neutral so viewers can
 * distinguish those two cases.
 */

defineProps<{ status: PelicanStatus; probe?: boolean }>()
const { t } = useI18n()

// Pending reviews use an attention color while indeterminate samples use a
// neutral one.
const colors: Record<PelicanStatus, string> = {
  pending_review: 'badge-warning',
  passed: 'badge-success',
  suspected: 'badge-danger',
  inconclusive: 'badge-gray',
}
</script>

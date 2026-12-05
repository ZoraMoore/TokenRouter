<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import Skeleton from '@/components/common/Skeleton.vue'

// ModelMarketplaceSkeleton.vue supplies loading placeholders for marketplace
// groups and model cards. Its grid follows the loaded page's responsive
// breakpoints, while one translated status label exposes loading to assistive
// technology and decorative placeholder content remains hidden.

// The localized status label names the whole loading region; its repeated
// visual skeleton cards are decorative rather than independently announced content.
const { t } = useI18n()
</script>

<template>
  <!--Narrow-screen group selectors and wide-screen sidebars each reserve space at their actual control position. -->
  <div
    class="grid min-w-0 items-start gap-4 md:grid-cols-[12rem_minmax(0,1fr)] xl:grid-cols-[15rem_minmax(0,1fr)]"
    role="status"
    :aria-label="t('common.loading')"
    aria-busy="true"
    data-testid="marketplace-skeleton"
  >
    <div class="card space-y-3 p-4" aria-hidden="true">
      <Skeleton width="50%" :height="20" />
      <Skeleton class="md:hidden" :height="36" />
      <div class="hidden gap-1 md:grid">
        <Skeleton v-for="item in 4" :key="item" :height="36" />
      </div>
    </div>
    <section class="card min-w-0" aria-hidden="true">
      <div class="card-header space-y-3 p-4 md:px-5">
        <div class="flex items-center gap-3">
          <Skeleton :width="48" :height="48" />
          <div class="flex-1 space-y-2">
            <Skeleton width="40%" :height="20" />
            <Skeleton width="60%" :height="16" />
          </div>
        </div>
        <div class="flex gap-2">
          <Skeleton :width="72" :height="24" />
          <Skeleton :width="96" :height="24" />
        </div>
      </div>
      <div class="flex items-center gap-2 px-4 pt-4 md:px-5">
        <Skeleton width="50%" :height="36" />
        <Skeleton :width="36" :height="36" />
      </div>
      <div class="grid grid-cols-[repeat(auto-fill,minmax(min(100%,17rem),1fr))] gap-4 p-4 md:px-5">
        <div
          v-for="model in 3"
          :key="model"
          class="min-w-0 rounded-surface border border-gray-200 p-4 dark:border-dark-600"
        >
          <div class="flex items-center justify-between gap-2">
            <Skeleton width="45%" :height="20" />
            <div class="flex gap-1">
              <Skeleton v-for="tag in 3" :key="tag" :width="20" :height="20" />
            </div>
          </div>
          <div class="mt-1 flex items-center gap-1.5">
            <Skeleton :width="24" :height="18" />
            <Skeleton :width="62" :height="12" />
            <Skeleton :width="12" :height="12" />
          </div>
          <div class="mt-4 space-y-2">
            <div
              v-for="quote in 2"
              :key="quote"
              class="flex min-h-5 items-center justify-between gap-3"
            >
              <Skeleton :width="68" :height="14" />
              <Skeleton :width="86" :height="14" />
            </div>
          </div>
          <div
            class="mt-3 flex min-h-8 items-center justify-between gap-2 border-t border-gray-100 pt-3 dark:border-dark-700"
          >
            <Skeleton :width="144" :height="16" />
            <Skeleton :width="12" :height="12" />
          </div>
        </div>
      </div>
    </section>
  </div>
</template>

<template>
  <GoogleOneTap :enabled="googleOneTapEligible" :client-id="googleOneTapClientID" />

  <!-- Configured home content replaces the default landing page while retaining the independent One Tap control. -->
  <div v-if="homeContent" class="min-h-screen">
    <!-- HTTP(S) content is embedded directly as the configured full-page destination. -->
    <iframe
      v-if="isHomeContentUrl"
      :src="homeContent.trim()"
      class="h-screen w-full border-0"
      allowfullscreen
    ></iframe>
    <!-- Administrator-configured HTML is inserted directly; this rendering path performs no additional HTML sanitization. -->
    <div v-else v-html="homeContent"></div>
  </div>

  <!-- The built-in page supplies marketplace summaries when no custom home content is configured. -->
  <div
    v-else
    class="ba-theme-shell relative flex min-h-screen flex-col overflow-hidden pt-[var(--header-h)] text-gray-950 dark:text-white"
  >
    <div class="ba-theme-backdrop pointer-events-none fixed inset-0"></div>

    <!-- Share the application header while reserving its fixed height in the public page shell. -->
    <AppHeader public-page />

    <main
      v-content-reveal="motionRoute?.path"
      class="relative z-10 flex-1 px-6 pb-16 pt-16 md:px-8 md:pb-20"
    >
      <section class="mx-auto max-w-5xl text-center">
        <h1
          class="mx-auto max-w-4xl text-4xl font-bold leading-[1.05] tracking-tight text-gray-950 dark:text-white sm:text-5xl md:text-6xl lg:text-7xl"
        >
          {{ homeHeroTitle }}
        </h1>
        <p class="mx-auto mt-6 max-w-2xl text-lg leading-8 text-gray-600 dark:text-dark-300">
          {{ homeHeroSubtitle }}
        </p>

        <div class="mt-8 grid grid-cols-1 gap-3 sm:mx-auto sm:w-fit sm:grid-cols-2 sm:gap-4">
          <router-link
            :to="isAuthenticated ? dashboardPath : '/login'"
            class="inline-flex min-h-11 min-w-[180px] items-center justify-center gap-2 rounded-control bg-primary-600 px-6 py-2 text-sm font-semibold text-white shadow-none transition hover:bg-primary-700"
          >
            {{ isAuthenticated ? t('home.goToDashboard') : t('home.getStarted') }}
            <Icon name="arrowRight" size="sm" :stroke-width="2" />
          </router-link>
          <router-link
            to="/models"
            class="inline-flex min-h-11 min-w-[180px] items-center justify-center gap-2 rounded-control border border-gray-200 bg-white px-6 py-2 text-sm font-semibold text-gray-900 shadow-sm transition hover:border-black/20 hover:text-primary-600 dark:border-dark-700 dark:bg-dark-900 dark:text-dark-100 dark:hover:border-primary-500"
          >
            {{ t('home.exploreMarketplace') }}
            <span class="relative flex h-5 w-5 items-center justify-center overflow-hidden">
              <MotionTransition name="home-marketplace-icon" mode="out-in">
                <ProviderIcon
                  v-if="homeMarketplaceButtonBrand"
                  :key="homeMarketplaceButtonBrand"
                  :brand="homeMarketplaceButtonBrand"
                  size="18px"
                />
                <Icon
                  v-else
                  key="marketplace-fallback"
                  name="sparkles"
                  size="sm"
                  class="text-primary-500"
                />
              </MotionTransition>
            </span>
          </router-link>
        </div>
      </section>

      <!--Default homepage statistics combine the public statistics endpoint with the model marketplace's available model catalog. -->
      <dl
        v-if="showHomeStats && homeStatsCards.length"
        class="mx-auto mt-16 grid max-w-4xl gap-4 text-center"
        :class="{
          'grid-cols-1': homeStatsCards.length === 1,
          'grid-cols-2': homeStatsCards.length > 1,
          'md:grid-cols-3': homeStatsCards.length === 3,
          'md:grid-cols-4': homeStatsCards.length === 4,
        }"
      >
        <div v-for="card in homeStatsCards" :key="card.key" class="flex flex-col gap-2 p-4">
          <dt class="text-sm text-gray-500 dark:text-dark-400">{{ card.label }}</dt>
          <dd
            class="order-first text-2xl font-bold tabular-nums tracking-tight text-gray-950 dark:text-white sm:text-3xl"
          >
            {{ card.value }}
          </dd>
        </div>
      </dl>
      <p
        v-else-if="showHomeStats && homeStatsError"
        class="mt-4 text-center text-sm text-gray-500 dark:text-dark-400"
      >
        {{ t('home.stats.unavailable') }}
      </p>

      <!-- Each link covers its card, and flexible text panels align the links along the bottom when descriptions wrap. -->
      <section class="mx-auto mt-20 grid max-w-7xl gap-5 sm:grid-cols-2 xl:grid-cols-4">
        <article
          class="group relative isolate flex flex-col overflow-hidden rounded-surface border border-gray-200 bg-white transition-colors duration-fast hover:border-black/20 focus-within:border-black/20 dark:border-dark-800 dark:bg-dark-900 dark:hover:border-dark-600"
        >
          <div
            class="relative h-44 shrink-0 overflow-hidden border-b border-gray-200 bg-[var(--page-bg)] dark:border-dark-800"
          >
            <div
              class="absolute inset-0 grid grid-rows-5 p-2 transition-transform duration-normal motion-safe:group-hover:scale-105"
            >
              <div
                v-for="row in homeProviderCloudRows"
                :key="row[0]"
                class="grid w-full grid-flow-col auto-cols-fr place-items-center justify-self-center even:w-4/5"
              >
                <span
                  v-for="brand in row"
                  :key="brand"
                  class="flex h-7 w-7 items-center justify-center rounded-full border border-gray-100 bg-white/95 text-gray-700 dark:border-dark-700 dark:bg-dark-900 dark:text-dark-100"
                >
                  <ProviderIcon :brand="brand" size="18px" />
                </span>
              </div>
            </div>
          </div>
          <div class="flex flex-1 flex-col p-5">
            <h2 class="text-base font-semibold text-gray-900 dark:text-white">
              {{ t('home.features.unifiedGateway') }}
            </h2>
            <p class="mt-2 text-sm leading-6 text-gray-600 dark:text-dark-300">
              {{ t('home.features.unifiedGatewayDesc') }}
            </p>
            <router-link
              to="/models"
              class="mt-auto inline-flex items-center gap-1 self-start pt-4 text-sm font-medium home-feature-link text-link"
            >
              {{ t('home.features.browseAll') }}
              <Icon name="arrowRight" size="xs" />
            </router-link>
          </div>
        </article>

        <article
          class="group relative isolate flex flex-col overflow-hidden rounded-surface border border-gray-200 bg-white transition-colors duration-fast hover:border-black/20 focus-within:border-black/20 dark:border-dark-800 dark:bg-dark-900 dark:hover:border-dark-600"
        >
          <div
            class="relative flex h-44 shrink-0 items-center justify-center overflow-hidden border-b border-gray-200 bg-[var(--page-bg)] dark:border-dark-800"
          >
            <div
              class="relative h-full w-full transition-transform duration-normal motion-safe:group-hover:scale-105"
            >
              <div
                class="absolute left-1/2 top-7 z-10 max-w-[82%] -translate-x-1/2 truncate rounded-control bg-gray-100 px-3.5 py-1.5 text-xs font-medium text-gray-800 dark:bg-dark-900 dark:text-dark-100"
              >
                {{ homeRouteLabel }}
              </div>
              <svg
                class="absolute left-1/2 top-12 h-24 w-[220px] -translate-x-1/2 text-gray-300 dark:text-dark-700"
                viewBox="0 0 220 110"
                fill="none"
                aria-hidden="true"
              >
                <path
                  d="M110 0V30"
                  stroke="currentColor"
                  stroke-width="1.35"
                  stroke-linecap="round"
                />
                <path
                  d="M110 30C110 60 28 52 28 84M110 30C110 55 110 64 110 84M110 30C110 60 192 52 192 84"
                  stroke="currentColor"
                  stroke-width="1.35"
                  stroke-linecap="round"
                />
              </svg>
              <div
                class="absolute bottom-6 left-1/2 flex w-[190px] -translate-x-1/2 justify-between"
              >
                <span
                  v-for="brand in homeRouteProviderBrands"
                  :key="brand"
                  class="flex h-9 w-9 items-center justify-center rounded-control border border-gray-100 bg-white text-gray-700 dark:border-dark-700 dark:bg-dark-900 dark:text-dark-100"
                >
                  <ProviderIcon :brand="brand" size="20px" />
                </span>
              </div>
            </div>
          </div>
          <div class="flex flex-1 flex-col p-5">
            <h2 class="text-base font-semibold text-gray-900 dark:text-white">
              {{ t('home.features.multiProvider') }}
            </h2>
            <p class="mt-2 text-sm leading-6 text-gray-600 dark:text-dark-300">
              {{ t('home.features.multiProviderDesc') }}
            </p>
            <router-link
              :to="isAuthenticated ? dashboardPath : '/login'"
              class="mt-auto inline-flex items-center gap-1 self-start pt-4 text-sm font-medium home-feature-link text-link"
            >
              {{ t('home.features.learnMore') }}
              <Icon name="arrowRight" size="xs" />
            </router-link>
          </div>
        </article>

        <article
          class="group relative isolate flex flex-col overflow-hidden rounded-surface border border-gray-200 bg-white transition-colors duration-fast hover:border-black/20 focus-within:border-black/20 dark:border-dark-800 dark:bg-dark-900 dark:hover:border-dark-600"
        >
          <div
            class="flex h-44 shrink-0 items-center justify-center overflow-hidden border-b border-gray-200 bg-[var(--page-bg)] p-6 dark:border-dark-800"
          >
            <div
              class="w-full max-w-[200px] rounded-surface border border-gray-200 bg-white p-4 shadow-sm transition-transform duration-normal motion-safe:group-hover:scale-105 dark:border-dark-700 dark:bg-dark-900"
            >
              <div
                class="mb-4 flex items-center justify-between text-xs text-gray-500 dark:text-dark-400"
              >
                <span>{{ t('home.features.usageChart') }}</span>
                <Icon name="chart" size="sm" />
              </div>
              <div class="space-y-3">
                <div class="h-2 w-11/12 rounded-full bg-sky-300"></div>
                <div class="h-2 w-2/3 rounded-full bg-amber-300"></div>
                <div class="h-2 w-5/6 rounded-full bg-emerald-300"></div>
                <div class="h-2 w-1/2 rounded-full bg-violet-300"></div>
              </div>
            </div>
          </div>
          <div class="flex flex-1 flex-col p-5">
            <h2 class="text-base font-semibold text-gray-900 dark:text-white">
              {{ t('home.features.balanceQuota') }}
            </h2>
            <p class="mt-2 text-sm leading-6 text-gray-600 dark:text-dark-300">
              {{ t('home.features.balanceQuotaDesc') }}
            </p>
            <router-link
              :to="isAuthenticated ? dashboardPath : '/login'"
              class="mt-auto inline-flex items-center gap-1 self-start pt-4 text-sm font-medium home-feature-link text-link"
            >
              {{ t('home.features.viewUsage') }}
              <Icon name="arrowRight" size="xs" />
            </router-link>
          </div>
        </article>

        <article
          class="group relative isolate flex flex-col overflow-hidden rounded-surface border border-gray-200 bg-white transition-colors duration-fast hover:border-black/20 focus-within:border-black/20 dark:border-dark-800 dark:bg-dark-900 dark:hover:border-dark-600"
        >
          <div
            class="flex h-44 shrink-0 items-center justify-center overflow-hidden border-b border-gray-200 bg-[var(--page-bg)] dark:border-dark-800"
          >
            <div
              class="relative flex h-24 w-24 items-center justify-center rounded-full border border-gray-200 bg-white shadow-sm transition-transform duration-normal motion-safe:group-hover:scale-105 dark:border-dark-700 dark:bg-dark-900"
            >
              <Icon name="shield" size="xl" class="text-gray-400 dark:text-dark-300" />
              <span
                class="absolute -right-1 -top-1 flex h-9 w-9 items-center justify-center rounded-full bg-emerald-100 text-emerald-600 dark:bg-emerald-500/15 dark:text-emerald-300"
              >
                <Icon name="check" size="md" :stroke-width="2" :animate-on-hover="false" />
              </span>
            </div>
          </div>
          <div class="flex flex-1 flex-col p-5">
            <h2 class="text-base font-semibold text-gray-900 dark:text-white">
              {{ t('home.features.dataPolicies') }}
            </h2>
            <p class="mt-2 text-sm leading-6 text-gray-600 dark:text-dark-300">
              {{ t('home.features.dataPoliciesDesc') }}
            </p>
            <a
              v-if="docUrl"
              :href="docUrl"
              target="_blank"
              rel="noopener noreferrer"
              class="mt-auto inline-flex items-center gap-1 self-start pt-4 text-sm font-medium home-feature-link text-link"
            >
              {{ t('home.docs') }}
              <Icon name="externalLink" size="xs" />
            </a>
          </div>
        </article>
      </section>

      <section class="mx-auto mt-20 max-w-7xl">
        <div class="mb-6 flex items-center justify-between gap-4">
          <div class="min-w-0">
            <h2 class="text-base font-medium leading-[1.35] text-gray-950 dark:text-white">
              {{ t('home.providers.title') }}
            </h2>
            <p class="mt-1 text-sm leading-relaxed text-gray-600 dark:text-dark-300">
              <template v-if="showHomeModelCount && !homeMarketplaceError">
                {{ formatMarketplaceStat(totalModelCount) }} {{ t('marketplace.modelsStat') }} ·
              </template>
              {{ formatMarketplaceStat(supportedProviders.length) }}
              {{ t('home.stats.providerTypes') }}
            </p>
          </div>
          <router-link
            to="/models"
            class="inline-flex shrink-0 items-center gap-1 whitespace-nowrap text-sm leading-relaxed text-link"
          >
            {{ t('home.viewAll') }}
            <Icon name="arrowRight" size="xs" />
          </router-link>
        </div>

        <div class="grid gap-6 sm:grid-cols-2 lg:grid-cols-3">
          <template v-if="homeMarketplaceLoading">
            <span role="status" :aria-label="t('common.loading')" class="sr-only"></span>
            <article
              v-for="card in 3"
              :key="card"
              class="rounded-surface border border-gray-200 bg-white p-6 dark:border-dark-800 dark:bg-dark-900"
              aria-hidden="true"
              aria-busy="true"
              data-loading-skeleton
            >
              <div class="flex items-start gap-4">
                <Skeleton :width="48" :height="48" class="shrink-0 rounded-surface" />
                <div class="min-w-0 flex-1 space-y-2 py-1">
                  <Skeleton :width="146" :height="20" class="max-w-full" />
                  <Skeleton :width="92" :height="14" class="max-w-full" />
                </div>
              </div>
              <div
                class="mt-5 grid grid-cols-2 gap-1 border-t border-gray-200 pt-5 dark:border-dark-800 sm:gap-4"
              >
                <div v-for="field in 2" :key="field" class="space-y-2">
                  <Skeleton width="70%" :height="14" />
                  <Skeleton width="48%" :height="14" />
                </div>
              </div>
              <Skeleton :width="96" :height="16" class="mt-5" />
            </article>
          </template>

          <div
            v-else-if="supportedProviders.length === 0"
            class="rounded-surface border border-gray-200 bg-white px-5 py-4 text-center text-sm text-gray-500 dark:border-dark-800 dark:bg-dark-900 dark:text-dark-400 sm:col-span-2 lg:col-span-3"
          >
            {{ homeMarketplaceError ? t('home.providers.unavailable') : t('home.providers.empty') }}
          </div>

          <!-- Resolved featured-model configuration replaces the fallback provider-category cards in its configured order. -->
          <template v-else-if="featuredModels.length > 0">
            <article
              v-for="featured in featuredModels"
              :key="featured.model.id"
              class="rounded-surface border border-gray-200 bg-white p-6 transition-colors duration-fast hover:border-black/20 focus-within:border-black/20 dark:border-dark-800 dark:bg-dark-900 dark:hover:border-dark-600"
            >
              <div class="flex items-start gap-4">
                <!-- Use the same model artwork and framed icon treatment as the marketplace cards. -->
                <span
                  class="flex h-12 w-12 shrink-0 items-center justify-center rounded-surface border border-gray-200 bg-white shadow-sm dark:border-dark-700 dark:bg-dark-950"
                >
                  <ModelIcon :model="featured.model.id" size="28px" />
                </span>
                <div class="min-w-0 flex-1">
                  <h3 class="truncate text-lg font-semibold text-gray-950 dark:text-white">
                    {{ featured.model.display_name || featured.model.id }}
                  </h3>
                  <p
                    v-if="featured.author"
                    class="truncate text-sm text-gray-500 dark:text-dark-400"
                  >
                    {{ t('home.featured.byAuthor', { author: featured.author }) }}
                  </p>
                </div>
              </div>
              <dl
                class="mt-5 grid grid-cols-2 gap-1 border-t border-gray-200 pt-5 text-sm leading-relaxed dark:border-dark-800 sm:gap-4"
              >
                <div class="min-w-0">
                  <dt class="text-gray-600 dark:text-dark-300">{{
                    t('home.featured.modalities')
                  }}</dt>
                  <dd class="flex min-h-[1.625em] items-center">
                    <ModelCapabilityTags :model="featured.model" class="home-featured-modalities" />
                  </dd>
                </div>
                <div class="min-w-0 text-right">
                  <dt class="text-gray-600 dark:text-dark-300">{{
                    t('home.featured.maxDiscount')
                  }}</dt>
                  <dd
                    class="font-medium tabular-nums"
                    :class="
                      featured.discountOff
                        ? 'text-gray-950 dark:text-white'
                        : 'text-gray-500 dark:text-dark-400'
                    "
                  >
                    {{ featured.discountOff ?? '—' }}
                  </dd>
                </div>
              </dl>
            </article>
          </template>

          <template v-else>
            <article
              v-for="provider in supportedProviders.slice(0, 6)"
              :key="provider.key"
              class="rounded-surface border border-gray-200 bg-white p-6 transition-colors duration-fast hover:border-black/20 focus-within:border-black/20 dark:border-dark-800 dark:bg-dark-900 dark:hover:border-dark-600"
            >
              <div class="flex items-start gap-4">
                <span
                  class="flex h-12 w-12 shrink-0 items-center justify-center rounded-full border border-gray-200 bg-gray-50 dark:border-dark-700 dark:bg-dark-950"
                  :class="providerIconWrapClass(provider)"
                >
                  <ProviderIcon :brand="provider.iconBrand" size="22px" />
                </span>
                <div class="min-w-0 flex-1">
                  <h3 class="truncate text-lg font-semibold text-gray-950 dark:text-white">
                    {{ provider.label }}
                  </h3>
                  <p class="text-sm text-gray-500 dark:text-dark-400">
                    {{ provider.groupCount }} {{ t('home.providers.groups') }}
                  </p>
                </div>
              </div>
              <div class="mt-5 border-t border-gray-200 pt-5 dark:border-dark-800">
                <div class="flex items-end justify-between gap-4">
                  <div v-if="showHomeModelCount">
                    <p class="text-sm text-gray-500 dark:text-dark-400">{{
                      t('home.providers.modelCount')
                    }}</p>
                    <p class="mt-1 text-lg font-semibold text-gray-950 dark:text-white">
                      {{ provider.modelCount }}
                    </p>
                  </div>
                  <p
                    v-if="provider.officialPriceRatio"
                    class="ml-auto max-w-[180px] text-right text-sm font-semibold text-emerald-600 dark:text-emerald-300"
                  >
                    {{ formatOfficialPriceRatio(provider.officialPriceRatio) }}
                  </p>
                  <p
                    v-else
                    class="ml-auto text-sm font-medium text-primary-600 dark:text-primary-300"
                  >
                    {{ t('home.providers.supported') }}
                  </p>
                </div>
              </div>
            </article>
          </template>
        </div>
      </section>

      <section
        aria-labelledby="home-steps-heading"
        class="mt-16 text-sm font-[450] leading-[1.625] text-gray-950 dark:text-dark-50 md:mt-20"
      >
        <h2 id="home-steps-heading" class="sr-only">{{ t('home.steps.title') }}</h2>
        <div class="mx-auto grid max-w-4xl gap-12 px-6 md:grid-cols-3">
          <article v-for="step in homeSteps" :key="step.key" class="flex min-w-0 flex-col gap-4">
            <div class="flex items-center gap-2 md:gap-3">
              <span
                class="flex h-8 w-8 shrink-0 items-center justify-center rounded-full bg-gray-950/[0.03] font-medium dark:bg-dark-50/[0.03]"
              >
                {{ step.index }}
              </span>
              <h3 class="text-base font-medium leading-[1.35]">{{ step.title }}</h3>
            </div>

            <p class="min-h-10 text-gray-950/[0.69] dark:text-dark-50/[0.69] md:min-h-12">
              {{ step.description }}
              <template v-if="step.key === 'api-key' && docUrl">
                {{ ' ' }}
                <a
                  :href="docUrl"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="text-link underline-offset-2 decoration-current/40"
                >
                  {{ t('home.steps.apiKey.docs') }}
                </a>
              </template>
            </p>

            <div class="flex w-full max-w-56 flex-col gap-3 pt-4 md:px-2" aria-hidden="true">
              <div class="flex items-center gap-2">
                <svg
                  class="h-5 w-5 shrink-0"
                  viewBox="0 0 24 24"
                  fill="none"
                  stroke="currentColor"
                  stroke-width="1.5"
                  stroke-linecap="round"
                  stroke-linejoin="round"
                >
                  <path :d="onboardingPaths[step.icon]" />
                </svg>
                <span
                  v-for="(width, index) in step.illustrationLineWidths"
                  :key="index"
                  class="home-step-lines flex h-4 flex-col justify-center gap-0.5"
                  :class="width"
                ></span>
                <span
                  v-if="step.key === 'api-key'"
                  class="home-step-sample flex h-6 min-w-0 flex-1 items-center bg-gray-950/5 px-2 text-xs leading-[1.35] tracking-wide text-gray-950/[0.69] dark:bg-dark-50/5 dark:text-dark-50/[0.69]"
                >
                  <span class="truncate">TOKENFLUX_API_KEY</span>
                </span>
              </div>

              <div v-if="step.key === 'signup'" class="flex gap-2">
                <span
                  class="flex h-10 w-10 items-center justify-center rounded-control bg-gray-950/[0.03] dark:bg-dark-50/[0.03]"
                >
                  <GoogleMark class="h-5 w-5" />
                </span>
                <span
                  class="flex h-10 w-10 items-center justify-center rounded-control bg-gray-950/[0.03] dark:bg-dark-50/[0.03]"
                >
                  <GitHubMark class="h-5 w-5" />
                </span>
                <span
                  class="flex h-10 w-10 items-center justify-center rounded-control bg-gray-950/[0.03] dark:bg-dark-50/[0.03]"
                >
                  <LinuxDoMark class="h-5 w-5" />
                </span>
                <span
                  class="flex h-10 w-10 items-center justify-center rounded-control bg-gray-950/[0.03] text-primary-600 dark:bg-dark-50/[0.03] dark:text-primary-500"
                >
                  <svg
                    class="h-5 w-5"
                    viewBox="0 0 24 24"
                    fill="none"
                    stroke="currentColor"
                    stroke-width="1.5"
                    stroke-linecap="round"
                    stroke-linejoin="round"
                  >
                    <path :d="onboardingPaths.envelope" />
                  </svg>
                </span>
              </div>

              <div v-else-if="step.key === 'recharge'" class="flex flex-col gap-2">
                <div
                  v-for="example in homeRechargeExamples"
                  :key="example.date"
                  class="home-step-sample flex h-6 items-center gap-2 bg-gray-950/5 px-2 dark:bg-dark-50/5"
                >
                  <span
                    class="shrink-0 text-xs leading-[1.35] text-gray-950/[0.69] dark:text-dark-50/[0.69]"
                  >
                    {{
                      formatDate(
                        example.date,
                        { month: 'short', day: 'numeric', timeZone: 'UTC' },
                        locale,
                      )
                    }}
                  </span>
                  <span
                    class="home-step-sample h-2 min-w-0 flex-1 bg-gray-950/[0.08] dark:bg-dark-50/[0.08]"
                  ></span>
                  <span
                    class="home-step-sample h-2 min-w-0 flex-1 bg-gray-950/[0.08] dark:bg-dark-50/[0.08]"
                  ></span>
                  <span class="shrink-0 font-medium">{{ example.amount }}</span>
                </div>
              </div>

              <div
                v-else
                class="home-step-sample flex h-6 items-center bg-gray-950/5 px-2 text-xs leading-[1.35] tracking-wider text-gray-950/[0.69] dark:bg-dark-50/5 dark:text-dark-50/[0.69]"
              >
                ••••••••••••••••
              </div>
            </div>
          </article>
        </div>
      </section>
    </main>

    <!-- The footer shares the page backdrop in both themes, with a border separating it from the main content. -->
    <footer class="relative z-10 border-t border-gray-200 px-6 py-12 dark:border-dark-800 md:px-12">
      <div class="mx-auto max-w-7xl">
        <div
          class="grid grid-cols-2 gap-x-8 gap-y-10 sm:grid-cols-3 lg:flex lg:justify-between lg:gap-8"
        >
          <div class="col-span-2 sm:col-span-3 lg:col-auto lg:max-w-[240px] lg:shrink-0">
            <div class="flex items-center gap-2.5">
              <span class="h-8 w-8 shrink-0 overflow-hidden rounded-control shadow-sm">
                <img
                  :src="siteLogo || '/logo.svg'"
                  alt="Logo"
                  class="h-full w-full object-contain"
                />
              </span>
              <span class="text-sm font-semibold text-gray-950 dark:text-white">{{
                siteName
              }}</span>
            </div>
            <p class="mt-4 text-sm text-gray-500 dark:text-dark-400">
              &copy; {{ currentYear }} {{ siteName }}. {{ t('home.footer.allRightsReserved') }}
            </p>
            <p
              v-for="(line, index) in footerTextLines"
              :key="index"
              class="mt-1 text-xs text-gray-400 dark:text-dark-500"
            >
              {{ line }}
            </p>
            <!-- A flex wrapper keeps the inline badge out of a line box, so no baseline gap appears below it. -->
            <div class="mt-4 flex">
              <PoweredByBadge />
            </div>
          </div>

          <div v-for="column in footerColumns" :key="column.title" class="lg:min-w-[140px]">
            <h3 class="text-sm font-semibold text-gray-950 dark:text-white">{{ column.title }}</h3>
            <ul class="mt-4 space-y-2.5">
              <li v-for="link in column.links" :key="link.label">
                <router-link
                  v-if="link.url.startsWith('/')"
                  :to="link.url"
                  class="text-sm text-gray-500 transition hover:text-gray-950 dark:text-dark-400 dark:hover:text-white"
                >
                  {{ link.label }}
                </router-link>
                <a
                  v-else
                  :href="link.url"
                  target="_blank"
                  rel="noopener noreferrer"
                  class="text-sm text-gray-500 transition hover:text-gray-950 dark:text-dark-400 dark:hover:text-white"
                >
                  {{ link.label }}
                </a>
              </li>
            </ul>
          </div>
        </div>
      </div>
    </footer>
  </div>
</template>

<script setup lang="ts">
import { useLocaleRefresh } from '@/composables/useLocaleRefresh'
import { vContentReveal } from '@/directives/contentReveal'
import { useRoute as useMotionRoute } from 'vue-router'

import MotionTransition from '@/components/common/MotionTransition.vue'
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAuthStore, useAppStore } from '@/stores'
import GitHubMark from '@/components/auth/GitHubMark.vue'
import GoogleMark from '@/components/common/GoogleMark.vue'
import GoogleOneTap from '@/components/auth/GoogleOneTap.vue'
import LinuxDoMark from '@/components/auth/LinuxDoMark.vue'
import AppHeader from '@/components/layout/AppHeader.vue'
import ProviderIcon from '@/components/common/ProviderIcon.vue'
import ModelIcon from '@/components/common/ModelIcon.vue'
import ModelCapabilityTags from '@/components/marketplace/ModelCapabilityTags.vue'
import Skeleton from '@/components/common/Skeleton.vue'
import Icon from '@/components/icons/Icon.vue'
import { getMarketplaceModels, getMarketplaceStats } from '@/api/marketplace'
import type { MarketplaceGroup, MarketplaceModel, MarketplaceStats } from '@/api/marketplace.types'
import { formatDate } from '@/utils/format'
import { onboardingPaths } from './home/onboardingArtwork'
import { modelAuthor } from './home/modelAuthor'
import PoweredByBadge from './home/PoweredByBadge.vue'
import { sanitizeUrl } from '@/utils/url'
import { hasAcceptedLoginAgreement } from '@/utils/loginAgreement'
import { isGoogleOneTapEligible, isGoogleOneTapOriginSupported } from '@/utils/googleIdentity'
import {
  providerBrandDisplayName,
  providerBrandFilterKey,
  resolveProviderBrand,
  resolveProviderBrandKey,
} from '@/utils/providerBrand'
import { extractApiErrorCode } from '@/utils/apiError'

// HomeView.vue combines public branding, optional custom home content, and the
// built-in marketplace landing page. Configured HTTP(S) content uses an iframe,
// while configured HTML is inserted directly. The default page groups public
// models by provider brand, resolves configured featured aliases, and displays
// independently loaded usage totals with one initial animation per statistic.
//
// Page setup retains shared account and public-settings initialization. The
// initial marketplace and statistics reads run together only for the default
// page; locale changes separately refresh marketplace records. A tracked interval
// rotates the marketplace action's brand icon, and tracked animation frames update
// statistics. Teardown clears those handles while in-flight API requests retain
// their existing independent completion paths without cancellation or identity guards.

// motionRoute supplies the path used to replay the default page's reveal animation.
const motionRoute = useMotionRoute()

// HomeStepIcon identifies the configured icon for a public onboarding step.
type HomeStepIcon = 'user' | 'creditCard' | 'key'

// HomeProviderCategory groups marketplace records under one displayed provider identity.
interface HomeProviderCategory {
  key: string // Normalized category identity.
  label: string // Displayed provider category.
  iconBrand: string // Shared artwork brand identifier.
}

// HomeProviderSummary aggregates model entries and display ordering for a provider category.
interface HomeProviderSummary extends HomeProviderCategory {
  modelCount: number // Model entries across contributing groups.
  groupCount: number // Contributing group record count.
  // officialPriceRatio is the smallest valid positive group ratio; omission means
  // no usable official-price comparison was reported for this provider category.
  officialPriceRatio?: number
  sortOrder: number // Minimum configured group order.
  firstIndex: number // First sorted group position.
}

interface HomeStep {
  key: string // Stable instruction identity.
  index: number // Displayed one-based step number.
  title: string // Translated instruction heading.
  description: string // Translated instruction description.
  icon: HomeStepIcon // Configured instruction icon name.
  illustrationLineWidths: string[] // Placeholder bar width classes.
}

// HomeFeaturedModel pairs a public model with its developer byline and formatted discount.
interface HomeFeaturedModel {
  model: MarketplaceModel // Selected public model record.
  // author names the developer of the recognized model family. Null omits the
  // byline because the marketplace group only identifies a serving product.
  author: string | null
  // discountOff displays savings against the official reference price for the group.
  // A missing, invalid, or undiscounted ratio leaves the value unavailable.
  discountOff: string | null
}

// Shared services provide language, account role, and cached public settings for
// the page's branding, navigation destinations, and optional authentication prompt.
const { t, locale } = useI18n()

const authStore = useAuthStore()
const appStore = useAppStore()

// Branding reads injected or cached public settings, filtering logo and documentation
// URLs while retaining explicitly configured title and subtitle overrides, including empty text.
const siteName = computed(() => appStore.siteName || 'TokenRouter')
const siteLogo = computed(() =>
  sanitizeUrl(appStore.cachedPublicSettings?.site_logo || appStore.siteLogo || '', {
    allowRelative: true,
    allowDataUrl: true,
  }),
)
const docUrl = computed(() =>
  sanitizeUrl(appStore.cachedPublicSettings?.doc_url || appStore.docUrl || ''),
)
const homeContent = computed(() => appStore.cachedPublicSettings?.home_content || '')
const showHomeStats = computed(
  () => !homeContent.value && appStore.cachedPublicSettings?.show_public_home_stats === true,
)
const numberLocale = computed(() => locale.value)
const homeHeroTitle = computed(() =>
  appStore.cachedPublicSettings?.site_text_overrides?.includes('site_title')
    ? appStore.cachedPublicSettings.site_title || ''
    : t('home.heroTitle'),
)
const homeHeroSubtitle = computed(() =>
  appStore.cachedPublicSettings?.site_text_overrides?.includes('site_subtitle')
    ? appStore.cachedPublicSettings.site_subtitle || ''
    : t('home.heroDescription'),
)

// Custom content uses the existing HTTP(S)-prefix decision to choose an iframe;
// every other nonempty value follows the administrator-configured HTML rendering path.
const isHomeContentUrl = computed(() => {
  const content = homeContent.value.trim()
  return content.startsWith('http://') || content.startsWith('https://')
})

// Authentication and role select the primary navigation destination without
// changing the independently evaluated eligibility for the Google One Tap prompt.
const isAuthenticated = computed(() => authStore.isAuthenticated)
const isAdmin = computed(() => authStore.isAdmin)
const dashboardPath = computed(() => (isAdmin.value ? '/admin/dashboard' : '/dashboard'))

// One Tap eligibility combines loaded public flags, account state, consent for
// the current agreement revision, captcha policy, client identity, and origin support.
const googleOneTapClientID = computed(
  () => appStore.cachedPublicSettings?.google_oauth_client_id || '',
)
const googleOneTapEligible = computed(() => {
  const settings = appStore.cachedPublicSettings
  if (!settings) return false
  const agreementEnabled = settings.login_agreement_enabled === true
  return isGoogleOneTapEligible({
    publicSettingsLoaded: appStore.publicSettingsLoaded,
    isAuthenticated: isAuthenticated.value,
    oneTapEnabled: settings.google_one_tap_enabled === true,
    clientID: googleOneTapClientID.value,
    backendModeEnabled: settings.backend_mode_enabled,
    tencentCaptchaEnabled: settings.tencent_captcha_enabled === true,
    aliyunCaptchaEnabled: settings.aliyun_captcha_enabled === true,
    loginAgreementEnabled: agreementEnabled,
    loginAgreementAccepted:
      !agreementEnabled || hasAcceptedLoginAgreement(settings.login_agreement_revision || ''),
    originSupported: isGoogleOneTapOriginSupported(),
  })
})

// Copyright text uses a lazily evaluated year snapshot; no clock dependency
// forces it to recompute while this page remains mounted across a year boundary.
const currentYear = computed(() => new Date().getFullYear())

// Footer text discards empty trimmed lines, and link columns prefer nonempty
// configured groups over the built-in quick links. Configured URLs remain unchanged.
const footerTextLines = computed<string[]>(() => {
  const raw = appStore.cachedPublicSettings?.footer_text || ''
  return raw
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean)
})

const footerColumns = computed(() => {
  const configured = (appStore.cachedPublicSettings?.footer_links || [])
    .filter((group) => group.title && Array.isArray(group.links) && group.links.length > 0)
    .map((group) => ({
      title: group.title,
      links: group.links.filter((link) => link.label && link.url),
    }))
    .filter((group) => group.links.length > 0)

  // A usable configured group replaces the built-in quick-link column; incomplete
  // groups and links are filtered before this decision uses their remaining count.
  if (configured.length > 0) {
    return configured
  }

  const quickLinks: Array<{
    label: string // Translated quick-link label.
    url: string // Internal or filtered documentation URL.
  }> = [
    { label: t('home.nav.models'), url: '/models' },
    { label: t('keyUsage.title'), url: '/key-usage' },
  ]
  if (docUrl.value) {
    quickLinks.push({ label: t('home.docs'), url: docUrl.value })
  }

  return [{ title: t('home.footer.quickLinks'), links: quickLinks }]
})

// Marketplace and aggregate statistics keep independent loading/error states so
// one failed read can clear its content without discarding the other's result.
const marketplaceGroups = ref<MarketplaceGroup[]>([])
const homeStats = ref<MarketplaceStats | null>(null)
const homeStatsError = ref(false)
const showHomeModelCount = computed(
  () => showHomeStats.value && homeStats.value?.show_supported_models === true,
)
const homeMarketplaceLoading = ref(true)
const homeMarketplaceError = ref(false)
const homeMarketplaceButtonIconIndex = ref(0)
let homeMarketplaceButtonIconTimer: number | null = null
// homeProviderCloudRows arranges the gateway marks in staggered rows. Warm and
// neutral marks separate the blue icons within each row and across adjacent rows.
const homeProviderCloudRows = [
  ['Meta', 'Mistral', 'DeepSeek', 'MiniMax', 'Baidu'],
  ['Cloudflare', 'OpenRouter', 'Moonshot', 'Xiaomi'],
  ['Tencent', 'OpenAI', 'Perplexity', 'Google', 'Dify'],
  ['Alibaba', 'TypeSafe', 'Coze', 'OpenCode'],
  ['Doubao', 'xAI', 'Zhipu', 'Anthropic', 'iFlytek'],
]

// homeRouteLabel and homeRouteProviderBrands set the model label and the
// left-to-right provider order in the routing illustration.
const homeRouteLabel = 'GPT-6 Astra'
const homeRouteProviderBrands = ['Google', 'OpenAI', 'Anthropic']

// totalModelCount counts model entries across groups, including aliases repeated
// in separate groups; it supplies both the summary and supported-model animation target.
const totalModelCount = computed(() =>
  marketplaceGroups.value.reduce((total, group) => total + group.models.length, 0),
)

// Tokens use compact formatting; user and model counts use full numbers
// formatted for the current interface language.
const homeStatsCards = computed(() => {
  const stats = homeStats.value
  if (!stats) return []

  const tokens = new Intl.NumberFormat(numberLocale.value, {
    notation: 'compact',
    maximumFractionDigits: 1,
  })
  const count = new Intl.NumberFormat(numberLocale.value)
  const cards: { key: string; label: string; value: string }[] = []
  if (stats.today_tokens !== undefined) {
    cards.push({
      key: 'today-tokens',
      label: t('home.stats.todayTokens'),
      value: tokens.format(stats.today_tokens),
    })
  }
  if (stats.total_tokens !== undefined) {
    cards.push({
      key: 'total-tokens',
      label: t('home.stats.totalTokens'),
      value: tokens.format(stats.total_tokens),
    })
  }
  if (stats.total_users !== undefined) {
    cards.push({
      key: 'total-users',
      label: t('home.stats.totalUsers'),
      value: count.format(stats.total_users),
    })
  }
  if (showHomeModelCount.value) {
    const value = homeMarketplaceError.value ? '-' : formatMarketplaceStat(totalModelCount.value)
    cards.push({ key: 'supported-models', label: t('home.stats.supportedModels'), value })
  }
  return cards
})

// Model identifiers come from the administrator's homepage model settings,
// delivered through injected public settings or the settings endpoint.
const homeFeaturedModelIds = computed<string[]>(() => {
  const configured = appStore.cachedPublicSettings?.home_featured_models
  return Array.isArray(configured) ? configured : []
})

// featuredModels resolves configured aliases in order and takes the first matching
// marketplace group for each alias. Unresolved identifiers contribute no featured card.
const featuredModels = computed<HomeFeaturedModel[]>(() => {
  const resolved: HomeFeaturedModel[] = []
  for (const modelId of homeFeaturedModelIds.value) {
    for (const group of marketplaceGroups.value) {
      const model = group.models.find((item) => item.id === modelId)
      if (model) {
        resolved.push({
          model,
          author: modelAuthor(model.id),
          discountOff: formatFeaturedDiscountOff(group.official_price_ratio),
        })
        break
      }
    }
  }
  return resolved
})

const supportedProviders = computed<HomeProviderSummary[]>(() => {
  const summaries = new Map<string, HomeProviderSummary>()
  const sortedGroups = [...marketplaceGroups.value].sort((left, right) => {
    const sortDiff = (left.sort_order ?? 0) - (right.sort_order ?? 0)
    if (sortDiff !== 0) {
      return sortDiff
    }
    return left.id - right.id
  })

  sortedGroups.forEach((group, index) => {
    const modelCount = group.models.length
    if (modelCount === 0) {
      return
    }

    const category = homeProviderCategory(group)
    const existing = summaries.get(category.key)
    const ratio = validOfficialPriceRatio(group.official_price_ratio)
    if (!existing) {
      summaries.set(category.key, {
        ...category,
        modelCount,
        groupCount: 1,
        officialPriceRatio: ratio ?? undefined,
        sortOrder: group.sort_order ?? 0,
        firstIndex: index,
      })
      return
    }

    existing.modelCount += modelCount
    existing.groupCount += 1
    existing.sortOrder = Math.min(existing.sortOrder, group.sort_order ?? 0)
    existing.firstIndex = Math.min(existing.firstIndex, index)
    if (ratio && (!existing.officialPriceRatio || ratio < existing.officialPriceRatio)) {
      existing.officialPriceRatio = ratio
    }
  })

  return [...summaries.values()].sort((left, right) => {
    const priorityDiff = homeProviderPriority(left.key) - homeProviderPriority(right.key)
    if (priorityDiff !== 0) {
      return priorityDiff
    }
    const sortDiff = left.sortOrder - right.sortOrder
    if (sortDiff !== 0) {
      return sortDiff
    }
    return left.firstIndex - right.firstIndex
  })
})

// The marketplace action rotates through the provider categories present in the catalog.
const homeMarketplaceButtonBrands = computed(() =>
  supportedProviders.value.map((provider) => provider.iconBrand),
)

const homeMarketplaceButtonBrand = computed(() => {
  const brands = homeMarketplaceButtonBrands.value
  if (brands.length === 0) {
    return ''
  }
  return brands[homeMarketplaceButtonIconIndex.value % brands.length]
})

// homeSteps translates the signup, balance top-up, and API key instructions in
// order and pairs each step with the icon used in its illustration.
const homeSteps = computed<HomeStep[]>(() => [
  {
    key: 'signup',
    index: 1,
    title: t('home.steps.signup.title'),
    description: t('home.steps.signup.description'),
    icon: 'user',
    illustrationLineWidths: ['w-6', 'w-12'],
  },
  {
    key: 'recharge',
    index: 2,
    title: t('home.steps.recharge.title'),
    description: t('home.steps.recharge.description'),
    icon: 'creditCard',
    illustrationLineWidths: ['w-6', 'w-6', 'w-6', 'w-6'],
  },
  {
    key: 'api-key',
    index: 3,
    title: t('home.steps.apiKey.title'),
    description: t('home.steps.apiKey.description'),
    icon: 'key',
    illustrationLineWidths: [],
  },
])

// homeRechargeExamples supplies fixed dates and amounts for the homepage recharge
// illustration. These examples never read the current user's payment history.
const homeRechargeExamples = [
  { date: '2025-04-01', amount: '$99' },
  { date: '2025-03-30', amount: '$10' },
]

// homeProviderCategory chooses an explicit display brand before the trimmed group name.
// Known brands use the shared category mapping. Unknown brands retain their selected
// label and derive a filter key without discarding the group's visible identity.
function homeProviderCategory(group: MarketplaceGroup): HomeProviderCategory {
  const brandSource = group.display_brand?.trim() || group.name.trim()
  const brandKey = resolveProviderBrandKey(brandSource)
  if (brandKey && brandKey !== 'unknown') {
    return homeProviderCategoryFromBrand(brandKey, brandSource)
  }

  const fallbackLabel = brandSource
  return {
    key: providerBrandFilterKey(fallbackLabel),
    label: fallbackLabel,
    iconBrand: fallbackLabel,
  }
}

// homeProviderCategoryFromBrand maps core provider brands to localized home categories.
// Other recognized brands retain the shared display name and brand key, allowing
// the same aggregation path to cover providers outside the three core categories.
function homeProviderCategoryFromBrand(brandKey: string, source: string): HomeProviderCategory {
  switch (brandKey) {
    case 'anthropic':
      return { key: 'claude', label: t('home.providers.claude'), iconBrand: 'Claude' }
    case 'openai':
      return { key: 'gpt', label: t('home.providers.gpt'), iconBrand: 'OpenAI' }
    case 'google':
      return { key: 'gemini', label: t('home.providers.gemini'), iconBrand: 'Gemini' }
    default: {
      const label = providerBrandDisplayName(source)
      return { key: brandKey || providerBrandFilterKey(source), label, iconBrand: label }
    }
  }
}

// homeProviderPriority ranks preferred categories before all remaining provider identities.
function homeProviderPriority(key: string): number {
  const priorities = ['claude', 'gpt', 'deepseek', 'gemini', 'antigravity']
  const index = priorities.indexOf(key)
  return index === -1 ? priorities.length : index
}

// validOfficialPriceRatio returns a finite positive ratio for official-price comparisons.
// Missing, nonnumeric, nonfinite, and nonpositive values return null, allowing
// provider summaries and featured cards to omit unusable comparisons.
function validOfficialPriceRatio(value?: number): number | null {
  return typeof value === 'number' && Number.isFinite(value) && value > 0 ? value : null
}

// formatOfficialPriceRatio translates the ratio expressed on the existing ten-point scale.
function formatOfficialPriceRatio(ratio: number): string {
  const discount = new Intl.NumberFormat(undefined, {
    minimumFractionDigits: 0,
    maximumFractionDigits: 2,
  }).format(ratio * 10)

  return t('marketplace.officialPriceDiscount', { discount })
}

// formatFeaturedDiscountOff formats savings only for a positive ratio below one.
// Invalid or undiscounted comparisons return null so the card can show a placeholder.
// Percentage formatting uses the active interface locale and one fractional digit.
function formatFeaturedDiscountOff(ratio?: number): string | null {
  const valid = validOfficialPriceRatio(ratio)
  if (valid === null || valid >= 1) {
    return null
  }
  return new Intl.NumberFormat(numberLocale.value, {
    style: 'percent',
    maximumFractionDigits: 1,
  }).format(1 - valid)
}

function formatMarketplaceStat(value: number): string {
  if (homeMarketplaceLoading.value) {
    return '...'
  }
  return new Intl.NumberFormat(numberLocale.value).format(value)
}

watch(
  homeMarketplaceButtonBrands,
  (brands) => {
    if (brands.length === 0) {
      homeMarketplaceButtonIconIndex.value = 0
      return
    }
    homeMarketplaceButtonIconIndex.value %= brands.length
  },
  { immediate: true },
)

// providerIconWrapClass applies the home-specific Antigravity palette before shared brand styling.
function providerIconWrapClass(provider: Pick<HomeProviderSummary, 'key' | 'iconBrand'>): string {
  if (provider.key === 'antigravity') {
    return 'bg-rose-50 text-rose-700 ring-rose-200 dark:bg-rose-500/15 dark:text-rose-200 dark:ring-rose-400/30'
  }
  return resolveProviderBrand(provider.iconBrand).iconWrapClass
}

// fetchHomeMarketplace replaces public groups and reports its own loading outcome.
// Failure clears the previous groups and exposes the unavailable state. Concurrent
// calls retain completion-order publication without a generation guard or cancellation signal.
async function fetchHomeMarketplace() {
  homeMarketplaceLoading.value = true
  homeMarketplaceError.value = false

  try {
    marketplaceGroups.value = await getMarketplaceModels()
  } catch (error) {
    // Clear stale groups and mark this source unavailable so provider cards and
    // model totals reflect the failed refresh while independently loaded statistics remain.
    console.error('Failed to load home marketplace models:', error)
    marketplaceGroups.value = []
    homeMarketplaceError.value = true
  } finally {
    homeMarketplaceLoading.value = false
  }
}

// Switch or homepage-type changes cancel the active request, preventing a late
// response from making disabled statistics visible again.
watch(
  showHomeStats,
  async (enabled, _, onCleanup) => {
    homeStats.value = null
    homeStatsError.value = false
    if (!enabled) return

    const controller = new AbortController()
    onCleanup(() => controller.abort())
    try {
      const stats = await getMarketplaceStats(controller.signal)
      if (!controller.signal.aborted) homeStats.value = stats
    } catch (error) {
      if (
        !controller.signal.aborted &&
        extractApiErrorCode(error) !== 'PUBLIC_HOME_STATS_DISABLED'
      ) {
        homeStatsError.value = true
      }
    }
  },
  { immediate: true },
)

// Start the tracked icon rotation before awaiting public settings, then request
// both default-page data sources together only when custom home content is absent.
onMounted(async () => {
  authStore.checkAuth()
  homeMarketplaceButtonIconTimer = window.setInterval(() => {
    if (homeMarketplaceButtonBrands.value.length <= 1) {
      return
    }
    homeMarketplaceButtonIconIndex.value += 1
  }, 1800)

  if (!appStore.publicSettingsLoaded) {
    try {
      await appStore.fetchPublicSettings()
    } catch (error) {
      // Continue with the settings already available after reporting the failed
      // refresh, allowing the default page's independent data requests to proceed.
      console.error('Failed to load public settings:', error)
    }
  }

  if (!homeContent.value) {
    await fetchHomeMarketplace()
  }
})

// Cancel every tracked count-up frame and the icon interval using their current
// handles; API requests retain their independent completion behavior after teardown.
onUnmounted(() => {
  if (homeMarketplaceButtonIconTimer) {
    window.clearInterval(homeMarketplaceButtonIconTimer)
    homeMarketplaceButtonIconTimer = null
  }
})
// Locale refresh reloads public model descriptions through the shared subscription;
// this callback retains its existing independence from the custom-home-content decision.
useLocaleRefresh(fetchHomeMarketplace)
</script>

<style scoped>
/* Keep wrapped modality badges aligned with the left column's label. */
.home-featured-modalities {
  justify-content: flex-start;
}

/* The recharge rows, key samples, and their placeholder strokes share the
   reference illustration's tighter corners within this section. */
.home-step-sample,
.home-step-lines::before,
.home-step-lines::after {
  /* check-ui-allow: The 4px radius matches the homepage illustration reference. */
  border-radius: 4px;
}

.home-step-lines::before {
  @apply h-1 bg-gray-950/20 content-[''] dark:bg-dark-50/20;
}

.home-step-lines::after {
  @apply h-0.5 bg-gray-950/[0.08] content-[''] dark:bg-dark-50/[0.08];
}

/* Stretch the native link over the illustration and draw its focus ring inside
   the clipped card. The text remains the link's accessible label. */
.home-feature-link::after {
  @apply absolute inset-0 z-20 content-[''];
}

.home-feature-link:focus-visible::after {
  @apply ring-2 ring-inset ring-primary-600 dark:ring-primary-500;
}

.home-marketplace-icon-enter-active,
.home-marketplace-icon-leave-active {
  transition:
    opacity var(--motion-layout) var(--motion-ease),
    transform var(--motion-layout) var(--motion-ease);
}

.home-marketplace-icon-enter-from {
  opacity: 0;
  transform: translateY(-70%);
}

.home-marketplace-icon-leave-to {
  opacity: 0;
  transform: translateY(70%);
}
</style>

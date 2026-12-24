<template>
  <BaseDialog
    :show="true"
    :title="t('admin.providers.bulkProbe.title')"
    :subtitle="
      started
        ? t('providerIQ.modes.' + mode) + ' · ' + model.trim()
        : t('admin.providers.bulkProbe.selection', { count: rows.length })
    "
    width="wide"
    :body-scroll="false"
    @close="close"
  >
    <div v-if="!started" class="min-h-0 space-y-4 overflow-y-auto">
      <SettingsSegmented
        :model-value="mode"
        :options="modes"
        :ariaLabel="t('providerIQ.modeLabel')"
        @update:model-value="selectMode"
      />
      <div class="grid gap-3 sm:grid-cols-2">
        <div>
          <label class="input-label" for="bulk-iq-model">{{ t('providerIQ.model') }}</label>
          <input id="bulk-iq-model" v-model="model" class="input" maxlength="512" />
        </div>
        <div v-if="mode !== 'probe'">
          <label class="input-label" for="bulk-iq-effort">{{ t('providerIQ.effort') }}</label>
          <Select id="bulk-iq-effort" v-model="effort" :options="efforts" />
        </div>
      </div>
      <p v-if="mode === 'probe'" class="input-hint">{{ t('providerIQ.probe.hint') }}</p>
      <p v-else-if="mode === 'modeltrace'" class="input-hint">{{ t('providerIQ.traceHint') }}</p>
      <template v-else>
        <div>
          <label class="input-label" for="bulk-iq-kind">{{ t('pelicanTests.questionKind') }}</label>
          <Select id="bulk-iq-kind" v-model="kind" :options="kinds" data-testid="bulk-iq-kind" />
        </div>
        <div>
          <label class="input-label" for="bulk-iq-prompt">{{ t('pelicanTests.prompt') }}</label>
          <textarea
            id="bulk-iq-prompt"
            v-model="prompt"
            class="input"
            rows="3"
            maxlength="8192"
            :placeholder="t(custom ? 'providerIQ.customPrompt' : 'providerIQ.defaultPrompt')"
          />
        </div>
        <div v-if="textQuestion">
          <label class="input-label" for="bulk-iq-expected">{{
            t('pelicanTests.expectedAnswer')
          }}</label>
          <input
            id="bulk-iq-expected"
            v-model="expected"
            class="input"
            maxlength="1024"
            :placeholder="
              t(custom ? 'providerIQ.optionalReference' : 'providerIQ.defaultReference')
            "
          />
        </div>
      </template>
      <p v-if="validation" role="alert" class="text-sm text-red-600 dark:text-red-400">{{
        t(validation)
      }}</p>
    </div>
    <div v-else class="flex min-h-0 flex-col gap-3">
      <div class="shrink-0 space-y-2">
        <p
          class="text-sm font-medium tabular-nums text-gray-900 dark:text-dark-50"
          aria-live="polite"
        >
          {{ progressLabel }}
        </p>
        <div
          class="h-1 overflow-hidden rounded-full bg-gray-200 dark:bg-dark-700"
          role="progressbar"
          :aria-label="t('admin.providers.bulkProbe.title')"
          :aria-valuemin="0"
          :aria-valuemax="rows.length"
          :aria-valuenow="processed"
          :aria-valuetext="progressLabel"
        >
          <div class="h-full rounded-full bg-primary-500" :style="{ width: progressWidth }"></div>
        </div>
        <ul
          v-if="summary.length"
          class="flex flex-wrap gap-x-3 gap-y-1 text-xs text-gray-600 dark:text-dark-300"
        >
          <li v-for="{ state, total } in summary" :key="state">
            {{ t('admin.providers.bulkProbe.count', { state: stateLabel(state), count: total }) }}
          </li>
        </ul>
      </div>

      <div
        class="flex min-h-0 flex-col overflow-hidden rounded-surface border border-gray-200 dark:border-dark-600"
      >
        <ul
          :key="page"
          class="min-h-0 divide-y divide-gray-200 overflow-auto overscroll-contain dark:divide-dark-700"
        >
          <li
            v-for="row in visibleRows"
            :key="row.id"
            :data-testid="`provider-bulk-probe-row-${row.id}`"
          >
            <div
              class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-4 py-3 text-sm"
            >
              <span class="min-w-0 flex-1 break-words font-medium text-gray-900 dark:text-dark-50">
                {{ row.name || `#${row.id}` }}
              </span>
              <div class="flex flex-wrap items-center gap-2">
                <template v-if="row.result">
                  <template v-if="row.result.mode === 'modeltrace'">
                    <span
                      class="badge"
                      :class="row.state === 'complete' ? 'badge-success' : 'badge-warning'"
                      >{{ stateLabel(row.state) }}</span
                    >
                    <span v-if="row.result.data.analysis" class="break-all text-xs tabular-nums">
                      {{ row.result.data.analysis.prediction }} ·
                      {{ (row.result.data.analysis.probability * 100).toFixed(1) }}%
                    </span>
                  </template>
                  <template v-else>
                    <PelicanStatus
                      v-if="row.result.mode === 'probe'"
                      :status="stateProbeStatus[row.result.data.verdict]"
                      probe
                    />
                    <PelicanStatus v-else :status="row.result.data.status" />
                    <span
                      class="whitespace-nowrap text-xs tabular-nums text-gray-600 dark:text-dark-300"
                    >
                      {{ t('pelicanTests.latency', { ms: row.result.data.latency_ms }) }}
                    </span>
                  </template>
                  <button
                    type="button"
                    class="btn btn-ghost btn-sm"
                    :aria-expanded="expandedId === row.id"
                    :aria-controls="`provider-bulk-probe-detail-${row.id}`"
                    :aria-label="
                      t(
                        expandedId === row.id
                          ? 'admin.providers.bulkProbe.hideDetailsFor'
                          : 'admin.providers.bulkProbe.detailsFor',
                        { provider: row.name || `#${row.id}` },
                      )
                    "
                    @click="expandedId = expandedId === row.id ? null : row.id"
                  >
                    {{
                      t(
                        expandedId === row.id
                          ? 'admin.providers.bulkProbe.hideDetails'
                          : 'admin.providers.bulkProbe.details',
                      )
                    }}
                  </button>
                </template>
                <span
                  v-else
                  class="badge whitespace-nowrap"
                  :class="stateTone[row.state] ?? 'badge-gray'"
                >
                  {{ stateLabel(row.state) }}
                </span>
              </div>
            </div>
            <div
              v-if="row.result"
              :id="`provider-bulk-probe-detail-${row.id}`"
              :hidden="expandedId !== row.id"
              class="px-4 pb-3"
            >
              <template v-if="expandedId === row.id">
                <ProviderIQProbeResult
                  v-if="row.result.mode === 'probe'"
                  :result="row.result.data"
                />
                <ProviderIQAnswer
                  v-else-if="row.result.mode === 'question'"
                  :result="row.result.data"
                  :index="1"
                />
                <ProviderIQTraceResults
                  v-else
                  :result="row.result.data"
                  :samples="row.result.data.samples"
                />
              </template>
            </div>
          </li>
        </ul>
        <Pagination
          v-if="rows.length > RESULTS_PAGE_SIZE"
          v-model:page="page"
          :total="rows.length"
          :page-size="RESULTS_PAGE_SIZE"
          :show-page-size-selector="false"
        />
      </div>
    </div>
    <template #footer>
      <button
        v-if="!started"
        type="button"
        class="btn btn-primary"
        data-testid="provider-bulk-probe-start"
        :disabled="!canStart"
        @click="runQueue"
      >
        {{ t('providerIQ.start') }}
      </button>
      <button
        v-else-if="pending > 0"
        type="button"
        class="btn btn-secondary"
        data-testid="provider-bulk-probe-stop"
        @click="stop"
      >
        {{ t('admin.providers.bulkProbe.stop') }}
      </button>
      <button type="button" class="btn btn-secondary" @click="close">{{
        t('common.close')
      }}</button>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  runIQQuestion,
  runIQTrace,
  runIQStateProbe,
  validStateProbeModelName,
  type IQQuestionInput,
  type IQQuestionResult,
  type IQTraceResult,
  stateProbeDefaultModel,
  stateProbeStatus,
  type IQStateProbeResult,
} from '@/api/admin/providerIQ'
import { pelicanQuestionKinds, type PelicanQuestionKind } from '@/api/pelicanTests'
import SettingsSegmented from '@/components/common/settings/SettingsSegmented.vue'
import Select from '@/components/common/Select.vue'
import ProviderIQAnswer from './ProviderIQAnswer.vue'
import ProviderIQTraceResults from './ProviderIQTraceResults.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Pagination from '@/components/common/Pagination.vue'
import PelicanStatus from '@/components/pelican/PelicanStatus.vue'
import type { Provider } from '@/api/admin/providers.types'
import { extractApiErrorCode } from '@/utils/apiError'
import ProviderIQProbeResult from './ProviderIQProbeResult.vue'

// ProviderBulkProbeDialog.vue runs one selected IQ test across the accounts
// captured when the operator opened the dialog. Configuration happens before
// the first request. Each worker reserves one row at a time, so a fingerprint
// stream occupies its slot until the final result arrives.
//
// The queue keeps completed rows when stopped and discards late replies.
// Only the expanded row mounts a detail view, keeping large answer previews
// and fingerprint samples out of the DOM while the operator scans results.

// Each slot owns one account, including all samples in a fingerprint stream.
const PROBE_CONCURRENCY = 3
const RESULTS_PAGE_SIZE = 50
const probeStates = [
  'queued',
  'running',
  'healthy',
  'degraded',
  'inconclusive',
  'passed',
  'suspected',
  'pending_review',
  'complete',
  'partial',
  'insufficient',
  'unsupported',
  'busy',
  'missing',
  'failed',
  'cancelled',
] as const
type ProbeState = (typeof probeStates)[number]
type ProbeErrorState = Extract<ProbeState, 'unsupported' | 'busy' | 'missing' | 'failed'>

// TestResult pairs each response with its own summary and detail renderer.
type TestResult =
  | { mode: 'probe'; data: IQStateProbeResult }
  | { mode: 'question'; data: IQQuestionResult }
  | { mode: 'modeltrace'; data: IQTraceResult }

// ProbeRow keeps the original selection stable while queued requests finish.
interface ProbeRow {
  id: number
  name: string
  state: ProbeState
  result: TestResult | null
}

const stateTone: Partial<Record<ProbeState, string>> = {
  running: 'badge-primary',
  busy: 'badge-warning',
  failed: 'badge-danger',
}
const stateByErrorCode = new Map<string, ProbeErrorState>([
  ['IQ_TEST_UNSUPPORTED', 'unsupported'],
  ['IQ_TEST_BUSY', 'busy'],
  ['IQ_TEST_NOT_FOUND', 'missing'],
])

const props = defineProps<{ providers: Pick<Provider, 'id' | 'name'>[] }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()

// One immutable selection runs per dialog. Starting replaces the configuration
// panel with progress so queued rows always use the original test parameters.
const started = ref(false)
const mode = ref<TestResult['mode']>('probe')
const model = ref(stateProbeDefaultModel)
const effort = ref('')
const kind = ref<PelicanQuestionKind>('candy')
const prompt = ref('')
const expected = ref('')
const custom = computed(() => kind.value === 'custom_text' || kind.value === 'custom_svg')
const textQuestion = computed(() => kind.value === 'candy' || kind.value === 'custom_text')
const modes = computed(() =>
  (['probe', 'question', 'modeltrace'] as const).map((value) => ({
    value,
    label: t('providerIQ.modes.' + value),
    testid: 'bulk-iq-' + value,
  })),
)
const kinds = computed(() =>
  pelicanQuestionKinds.map((value) => ({ value, label: t('pelicanTests.kind.' + value) })),
)
const efforts = computed(() => [
  { value: '', label: t('pelicanTests.effort.default') },
  ...['none', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max', 'ultra'].map((value) => ({
    value,
    label: value === 'none' ? t('pelicanTests.effort.none') : value,
  })),
])

// A reference answer belongs to its original question. Clear both drafts
// together when changing kinds so an old answer cannot grade a different task.
watch(kind, () => {
  prompt.value = ''
  expected.value = ''
})

// The server measures model and question limits in UTF-8 bytes. HTML
// maxlength alone would allow oversized multilingual prompts into every row.
const validation = computed(() => {
  const name = model.value.trim()
  if (mode.value === 'probe' && !validStateProbeModelName(name))
    return 'providerIQ.probe.modelFormat'
  const encoder = new TextEncoder()
  if (!name || encoder.encode(name).length > 512 || /\p{Cc}/u.test(name))
    return 'providerIQ.invalidModel'
  if (mode.value !== 'question') return ''
  if (encoder.encode(prompt.value).length > 8192) return 'providerIQ.invalidPrompt'
  if (textQuestion.value && encoder.encode(expected.value).length > 1024)
    return 'providerIQ.invalidAnswer'
  return ''
})
const canStart = computed(
  () =>
    !started.value &&
    rows.length > 0 &&
    !validation.value &&
    (mode.value !== 'question' || !custom.value || !!prompt.value.trim()),
)

const controller = new AbortController()
const rows = reactive<ProbeRow[]>(
  props.providers.map(({ id, name }) => ({ id, name, state: 'queued', result: null })),
)
const page = ref(1)
const expandedId = ref<number | null>(null)
const visibleRows = computed(() =>
  rows.slice((page.value - 1) * RESULTS_PAGE_SIZE, page.value * RESULTS_PAGE_SIZE),
)
const stateCounts = computed(() => {
  const counts = new Map<ProbeState, number>()
  for (const { state } of rows) counts.set(state, (counts.get(state) ?? 0) + 1)
  return counts
})
const count = (state: ProbeState) => stateCounts.value.get(state) ?? 0
const summary = computed(() =>
  probeStates.map((state) => ({ state, total: count(state) })).filter((item) => item.total > 0),
)
const pending = computed(() => count('queued') + count('running'))
const processed = computed(() => rows.length - pending.value - count('cancelled'))
const progressLabel = computed(() =>
  t('admin.providers.bulkProbe.progress', { done: processed.value, total: rows.length }),
)
const progressWidth = computed(() =>
  rows.length ? `${(processed.value / rows.length) * 100}%` : '0%',
)

// selectMode accepts only supported values from the shared segmented control.
function selectMode(value: unknown) {
  if (value === 'probe' || value === 'question' || value === 'modeltrace') mode.value = value
}

// stateLabel distinguishes an inconclusive answer from an inconclusive probe.
// The two endpoints share a status spelling but use different explanations.
function stateLabel(state: ProbeState) {
  if (state === 'complete' || state === 'partial' || state === 'insufficient') {
    return t('providerIQ.traceStatus.' + state)
  }
  if (
    state === 'passed' ||
    state === 'suspected' ||
    state === 'pending_review' ||
    (state === 'inconclusive' && mode.value === 'question')
  ) {
    return t('pelicanTests.status.' + state)
  }
  if (state === 'healthy' || state === 'degraded' || state === 'inconclusive') {
    return t(`pelicanTests.probe.status.${stateProbeStatus[state]}`)
  }
  return t(`admin.providers.bulkProbe.state.${state}`)
}

// runQueue freezes the model and a shared question round before starting
// workers. Each worker checks cancellation after awaiting the endpoint, so a
// response arriving after Stop cannot replace a cancelled row.
async function runQueue() {
  if (!canStart.value) return
  started.value = true
  const input = { model_id: model.value.trim(), reasoning_effort: effort.value }
  const question: IQQuestionInput = {
    ...input,
    question_kind: kind.value,
    prompt: prompt.value.trim(),
    ...(textQuestion.value ? { expected_answer: expected.value.trim() } : {}),
    round_id: globalThis.crypto.randomUUID?.() ?? 'bulk-' + Date.now(),
  }
  let index = 0
  const signal = controller.signal
  const runWorker = async () => {
    while (!signal.aborted && index < rows.length) {
      const row = rows[index++]
      row.state = 'running'
      try {
        let result: TestResult
        if (mode.value === 'question') {
          result = { mode: 'question', data: await runIQQuestion(row.id, question, signal) }
        } else if (mode.value === 'modeltrace') {
          // The final stream event includes every sample. Keep only that
          // event so partial evidence never appears as a completed fingerprint.
          result = {
            mode: 'modeltrace',
            data: await runIQTrace(row.id, input, signal, () => undefined),
          }
        } else {
          result = {
            mode: 'probe',
            data: await runIQStateProbe(row.id, { model_id: input.model_id }, signal),
          }
        }
        if (signal.aborted) return
        row.result = result
        row.state = result.mode === 'probe' ? result.data.verdict : result.data.status
      } catch (error) {
        if (signal.aborted) return
        row.state = stateByErrorCode.get(extractApiErrorCode(error) ?? '') ?? 'failed'
      }
    }
  }
  await Promise.all(Array.from({ length: Math.min(PROBE_CONCURRENCY, rows.length) }, runWorker))
}

// stop aborts in-flight work and preserves completed results for inspection.
function stop() {
  controller.abort()
  for (const row of rows) {
    if (row.state === 'queued' || row.state === 'running') row.state = 'cancelled'
  }
}

// close releases every active request before dismissing this dialog.
function close() {
  stop()
  emit('close')
}

onBeforeUnmount(() => controller.abort())
</script>

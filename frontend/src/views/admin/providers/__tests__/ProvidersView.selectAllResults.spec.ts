import { useProtocolCatalogFixture } from '@/__tests__/helpers/protocolCatalog'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import type { IQStateProbeResult } from '@/api/admin/providerIQ'

import ProvidersView from '../ProvidersView.vue'
import Select from '@/components/common/Select.vue'

// ProvidersView.selectAllResults.spec.ts exercises bulk operations with a snapshot
// of checked accounts across pages. Provider requests stay local to each test
// so refreshing the table or changing selection cannot accidentally redirect a run.

const {
  listProviders,
  listWithEtag,
  getBatchTodayStats,
  exportData,
  getAllProxies,
  getAllGroups,
  previewRelogin,
  startRelogin,
  getOperation,
  listOperations,
  showWarning,
  showError,
  runIQStateProbe,
  runIQQuestion,
  runIQTrace,
} = vi.hoisted(() => ({
  listProviders: vi.fn(),
  listWithEtag: vi.fn(),
  getBatchTodayStats: vi.fn(),
  exportData: vi.fn(),
  getAllProxies: vi.fn(),
  getAllGroups: vi.fn(),
  previewRelogin: vi.fn(),
  startRelogin: vi.fn(),
  getOperation: vi.fn(),
  listOperations: vi.fn(),
  showWarning: vi.fn(),
  showError: vi.fn(),
  runIQStateProbe: vi.fn(),
  runIQQuestion: vi.fn(),
  runIQTrace: vi.fn(),
}))

vi.mock('@/api/admin/providerIQ', async (original) => ({
  ...(await original<typeof import('@/api/admin/providerIQ')>()),
  runIQStateProbe,
  runIQQuestion,
  runIQTrace,
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    providers: {
      list: listProviders,
      listWithEtag,
      getBatchTodayStats,
      exportData,
      batchDelete: vi.fn(),
      batchClearError: vi.fn(),
      batchRefresh: vi.fn(),
      previewRelogin,
      startRelogin,
      getOperation,
      listOperations,
      bulkUpdate: vi.fn(),
    },
    proxies: {
      getAll: getAllProxies,
    },
    groups: {
      getOptions: getAllGroups,
    },
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showWarning,
    showSuccess: vi.fn(),
    showInfo: vi.fn(),
  }),
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({
    token: 'test-token',
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

// makeProviders returns sequential Grok OAuth fixtures for the requested
// count.
const makeProviders = (count: number) =>
  Array.from({ length: count }, (_, index) => ({
    id: index + 1,
    name: `provider-${index + 1}`,
    platform: 'grok',
    type: 'oauth',
    status: 'active',
    schedulable: true,
    created_at: '2026-07-23T00:00:00Z',
    updated_at: '2026-07-23T00:00:00Z',
  }))

// ProviderBulkActionsBarStub displays selection counts and completeness while
// exposing select-page, select-all-results, and clear events to the page
// controller.
const ProviderBulkActionsBarStub = {
  props: ['selectedIds', 'totalResults', 'selectingAll', 'allResultsSelected'],
  emits: ['select-all-results', 'select-page', 'clear', 'run-bulk-probe', 'relogin'],
  template: `
    <div>
      <span data-test="selected-count">{{ selectedIds.length }}</span>
      <span data-test="total-results">{{ totalResults }}</span>
      <span data-test="all-results-selected">{{ String(allResultsSelected) }}</span>
      <button data-test="select-page" @click="$emit('select-page')">select page</button>
      <button data-test="select-all-results" @click="$emit('select-all-results')">select all</button>
      <button data-test="clear" @click="$emit('clear')">clear</button>
      <button data-test="run-bulk-probe" @click="$emit('run-bulk-probe')">run probe</button>
      <button data-test="relogin" @click="$emit('relogin')">relogin</button>
    </div>
  `,
}

// ProviderTableFiltersStub exposes a filter-change event that exercises page
// selection invalidation without introducing a particular filter field or
// dropdown interaction.
const ProviderTableFiltersStub = {
  emits: [
    'change', // notify parent of input change
  ],
  template: '<button data-test="change-filter" @click="$emit(\'change\')">change filter</button>',
}

// mountView exposes selection counts and filter-change events through provider
// page stubs. Configure list responses first; callers await loading before
// selecting the page or requesting the complete filtered result set.
const mountView = () =>
  mount(ProvidersView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: {
          template:
            '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>',
        },
        DataTable: {
          props: [
            'data', // provider rows supplied by page
          ],
          template: '<div data-test="data-table"></div>',
        },
        Pagination: true,
        ConfirmDialog: true,
        BaseDialog: {
          props: ['show'],
          template: '<section v-if="show !== false"><slot /><slot name="footer" /></section>',
        },
        TotpStepUpDialog: true,
        ProviderTableActions: {
          template: '<div><slot name="beforeCreate" /><slot name="after" /></div>',
        },
        ProviderTableFilters: ProviderTableFiltersStub,
        ProviderBulkActionsBar: ProviderBulkActionsBarStub,
        ProviderActionMenu: true,
        ImportDataModal: true,
        ReAuthProviderModal: true,
        ProviderTestModal: true,
        ProviderStatsModal: true,
        ScheduledTestsPanel: true,
        SyncFromCrsModal: true,
        TempUnschedStatusModal: true,
        ErrorPassthroughRulesModal: true,
        TLSFingerprintProfilesModal: true,
        TLSFingerprintRoutersModal: true,
        CreateProviderModal: true,
        EditProviderModal: true,
        BulkEditProviderModal: true,
        PlatformTypeBadge: true,
        ProviderCapacityCell: true,
        ProviderStatusIndicator: true,
        ProviderTodayStatsCell: true,
        ProviderGroupsCell: true,
        ProviderUsageCell: true,
        Icon: true,
      },
    },
  })

function probeResult(
  id: number,
  verdict: IQStateProbeResult['verdict'] = 'healthy',
): IQStateProbeResult {
  return {
    account_id: id,
    requested_model: 'gpt-6-astra',
    model: 'gpt-6-astra',
    verdict,
    mint_status: 200,
    continue_status: verdict === 'inconclusive' ? 429 : 200,
    mint_completed: true,
    continue_completed: verdict !== 'inconclusive',
    mint_latency_ms: 18,
    continue_latency_ms: 24,
    new_ticket: verdict === 'degraded',
    finished_at: '2026-11-19T00:00:00Z',
    latency_ms: 42,
  }
}

function pendingProbe() {
  let resolve!: (result: IQStateProbeResult) => void
  const promise = new Promise<IQStateProbeResult>((done) => {
    resolve = done
  })
  return { promise, resolve }
}

describe('admin ProvidersView select all filtered results', () => {
  beforeEach(() => {
    // Suppress the expected page-load error log while preserving the showError
    // spy, which verifies the failure notification consumed by the interface.
    vi.spyOn(console, 'error').mockImplementation(() => {})
    // Clear persisted table choices before selection requests so page-size and
    // filter assumptions remain controlled by the list fixture for each case.
    localStorage.clear()
    listProviders.mockReset()
    listWithEtag.mockReset()
    getBatchTodayStats.mockReset()
    exportData.mockReset()
    getAllProxies.mockReset()
    getAllGroups.mockReset()
    previewRelogin.mockReset()
    startRelogin.mockReset()
    getOperation.mockReset()
    listOperations.mockReset()
    showError.mockReset()
    showWarning.mockReset()
    runIQStateProbe.mockReset()
    runIQQuestion.mockReset()
    runIQTrace.mockReset()

    listWithEtag.mockResolvedValue({
      notModified: true,
      etag: null,
      data: null,
    })
    getBatchTodayStats.mockResolvedValue({ stats: {} })
    getAllProxies.mockResolvedValue([])
    getAllGroups.mockResolvedValue([])
  })

  afterEach(() => {
    vi.restoreAllMocks()
    vi.unstubAllGlobals()
  })

  it.each([true, false])('二次验证通过后下载 Sub2API 账号文件，选中本页为 %s', async (selected) => {
    const rows = makeProviders(2)
    listProviders.mockResolvedValue({ items: rows, total: 2, page: 1, page_size: 20, pages: 1 })
    const accounts = [
      { name: 'fixture OAuth', type: 'oauth' },
      { name: 'fixture Qoder', type: 'cosy' },
    ]
    const archive = {
      exported_at: '2026-11-19T00:00:00Z',
      accounts,
      proxies: [],
      ...(selected ? {} : { skipped_shadows: 1 }),
    }
    exportData.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockResolvedValueOnce(archive)
    const createURL = vi.fn((_blob: Blob) => 'blob:fixture')
    const revokeURL = vi.fn()
    vi.stubGlobal(
      'URL',
      class extends URL {
        static createObjectURL = createURL
        static revokeObjectURL = revokeURL
      },
    )
    const download = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    const wrapper = mountView()
    await flushPromises()
    if (selected) await wrapper.get('[data-test="select-page"]').trigger('click')

    const dialog = wrapper
      .findAllComponents({ name: 'ConfirmDialog' })
      .find((item) => item.props('title') === 'admin.providers.dataExport')!
    dialog.vm.$emit('confirm')
    await flushPromises()
    expect(download).not.toHaveBeenCalled()
    const { controller } = wrapper.getComponent({ name: 'TotpStepUpDialog' }).props()
    controller.onVerified()
    await flushPromises()

    const scope = selected
      ? { ids: [1, 2] }
      : { filters: expect.objectContaining({ sort_by: expect.any(String) }) }
    expect(exportData).toHaveBeenLastCalledWith({
      format: 'sub2api',
      includeProxies: true,
      ...scope,
    })
    expect(download).toHaveBeenCalledTimes(1)
    expect(download.mock.contexts[0].download).toMatch(/^sub2api-account-\d{14}\.json$/)
    const reader = new FileReader()
    const content = new Promise((resolve) => {
      reader.onload = () => resolve(reader.result)
    })
    reader.readAsText(createURL.mock.calls[0][0])
    expect(JSON.parse(String(await content))).toEqual(archive)
    expect(revokeURL).toHaveBeenCalledWith('blob:fixture')
    const warning = selected
      ? 'admin.providers.dataExportedUnsupportedTypes'
      : 'admin.providers.dataExportedSkippedShadows admin.providers.dataExportedUnsupportedTypes'
    expect(showWarning).toHaveBeenCalledWith(warning)
    wrapper.unmount()
  })

  it('服务器返回 TokenRouter 文件时提示格式错误并取消下载', async () => {
    listProviders.mockResolvedValue({ items: [], total: 0, page: 1, page_size: 20, pages: 1 })
    exportData.mockResolvedValue({
      type: 'tokenrouter-data',
      version: 2,
      providers: [],
      proxies: [],
    })
    const download = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    const wrapper = mountView()
    await flushPromises()
    const dialog = wrapper
      .findAllComponents({ name: 'ConfirmDialog' })
      .find((item) => item.props('title') === 'admin.providers.dataExport')!
    dialog.vm.$emit('confirm')
    await flushPromises()
    expect(showError).toHaveBeenCalledWith('admin.providers.dataExportUnexpectedFormat')
    expect(download).not.toHaveBeenCalled()
    wrapper.unmount()
  })

  // Forty-five matching providers extend beyond the displayed twenty rows.
  // Selecting all publishes every ID, changing the total clears the
  // completeness indicator, and changing filters empties selection.
  it('selects all matching IDs in one commit and clears the selection when filters change', async () => {
    const allProviders = makeProviders(45)
    listProviders.mockImplementation(async (_page: number, pageSize: number) => {
      if (pageSize === 1000) {
        return {
          items: allProviders,
          total: 45,
          page: 1,
          page_size: 1000,
          pages: 1,
        }
      }
      return {
        items: allProviders.slice(0, 20),
        total: 45,
        page: 1,
        page_size: 20,
        pages: 3,
      }
    })

    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('45')
    expect(wrapper.get('[data-test="total-results"]').text()).toBe('45')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('true')
    expect(listProviders).toHaveBeenCalledWith(
      1,
      1000,
      expect.objectContaining({
        lite: '1',
        include_scheduler_score: '0',
      }),
    )

    const vm = wrapper.vm as unknown as {
      // The page owns this mutable pagination object; changing its total
      // recomputes whether selection covers every result.
      pagination: {
        total: number // matching provider count
      }
    }
    vm.pagination.total = 46
    await wrapper.vm.$nextTick()
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('false')

    await wrapper.get('[data-test="change-filter"]').trigger('click')

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('0')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('false')
  })

  // The complete-results request fails after the current page has been
  // selected. The twenty selected IDs remain available, the completeness
  // indicator stays false, and the page reports failure.
  it('keeps the original page selection when loading all results fails', async () => {
    const currentPage = makeProviders(20)
    listProviders.mockImplementation(async (_page: number, pageSize: number) => {
      if (pageSize === 1000) {
        throw new Error('load all failed')
      }
      return {
        items: currentPage,
        total: 45,
        page: 1,
        page_size: 20,
        pages: 3,
      }
    })

    const wrapper = mountView()
    await flushPromises()

    await wrapper.get('[data-test="select-page"]').trigger('click')
    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('20')

    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()

    expect(wrapper.get('[data-test="selected-count"]').text()).toBe('20')
    expect(wrapper.get('[data-test="all-results-selected"]').text()).toBe('false')
    expect(showError).toHaveBeenCalledWith('admin.providers.bulkActions.selectAllFailed')
  })

  // A custom question needs a prompt before submission. Both accounts must
  // receive the same question, model and reference in one round without a probe.
  it('群体题目测试为选中账号提交相同题目，逐行展示作答', async () => {
    listProviders.mockResolvedValue({ items: makeProviders(2), total: 2, pages: 1 })
    runIQQuestion.mockImplementation(async (id, input) => ({
      ...input,
      requested_model: input.model_id,
      status: 'passed',
      answer: 'sample-' + id,
      latency_ms: 100,
    }))
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="run-bulk-probe"]').trigger('click')
    await wrapper.get('[data-testid="bulk-iq-question"]').trigger('click')
    await wrapper.get('#bulk-iq-model').setValue('gpt-6.3-astra')
    wrapper.getComponent(Select).vm.$emit('update:modelValue', 'high')
    wrapper
      .findAllComponents(Select)
      .find((item) => item.attributes('data-testid') === 'bulk-iq-kind')!
      .vm.$emit('update:modelValue', 'custom_text')
    await flushPromises()
    const start = wrapper.get('[data-testid="provider-bulk-probe-start"]')
    expect(start.attributes('disabled')).toBeDefined()
    await wrapper.get('#bulk-iq-prompt').setValue('2+3?')
    await wrapper.get('#bulk-iq-expected').setValue('5')
    expect(runIQQuestion).not.toHaveBeenCalled()
    await start.trigger('click')
    await flushPromises()
    expect(runIQQuestion.mock.calls.map(([id]) => id)).toEqual([1, 2])
    expect(runIQQuestion.mock.calls[0][1]).toEqual({
      model_id: 'gpt-6.3-astra',
      question_kind: 'custom_text',
      prompt: '2+3?',
      expected_answer: '5',
      reasoning_effort: 'high',
      round_id: expect.any(String),
    })
    expect(runIQQuestion.mock.calls[1][1]).toEqual(runIQQuestion.mock.calls[0][1])
    expect(runIQStateProbe).not.toHaveBeenCalled()
    const row = wrapper.get('[data-testid="provider-bulk-probe-row-2"]')
    expect(row.text()).toContain('pelicanTests.status.passed')
    await row.get('button').trigger('click')
    expect(row.text()).toContain('sample-2')
    wrapper.unmount()
  })

  // The fingerprint endpoint returns a final analysis for one row and too few
  // samples for another. Neither result should use the probe verdict labels.
  it('群体 ModelTrace 测试展示指纹概率、采样详情和样本不足', async () => {
    listProviders.mockResolvedValue({ items: makeProviders(2), total: 2, pages: 1 })
    runIQTrace.mockImplementation(async (id) => ({
      status: id === 1 ? 'complete' : 'insufficient',
      requested_model: 'test-model',
      samples: [],
      bank: { models: [], algorithm: 'test', sha256: 'fixture' },
      analysis:
        id === 1
          ? {
              prediction: 'fixture-model',
              probability: 0.815,
              used_outputs: 3,
              candidates: [],
              families: [],
            }
          : undefined,
    }))
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="run-bulk-probe"]').trigger('click')
    await wrapper.get('[data-testid="bulk-iq-modeltrace"]').trigger('click')
    await wrapper.get('#bulk-iq-model').setValue('test-model')
    expect(runIQTrace).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="provider-bulk-probe-start"]').trigger('click')
    await flushPromises()
    expect(runIQTrace).toHaveBeenCalledTimes(2)
    expect(runIQTrace).toHaveBeenCalledWith(
      1,
      { model_id: 'test-model', reasoning_effort: '' },
      expect.any(AbortSignal),
      expect.any(Function),
    )
    expect(runIQStateProbe).not.toHaveBeenCalled()
    expect(runIQQuestion).not.toHaveBeenCalled()
    const row = wrapper.get('[data-testid="provider-bulk-probe-row-1"]')
    expect(row.text()).toContain('fixture-model · 81.5%')
    await row.get('button').trigger('click')
    expect(row.text()).toContain('providerIQ.traceConclusion')
    expect(wrapper.get('[data-testid="provider-bulk-probe-row-2"]').text()).toContain(
      'providerIQ.traceStatus.insufficient',
    )
    wrapper.unmount()
  })

  // The selected accounts span multiple pages. Only three workers may run at
  // once and changing the table selection must leave the original queue intact.
  it('批量探针使用跨页选择快照，按三个并发处理每个账号并显示各自结果', async () => {
    const allProviders = makeProviders(7)
    listProviders.mockImplementation(async (_page: number, pageSize: number) => ({
      items: pageSize === 1000 ? allProviders : allProviders.slice(0, 3),
      total: 7,
    }))
    const pending = allProviders.slice(0, 3).map(pendingProbe)
    runIQStateProbe
      .mockReturnValueOnce(pending[0].promise)
      .mockReturnValueOnce(pending[1].promise)
      .mockReturnValueOnce(pending[2].promise)
      .mockRejectedValueOnce({ reason: 'IQ_TEST_UNSUPPORTED' })
      .mockRejectedValueOnce({ reason: 'IQ_TEST_BUSY' })
      .mockRejectedValueOnce({ reason: 'IQ_TEST_NOT_FOUND' })
      .mockRejectedValueOnce({ reason: 'IQ_TEST_FAILED' })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()
    await wrapper.get('[data-test="run-bulk-probe"]').trigger('click')
    expect(runIQStateProbe).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="provider-bulk-probe-start"]').trigger('click')
    expect(runIQStateProbe).toHaveBeenCalledTimes(3)
    expect(runIQStateProbe).toHaveBeenLastCalledWith(
      3,
      { model_id: 'gpt-6-astra' },
      expect.any(AbortSignal),
    )

    await wrapper.get('[data-test="run-bulk-probe"]').trigger('click')
    await wrapper.get('[data-test="clear"]').trigger('click')
    expect(runIQStateProbe).toHaveBeenCalledTimes(3)

    pending[0].resolve(probeResult(1))
    pending[1].resolve(probeResult(2, 'degraded'))
    pending[2].resolve(probeResult(3, 'inconclusive'))
    await flushPromises()
    expect(runIQStateProbe.mock.calls.map(([id]) => id)).toEqual([1, 2, 3, 4, 5, 6, 7])
    const row = (id: number) => wrapper.get(`[data-testid="provider-bulk-probe-row-${id}"]`)
    expect(row(1).text()).toContain('provider-1')
    expect(row(1).text()).toContain('pelicanTests.probe.status.passed')
    expect(row(2).text()).toContain('pelicanTests.probe.status.suspected')
    expect(row(3).text()).toContain('pelicanTests.probe.status.inconclusive')
    expect(row(4).text()).toContain('#4')
    expect(row(4).text()).toContain('admin.providers.bulkProbe.state.unsupported')
    expect(row(5).text()).toContain('admin.providers.bulkProbe.state.busy')
    expect(row(6).text()).toContain('admin.providers.bulkProbe.state.missing')
    expect(row(7).text()).toContain('admin.providers.bulkProbe.state.failed')
    expect(wrapper.get('[role="progressbar"]').attributes('aria-valuenow')).toBe('7')
    await row(2).get('button').trigger('click')
    expect(row(2).get('[data-testid="iq-probe-next-status"]').text()).toBe('200')
    expect(allProviders.every((provider) => provider.schedulable)).toBe(true)
    wrapper.unmount()
  })

  it('停止探针后保留已完成结果，忽略迟到的响应和剩余队列', async () => {
    listProviders.mockResolvedValue({ items: makeProviders(5), total: 5, pages: 1 })
    const pending = pendingProbe()
    runIQStateProbe.mockResolvedValueOnce(probeResult(1)).mockReturnValue(pending.promise)
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="run-bulk-probe"]').trigger('click')
    expect(runIQStateProbe).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="provider-bulk-probe-start"]').trigger('click')
    await flushPromises()
    expect(runIQStateProbe).toHaveBeenCalledTimes(4)

    await wrapper.get('[data-testid="provider-bulk-probe-stop"]').trigger('click')
    expect(runIQStateProbe.mock.calls.every(([, , signal]) => signal.aborted)).toBe(true)
    pending.resolve(probeResult(2, 'degraded'))
    await flushPromises()
    expect(runIQStateProbe).toHaveBeenCalledTimes(4)
    expect(wrapper.get('[data-testid="provider-bulk-probe-row-1"]').text()).toContain(
      'pelicanTests.probe.status.passed',
    )
    for (const id of [2, 3, 4, 5]) {
      expect(wrapper.get(`[data-testid="provider-bulk-probe-row-${id}"]`).text()).toContain(
        'admin.providers.bulkProbe.state.cancelled',
      )
    }
    wrapper.unmount()
  })

  it('全部账号不支持探针时显示每个账号的原因并结束测试', async () => {
    listProviders.mockResolvedValue({ items: makeProviders(4), total: 4, pages: 1 })
    runIQStateProbe.mockRejectedValue({ reason: 'IQ_TEST_UNSUPPORTED' })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="run-bulk-probe"]').trigger('click')
    expect(runIQStateProbe).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="provider-bulk-probe-start"]').trigger('click')
    await flushPromises()

    expect(runIQStateProbe.mock.calls.map(([id]) => id)).toEqual([1, 2, 3, 4])
    const rows = wrapper.findAll('[data-testid^="provider-bulk-probe-row-"]')
    expect(rows).toHaveLength(4)
    expect(
      rows.every((row) => row.text().includes('admin.providers.bulkProbe.state.unsupported')),
    ).toBe(true)
    expect(wrapper.find('[data-testid="provider-bulk-probe-stop"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('离开提供商页面时取消在途探针和剩余队列', async () => {
    listProviders.mockResolvedValue({ items: makeProviders(4), total: 4, pages: 1 })
    const pending = pendingProbe()
    runIQStateProbe.mockReturnValue(pending.promise)
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-page"]').trigger('click')
    await wrapper.get('[data-test="run-bulk-probe"]').trigger('click')
    expect(runIQStateProbe).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="provider-bulk-probe-start"]').trigger('click')
    expect(runIQStateProbe).toHaveBeenCalledTimes(3)

    wrapper.unmount()
    expect(runIQStateProbe.mock.calls.every(([, , signal]) => signal.aborted)).toBe(true)
    pending.resolve(probeResult(1))
    await flushPromises()
    expect(runIQStateProbe).toHaveBeenCalledTimes(3)
  })

  // The eligible account comes from the last page of a full selection.
  // History must show that same ID when the relogin completes.
  it('previews relogin for the full selection and tracks eligible accounts after confirmation', async () => {
    const rows = makeProviders(45)
    listProviders.mockImplementation(async (_page: number, pageSize: number) => ({
      items: rows.slice(0, pageSize),
      total: rows.length,
      page: 1,
      page_size: pageSize,
      pages: 3,
    }))
    previewRelogin.mockResolvedValue({
      items: rows.map((row) => ({
        provider_id: row.id,
        name: row.name,
        eligible: row.id === 45,
        binding: row.id === 45 ? 'confirmed-membership' : undefined,
        reason: row.id === 45 ? undefined : 'Account requires manual authorization',
      })),
    })
    const operation = {
      id: 'relogin-45',
      provider_id: 45,
      provider_name: 'provider-45',
      kind: 'relogin',
      state: 'queued',
    }
    startRelogin.mockResolvedValue({ operations: [operation] })
    getOperation.mockResolvedValue({
      ...operation,
      state: 'needs_action',
      message: 'Open the authorization dialog',
    })
    const wrapper = mountView()
    await flushPromises()
    await wrapper.get('[data-test="select-all-results"]').trigger('click')
    await flushPromises()

    await wrapper.get('[data-test="relogin"]').trigger('click')
    await flushPromises()
    expect(previewRelogin.mock.calls[0][0]).toEqual(rows.map((row) => row.id))
    expect(wrapper.text()).toContain('provider-45')
    expect(wrapper.text()).toContain('Account requires manual authorization')
    expect(startRelogin).not.toHaveBeenCalled()

    await wrapper.get('[data-testid="confirm-provider-relogin"]').trigger('click')
    await flushPromises()
    expect(startRelogin).toHaveBeenCalledExactlyOnceWith([45], { 45: 'confirmed-membership' })
    expect(getOperation.mock.calls[0][0]).toBe('relogin-45')
    expect(wrapper.text()).toContain('admin.providers.operations.states.needs_action')
    expect(wrapper.text()).toContain('Open the authorization dialog')

    const close = wrapper.findAll('button').find((button) => button.text() === 'common.close')
    await close!.trigger('click')
    listOperations.mockResolvedValue({
      operations: [{ ...operation, state: 'succeeded', result: { provider_id: 45 } }],
    })
    await wrapper.get('[title="admin.providers.moreActions"]').trigger('click')
    const history = Array.from(document.body.querySelectorAll('button')).find(
      (button) => button.textContent?.trim() === 'admin.providers.operations.history',
    )
    expect(history).toBeDefined()
    history!.click()
    await flushPromises()
    expect(wrapper.text()).toContain('admin.providers.operations.states.succeeded')
    expect(wrapper.text()).toContain('#45')
    expect(startRelogin).toHaveBeenCalledTimes(1)
    wrapper.unmount()
  })
})

useProtocolCatalogFixture()

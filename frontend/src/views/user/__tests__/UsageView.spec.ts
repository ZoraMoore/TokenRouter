import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createPinia } from 'pinia'

import UsageView from '../UsageView.vue'

// UsageView.spec.ts tests user usage filters, error visibility, team scope, and CSV export.
// API substitutes expose parameters from the page loaders. The export tests inspect the
// downloaded files and check how active background tasks affect the toolbar badge.

enableAutoUnmount(afterEach)

// User and team API substitutes record queries and control membership, public error
// visibility, translated options, chart data, background export tasks, and notifications.
const {
  authState,
  query,
  getStats,
  getDashboardModels,
  getDashboardSnapshotV2,
  listMyErrorRequests,
  listExportTasks,
  publicSettings,
  list,
  getAvailable,
  getCurrentTeam,
  getTeamKeys,
  getTeamMembers,
  getTeamMemberUsage,
  showError,
  showWarning,
  showSuccess,
  showInfo,
} = vi.hoisted(() => ({
  authState: { user: { id: 17 } as { id: number } | null },
  query: vi.fn(),
  getStats: vi.fn(),
  getDashboardModels: vi.fn(),
  getDashboardSnapshotV2: vi.fn(),
  listMyErrorRequests: vi.fn(),
  listExportTasks: vi.fn(),
  publicSettings: { allow_user_view_error_requests: undefined as boolean | undefined },
  list: vi.fn(),
  getAvailable: vi.fn(),
  getCurrentTeam: vi.fn(),
  getTeamKeys: vi.fn(),
  getTeamMembers: vi.fn(),
  getTeamMemberUsage: vi.fn(),
  showError: vi.fn(),
  showWarning: vi.fn(),
  showSuccess: vi.fn(),
  showInfo: vi.fn(),
}))

// messages supplies user CSV headers and column-setting labels so export assertions
// compare the complete user-facing field sequence.
const messages: Record<string, string> = {
  'usage.time': 'Time',
  'usage.reasoningEffort': 'Reasoning Effort',
  'usage.inboundEndpoint': 'Inbound Endpoint',
  'admin.usage.ipAddress': 'IP Address',
  'admin.usage.inputTokens': 'Input Tokens',
  'admin.usage.outputTokens': 'Output Tokens',
  'admin.usage.cacheReadTokens': 'Cache Read Tokens',
  'admin.usage.cacheCreationTokens': 'Cache Creation Tokens',
  'usage.rate': 'Rate Multiplier',
  'usage.userBilled': 'Billed Cost',
  'usage.original': 'Original Cost',
  'usage.firstToken': 'TTFT (ms)',
  'usage.ttftMode': 'TTFT mode',
  'usage.latencyFirstToken': 'First output',
  'usage.duration': 'Duration (ms)',
  'usage.tps': 'TPS',
  'usage.tpsExport': 'TPS (tok/s)',

  'admin.dashboard.timeRange': 'Time range',
  'admin.dashboard.granularity': 'Granularity',
  'admin.dashboard.day': 'Day',
  'admin.dashboard.hour': 'Hour',
  'admin.users.columnSettings': 'Columns',
  'admin.usage.group': 'Group',
  'admin.usage.billingType': 'Billing type',
  'admin.usage.billingMode': 'Billing mode',
  'admin.usage.allTypes': 'All types',
  'admin.usage.allBillingTypes': 'All billing types',
  'admin.usage.billingTypeBalance': 'Balance',
  'admin.usage.billingTypeSubscription': 'Subscription',
  'admin.usage.allBillingModes': 'All billing modes',
  'admin.usage.billingModeToken': 'Token',
  'admin.usage.billingModePerRequest': 'Per request',
  'admin.usage.billingModeImage': 'Image',
  'admin.usage.allGroups': 'All groups',
  'admin.usage.allModels': 'All models',
  'usage.allApiKeys': 'All API Keys',
  'usage.apiKeyFilter': 'API Key',
  'usage.model': 'Model',
  'usage.type': 'Type',
  'usage.ws': 'WS',
  'usage.stream': 'Stream',
  'usage.sync': 'Sync',
  'usage.exportCsv': 'Export',
  'usage.compactionFilter': 'Compaction',
  'usage.nativeCompactionV2': 'Native compaction',
  'usage.legacyCompaction': 'Legacy compaction',
  'requests.id': 'Request ID',
  'usage.failedToLoad': 'Failed to load',
  'common.refresh': 'Refresh',
  'common.reset': 'Reset',
}

vi.mock('@/api', () => ({
  usageAPI: {
    query,
    getStats,
    getDashboardModels,
    getDashboardSnapshotV2,
    listMyErrorRequests,
    listExportTasks,
  },
  keysAPI: {
    list,
  },
  userGroupsAPI: {
    getAvailable,
  },
}))

vi.mock('@/api/usage', () => ({
  usageAPI: {
    query,
    getStats,
    getDashboardModels,
    getDashboardSnapshotV2,
    listMyErrorRequests,
    listExportTasks,
  },
}))

vi.mock('@/api/team', () => ({
  teamAPI: {
    current: getCurrentTeam,
    keys: getTeamKeys,
    members: getTeamMembers,
    memberUsage: getTeamMemberUsage,
  },
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showWarning,
    showSuccess,
    showInfo,
    cachedPublicSettings: publicSettings,
  }),
}))

vi.mock('@/stores/auth', () => ({
  useAuthStore: () => authState,
}))

vi.mock('@/composables/useBalanceDisplay', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/composables/useBalanceDisplay')>()
  return {
    ...actual,
    useBalanceDisplay: () => ({
      ...actual.useBalanceDisplay(),
      balanceUnitName: { value: 'Credits' },
      usdUnitName: 'USD',
    }),
  }
})

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) => {
        if (key === 'usage.exportPanel.activeCountLabel') {
          return `Export (${params?.count ?? 0})`
        }
        return messages[key] ?? key
      },
    }),
  }
})

// simpleStub exposes the child slots or props exercised by this suite while leaving the
// owning component logic active.
const simpleStub = { template: '<div><slot /></div>' }
// chartStub omits chart rendering while leaving the usage page loaders active
// for API request and filter assertions.
const chartStub = { template: '<div />' }
// UsageTableStub accepts visible columns and member presentation flags so tests inspect
// user permissions and team attribution configuration.
const UsageTableStub = {
  props: [
    'data', // Submitted usage log records
    'columns', // visible table column definitions
    'userClickable', // administrator navigation permission flag
    'compactUserColumn', // compact member attribution flag
    'showProtocolConversion', // administrator protocol-conversion visibility flag
    'showUpstreamEndpoint', // administrator upstream-endpoint visibility flag
  ],
  template: '<div data-test="usage-table" />',
}
// Render UsageTable cell slots so mouse events reach the component's popover
// handlers and exercise the actual hover behavior.
const UsageCellsStub = {
  props: ['data'],
  template: `
    <div>
      <div v-for="row in data" :key="row.id">
        <div data-test="usage-cost-cell"><slot name="cell-cost" :row="row" /></div>
        <div data-test="usage-tokens-cell"><slot name="cell-tokens" :row="row" /></div>
        <div data-test="usage-latency-cell"><slot name="cell-latency" :row="row" /></div>
      </div>
    </div>
  `,
}
// UsageExportDialogStub captures inherited date, filter, and chip props and exposes events
// used to drive active background export badge transitions.
const UsageExportDialogStub = {
  name: 'UsageExportDialog',
  props: [
    'show', // modal visibility flag
    'mode', // user or administrator mode
    'startDate', // inherited inclusive start date
    'endDate', // inherited inclusive end date
    'filters', // inherited filter object
    'filterLabels', // human-readable filter summary chips
  ],
  emits: ['close', 'tasksChanged', 'activeIdsChanged'],
  template: '<div data-test="usage-export-dialog" />',
}

// usageLog supplies representative usage measurements reused by rendering cases, with each
// test overriding the fields relevant to its scenario.
const usageLog = {
  id: 1,
  request_id: 'req-user-export',
  actual_cost: 0.092883,
  total_cost: 0.092883,
  rate_multiplier: 1,
  service_tier: 'priority',
  input_cost: 0.020285,
  output_cost: 0.00303,
  cache_creation_cost: 0.000001,
  cache_read_cost: 0.069568,
  input_tokens: 4057,
  output_tokens: 101,
  cache_creation_tokens: 4,
  cache_read_tokens: 278272,
  cache_creation_5m_tokens: 0,
  cache_creation_1h_tokens: 0,
  image_count: 0,
  image_size: null,
  ttft_ms: 12,
  ttft_mode: 'first_output',
  tps: 303.3,
  duration_ms: 345,
  created_at: '2026-03-08T00:00:00Z',
  model: 'gpt-5.4',
  reasoning_effort: null,
  ip_address: '203.0.113.10',
  api_key: { name: 'demo-key' },
  billing_mode: 'token',
  request_type: 'sync',
  stream: false,
}

function mountUsageView({ renderUsageTable = false } = {}) {
  return mount(UsageView, {
    global: {
      plugins: renderUsageTable ? [createPinia()] : [],
      stubs: {
        AppLayout: simpleStub,
        Pagination: true,
        Select: true,
        FilterOptions: true,
        DateRangePicker: true,
        Icon: true,
        UsageStatsCards: chartStub,
        UsageTable: renderUsageTable ? false : UsageTableStub,
        DataTable: UsageCellsStub,
        Teleport: true,
        UsageExportDialog: UsageExportDialogStub,
        ModelDistributionChart: chartStub,
        GroupDistributionChart: chartStub,
        EndpointDistributionChart: chartStub,
        TokenUsageTrend: chartStub,
        TeamMemberUsageCharts: chartStub,
        UserErrorRequestsTable: true,
      },
    },
  })
}

describe('user UsageView', () => {
  beforeEach(() => {
    localStorage.clear()
    authState.user = { id: 17 }
    query.mockReset()
    getStats.mockReset()
    getDashboardModels.mockReset()
    getDashboardSnapshotV2.mockReset()
    listMyErrorRequests.mockReset().mockResolvedValue({ items: [], total: 0, pages: 0 })
    listExportTasks.mockReset().mockResolvedValue({
      items: [],
      total: 0,
      page: 1,
      page_size: 10,
      pages: 0,
    })
    publicSettings.allow_user_view_error_requests = undefined
    list.mockReset()
    getAvailable.mockReset()
    getCurrentTeam.mockReset()
    getTeamKeys.mockReset()
    getTeamMembers.mockReset()
    getTeamMemberUsage.mockReset()
    showError.mockReset()
    showWarning.mockReset()
    showSuccess.mockReset()
    showInfo.mockReset()

    query.mockResolvedValue({ items: [usageLog], total: 1, pages: 1 })
    getStats.mockResolvedValue({
      total_requests: 1,
      total_input_tokens: 10,
      total_output_tokens: 20,
      total_cache_tokens: 0,
      total_tokens: 30,
      total_cost: 0.1,
      total_actual_cost: 0.08,
      average_duration_ms: 12,
      endpoints: [],
      upstream_endpoints: [],
      endpoint_paths: [],
    })
    getDashboardModels.mockResolvedValue({
      models: [
        {
          model: 'gpt-5.4',
          requests: 1,
          input_tokens: 10,
          output_tokens: 20,
          cache_creation_tokens: 0,
          cache_read_tokens: 0,
          total_tokens: 30,
          cost: 0.1,
          actual_cost: 0.08,
        },
      ],
      start_date: '2026-03-08',
      end_date: '2026-03-08',
    })
    getDashboardSnapshotV2.mockResolvedValue({
      generated_at: '2026-03-08T00:00:00Z',
      start_date: '2026-03-08',
      end_date: '2026-03-08',
      granularity: 'hour',
      trend: [],
      groups: [],
    })
    list.mockResolvedValue({ items: [{ id: 1, name: 'demo-key' }] })
    getAvailable.mockResolvedValue([{ id: 1, name: 'default' }])
    getCurrentTeam.mockRejectedValue({ response: { status: 404 } })
    getTeamKeys.mockResolvedValue([])
    getTeamMembers.mockResolvedValue([])
    getTeamMemberUsage.mockResolvedValue([])
  })

  it('本人测试账号在指定分组预览 0.14 倍率，金额和查询记录使用计费数值', async () => {
    authState.user = { id: 233 }
    const billedLog = { ...usageLog, user_id: 233, group_id: 8, rate_multiplier: 0.2 }
    const otherGroupLog = { ...billedLog, id: 2, group_id: 9 }
    const otherUserLog = { ...billedLog, id: 3, user_id: 234 }
    const historyLog = { ...billedLog, id: 4, rate_multiplier: 0.1 }
    const freeLog = { ...billedLog, id: 5, rate_multiplier: 0 }
    const items = [billedLog, otherGroupLog, otherUserLog, historyLog, freeLog]
    query.mockResolvedValue({ items, total: items.length, pages: 1 })

    const wrapper = mountUsageView()
    await flushPromises()

    const rows = wrapper.findComponent(UsageTableStub).props('data')
    expect(rows[0]).toEqual({ ...billedLog, rate_multiplier: 0.14 })
    expect(rows[0]).not.toBe(billedLog)
    expect(rows.slice(1)).toEqual(items.slice(1))
    expect(billedLog.rate_multiplier).toBe(0.2)
    expect((wrapper.vm as any).usageLogs[0]).toEqual(billedLog)
  })

  it('倍率预览记录的费用、Token 和耗时浮层可以显示', async () => {
    authState.user = { id: 233 }
    const billedLog = {
      ...usageLog,
      user_id: 233,
      group_id: 8,
      rate_multiplier: 0.2,
      detailed_timing: { request_content_length: 1024 },
    }
    query.mockResolvedValue({ items: [billedLog], total: 1, pages: 1 })

    const wrapper = mountUsageView({ renderUsageTable: true })
    await flushPromises()

    const costTrigger = wrapper.get('[data-test="usage-cost-cell"] .group.relative')
    await costTrigger.trigger('mouseenter')
    await flushPromises()

    const costTooltip = wrapper.get('[data-testid="cost-detail-tooltip"]')
    expect(costTooltip.classes()).not.toContain('invisible')
    expect(costTooltip.text()).toContain('0.14x')
    expect(costTooltip.text()).toContain('$0.092883')
    await costTrigger.trigger('mouseleave')

    const tokenTrigger = wrapper.get('[data-test="usage-tokens-cell"] .group.relative')
    await tokenTrigger.trigger('mouseenter')
    await flushPromises()
    expect(wrapper.get('[data-testid="token-detail-tooltip"]').classes()).not.toContain('invisible')
    await tokenTrigger.trigger('mouseleave')

    await wrapper.get('[data-test="usage-latency-cell"] button').trigger('mouseenter')
    await flushPromises()
    expect(wrapper.get('[data-testid="timing-detail-tooltip"]').classes()).not.toContain(
      'invisible',
    )
    expect(billedLog.rate_multiplier).toBe(0.2)
    expect((wrapper.vm as any).usageLogs[0]).toEqual(billedLog)
  })

  it.each([234, null])('其他登录账号 %s 按记录展示倍率', async (userID) => {
    authState.user = userID === null ? null : { id: userID }
    const billedLog = { ...usageLog, user_id: 233, group_id: 8, rate_multiplier: 0.2 }
    query.mockResolvedValue({ items: [billedLog], total: 1, pages: 1 })

    const wrapper = mountUsageView()
    await flushPromises()

    expect(wrapper.findComponent(UsageTableStub).props('data')).toEqual([billedLog])
  })

  it('loads logs, stats, model stats, and snapshot on first render', async () => {
    mountUsageView()
    await flushPromises()

    expect(query).toHaveBeenCalled()
    expect(getStats).toHaveBeenCalled()
    expect(getDashboardModels).toHaveBeenCalled()
    expect(getDashboardSnapshotV2).toHaveBeenCalledWith(
      expect.objectContaining({
        include_trend: true,
        include_model_stats: false,
        include_group_stats: true,
      }),
    )
    expect(list).toHaveBeenCalledWith(1, 100, { scope: 'personal' })
    expect(getAvailable).toHaveBeenCalledWith('personal', undefined, false)
  })

  // Group options contain translated and legacy names before a locale change. The test
  // protects display-name precedence and refreshing the selected language's labels after
  // language restoration.
  it('分组筛选使用展示名称，并在切换语言后刷新', async () => {
    getAvailable.mockResolvedValue([
      { id: 1, name: 'business-group', display_name: 'English group' },
      { id: 2, name: 'Legacy group' },
    ])
    const wrapper = mountUsageView()
    await flushPromises()
    // options collects option objects exposed by every mounted filter option list stub.
    const options = () =>
      wrapper
        .findAllComponents({ name: 'FilterOptions' })
        .flatMap((item) => item.props('options') || [])
    expect(options()).toContainEqual(expect.objectContaining({ value: 1, label: 'English group' }))
    expect(options()).toContainEqual(expect.objectContaining({ value: 2, label: 'Legacy group' }))
    getAvailable.mockResolvedValue([{ id: 1, name: 'business-group', display_name: '中文分组' }])
    window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'zh-Hans' }))
    await flushPromises()
    expect(options()).toContainEqual(expect.objectContaining({ value: 1, label: '中文分组' }))
    wrapper.unmount()
  })

  // The public error-visibility setting is absent or false on first render. The test
  // protects loading ordinary usage without querying errors, displaying error
  // notifications, or hiding the usage table.
  it.each([undefined, false])(
    'skips error queries on locale refresh when visibility is %s',
    async (enabled) => {
      publicSettings.allow_user_view_error_requests = enabled
      listMyErrorRequests.mockRejectedValue({ status: 403 })
      const wrapper = mountUsageView()
      await flushPromises()
      query.mockClear()

      window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'zh-Hans' }))
      await flushPromises()

      expect(query).toHaveBeenCalledOnce()
      expect(listMyErrorRequests).not.toHaveBeenCalled()
      expect(showError).not.toHaveBeenCalled()
      expect(wrapper.findComponent(UsageTableStub).exists()).toBe(true)
    },
  )

  // The error loader is invoked directly while visibility is disabled. The test protects
  // returning before any API request, loading state change, or error notification is
  // produced.
  it('guards the error loader when error visibility is disabled', async () => {
    publicSettings.allow_user_view_error_requests = false
    const wrapper = mountUsageView()
    await flushPromises()

    await (wrapper.vm as any).loadErrors()

    expect(listMyErrorRequests).not.toHaveBeenCalled()
    expect((wrapper.vm as any).errorLoading).toBe(false)
    expect(showError).not.toHaveBeenCalled()
  })

  // Error visibility is enabled but the error tab remains unopened. The test protects
  // deferring its API request until the user selects the error view.
  it('defers enabled error queries until the errors tab is opened', async () => {
    publicSettings.allow_user_view_error_requests = true
    const wrapper = mountUsageView()
    await flushPromises()

    window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'zh-Hans' }))
    await flushPromises()
    expect(listMyErrorRequests).not.toHaveBeenCalled()

    await wrapper
      .findAll('button')
      .find((button) => button.text() === 'usage.tabs.errors')!
      .trigger('click')
    await flushPromises()
    expect(listMyErrorRequests).toHaveBeenCalledOnce()
  })

  // Locale changes occur with errors visible and then with their tab inactive. The test
  // protects immediate visible refresh and invalidating inactive records for retrieval when
  // reopened.
  it('refreshes visible errors and invalidates inactive error rows on locale changes', async () => {
    publicSettings.allow_user_view_error_requests = true
    listMyErrorRequests.mockResolvedValue({ items: [{ id: 1 }], total: 1, pages: 1 })
    const wrapper = mountUsageView()
    await flushPromises()
    await wrapper
      .findAll('button')
      .find((button) => button.text() === 'usage.tabs.errors')!
      .trigger('click')
    await flushPromises()
    listMyErrorRequests.mockClear()

    window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'en' }))
    await flushPromises()
    expect(listMyErrorRequests).toHaveBeenCalledOnce()

    await wrapper
      .findAll('button')
      .find((button) => button.text() === 'usage.tabs.usage')!
      .trigger('click')
    listMyErrorRequests.mockClear()
    window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'zh-Hans' }))
    await flushPromises()
    expect(listMyErrorRequests).not.toHaveBeenCalled()

    await wrapper
      .findAll('button')
      .find((button) => button.text() === 'usage.tabs.errors')!
      .trigger('click')
    await flushPromises()
    expect(listMyErrorRequests).toHaveBeenCalledOnce()
    expect(showError).not.toHaveBeenCalled()
  })

  // Main filter lists start with unselected null values in the UI. The test protects their
  // leading all-option and omitting those predicates from the normalized usage query.
  it('主筛选项初始值为 null，首项是“全部”，请求参数不带未选条件', async () => {
    const wrapper = mountUsageView()
    await flushPromises()

    const labels = [
      'usage.allApiKeys',
      'admin.usage.allModels',
      'admin.usage.allGroups',
      'admin.usage.allTypes',
    ]
    for (const label of labels) {
      const filterOptions = wrapper
        .findAllComponents({ name: 'FilterOptions' })
        .find((item) => item.props('options')?.[0]?.label === (messages[label] ?? label))
      expect(filterOptions?.props('modelValue')).toBeNull()
    }
    const params = query.mock.calls[0][0]
    for (const key of ['api_key_id', 'group_id', 'model', 'request_type']) {
      expect(params[key]).toBeUndefined()
    }
  })

  // A team owner loads team keys and aggregate member usage. The test protects owner
  // requests, member column presentation, compact attribution, and disabling administrator
  // navigation for user rows.
  it('loads team keys and aggregated member charts for a team owner', async () => {
    getCurrentTeam.mockResolvedValue({
      team: { id: 7, name: 'Demo team' },
      membership: { user_id: 42, role: 'owner' },
      owner: { user_id: 42, role: 'owner' },
    })
    getTeamKeys.mockResolvedValue([{ id: 9, name: 'Team key' }])
    getTeamMembers.mockResolvedValue([
      { user_id: 42, username: 'Owner', email: 'owner@example.com', role: 'owner' },
      { user_id: 43, username: 'Member', email: 'member@example.com', role: 'member' },
    ])
    getTeamMemberUsage.mockResolvedValue([
      {
        actor_user_id: 42,
        display_name: 'Owner',
        status: 'active',
        summary: {
          actual_cost: 1.2,
          request_count: 1,
          input_tokens: 10,
          output_tokens: 5,
          daily: [],
        },
      },
      {
        actor_user_id: 43,
        display_name: 'Former member',
        status: 'left',
        summary: {
          actual_cost: 0.8,
          request_count: 1,
          input_tokens: 10,
          output_tokens: 5,
          daily: [],
        },
      },
    ])

    const wrapper = mountUsageView()
    await flushPromises()

    expect(getTeamKeys).toHaveBeenCalledOnce()
    expect(getTeamMembers).toHaveBeenCalledOnce()
    expect(getTeamMemberUsage).toHaveBeenCalledOnce()
    expect(getTeamMemberUsage).toHaveBeenCalledWith(
      expect.objectContaining({
        from: expect.any(String),
        to: expect.any(String),
      }),
    )
    const usageTable = wrapper.findComponent(UsageTableStub)
    const columns = usageTable.props('columns') as Array<{
      key: string // table column identifier
      class?: string // table column layout classes
    }>
    expect(columns.map((column) => column.key)).toContain('user')
    expect(columns.map((column) => column.key)).toContain('tps')
    expect(columns.find((column) => column.key === 'user')?.class).toContain('w-36')
    expect(usageTable.props('userClickable')).toBe(false)
    expect(usageTable.props('compactUserColumn')).toBe(true)
  })

  // The user usage table mounts with default column preferences. The test protects showing
  // reasoning effort while keeping user-agent details hidden until the user enables them.
  it('shows reasoning effort column by default while hiding user agent', async () => {
    const wrapper = mountUsageView()
    await flushPromises()

    const usageTable = wrapper.findComponent(UsageTableStub)
    const columns = usageTable.props('columns') as Array<{
      key: string // table column identifier
    }>
    expect(columns.map((col) => col.key)).toContain('reasoning_effort')
    expect(columns.map((col) => col.key)).not.toContain('user_agent')
  })

  // Old user preferences precede TPS and then explicitly hide it. The test protects default
  // placement after latency, its unsortable status, and persistence after the page
  // remounts.
  it('TPS 默认放在延迟后，旧偏好可见且隐藏后重新挂载仍隐藏', async () => {
    localStorage.setItem('user-usage-hidden-columns', JSON.stringify(['ip_address']))
    const wrapper = mountUsageView()
    await flushPromises()
    const columns = wrapper.findComponent(UsageTableStub).props('columns') as Array<{
      key: string // table column identifier
      sortable?: boolean // server sorting availability flag
    }>
    expect(columns.findIndex((column) => column.key === 'tps')).toBe(
      columns.findIndex((column) => column.key === 'latency') + 1,
    )
    expect(columns.find((column) => column.key === 'tps')?.sortable).toBe(false)
    await wrapper.get('button[title="Columns"]').trigger('click')
    await wrapper
      .findAll('button')
      .find((button) => button.text() === 'TPS')!
      .trigger('click')
    expect(JSON.parse(localStorage.getItem('user-usage-hidden-columns')!)).toEqual([
      'ip_address',
      'tps',
    ])
    wrapper.unmount()
    const restored = mountUsageView()
    await flushPromises()
    expect(
      restored
        .findComponent(UsageTableStub)
        .props('columns')
        .map(
          (column: {
            key: string // table column identifier
          }) => column.key,
        ),
    ).not.toContain('tps')
  })

  it.each([
    { userID: 233, expectedRate: 0.14 },
    { userID: 234, expectedRate: 0.2 },
  ])(
    'exports csv with current filters and the displayed rate for user $userID',
    async ({ userID, expectedRate }) => {
      authState.user = { id: userID }
      query.mockResolvedValue({
        items: [{ ...usageLog, user_id: 233, group_id: 8, rate_multiplier: 0.2 }],
        total: 1,
        pages: 1,
      })
      const wrapper = mountUsageView()
      await flushPromises()

      let exportedBlob: Blob | null = null
      let csvContent = ''
      const OriginalBlob = globalThis.Blob
      vi.stubGlobal(
        'Blob',
        vi.fn(function (parts: BlobPart[], options?: BlobPropertyBag) {
          csvContent = parts.map((part) => String(part)).join('')
          return new OriginalBlob(parts, options)
        }),
      )
      const originalCreateObjectURL = window.URL.createObjectURL
      const originalRevokeObjectURL = window.URL.revokeObjectURL
      window.URL.createObjectURL = vi.fn((blob: Blob | MediaSource) => {
        exportedBlob = blob as Blob
        return 'blob:usage-export'
      }) as typeof window.URL.createObjectURL
      window.URL.revokeObjectURL = vi.fn(() => {}) as typeof window.URL.revokeObjectURL
      const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})

      await (wrapper.vm as any).exportToCSV()

      expect(exportedBlob).not.toBeNull()
      expect(query).toHaveBeenCalledWith(
        expect.objectContaining({
          page_size: 100,
          sort_by: 'created_at',
          sort_order: 'desc',
        }),
      )
      expect(clickSpy).toHaveBeenCalled()
      expect(showSuccess).toHaveBeenCalled()
      expect(csvContent.startsWith('\uFEFF')).toBe(true)
      expect(csvContent.slice(1)).toBe(
        [
          'Time,API Key,Model,Reasoning Effort,Inbound Endpoint,IP Address,Type,Billing mode,Input Tokens,Output Tokens,Cache Read Tokens,Cache Creation Tokens,Rate Multiplier,Billed Cost (Credits),Original Cost (USD),TTFT (ms),TTFT mode,Duration (ms),TPS (tok/s)',
          `2026-03-08T00:00:00Z,demo-key,gpt-5.4,"'-",,203.0.113.10,Sync,Token,4057,101,278272,4,${expectedRate},0.09288300,0.09288300,12,First output,345,303.3`,
        ].join('\n'),
      )
      expect(csvContent).toContain('IP Address')
      expect(csvContent).toContain('203.0.113.10')
      expect(csvContent).toContain('Billed Cost')
      expect(csvContent).toContain('Original Cost')
      expect(csvContent).not.toContain('Upstream Endpoint')
      expect(csvContent).not.toContain('provider_cost')
      expect(csvContent).not.toContain('provider_rate_multiplier')

      window.URL.createObjectURL = originalCreateObjectURL
      window.URL.revokeObjectURL = originalRevokeObjectURL
      vi.unstubAllGlobals()
      clickSpy.mockRestore()
    },
  )

  // The toolbar exports two full and partial result pages with the same selected filters.
  // A recorded TPS value has one decimal place, and a missing observation keeps its cell empty.
  it('downloads filtered CSV pages and leaves missing throughput empty', async () => {
    query.mockResolvedValue({ items: [usageLog], total: 101, pages: 2 })
    const wrapper = mountUsageView()
    await flushPromises()

    const keyFilter = wrapper
      .findAllComponents({ name: 'FilterOptions' })
      .find((option) =>
        option.props('options')?.some((entry: { label: string }) => entry.label === 'demo-key'),
      )
    expect(keyFilter).toBeDefined()
    keyFilter!.vm.$emit('update:modelValue', 1)
    await flushPromises()
    const filters = query.mock.lastCall?.[0]

    const firstPage = Array.from({ length: 100 }, (_, index) => ({ ...usageLog, id: index + 1 }))
    const lastLog = { ...usageLog, id: 101, model: 'final-row', tps: null, ttft_ms: null }
    query.mockClear()
    query
      .mockResolvedValueOnce({ items: firstPage, total: 101, pages: 2 })
      .mockResolvedValueOnce({ items: [lastLog], total: 101, pages: 2 })

    const originalCreateObjectURL = window.URL.createObjectURL
    const originalRevokeObjectURL = window.URL.revokeObjectURL
    const createObjectURL = vi.fn<(blob: Blob) => string>().mockReturnValue('blob:usage-export')
    const revokeObjectURL = vi.fn()
    window.URL.createObjectURL = createObjectURL as typeof window.URL.createObjectURL
    window.URL.revokeObjectURL = revokeObjectURL
    const clickSpy = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {})
    try {
      await wrapper.get('[data-testid="user-usage-export-btn"]').trigger('click')
      await flushPromises()

      expect(query.mock.calls).toEqual([
        [expect.objectContaining({ ...filters, api_key_id: 1, page: 1, page_size: 100 })],
        [expect.objectContaining({ ...filters, api_key_id: 1, page: 2, page_size: 100 })],
      ])
      expect(createObjectURL).toHaveBeenCalledOnce()
      expect(clickSpy).toHaveBeenCalledOnce()
      expect(revokeObjectURL).toHaveBeenCalledWith('blob:usage-export')
      expect(wrapper.getComponent(UsageExportDialogStub).props('show')).toBe(false)

      const [blob] = createObjectURL.mock.calls[0]
      const csv = await new Promise<string>((resolve, reject) => {
        const reader = new FileReader()
        reader.onload = () => resolve(String(reader.result))
        reader.onerror = () => reject(reader.error)
        reader.readAsText(blob)
      })
      const lines = csv.split('\n')
      expect(lines).toHaveLength(102)
      expect(lines[0].split(',').at(-1)).toBe('TPS (tok/s)')
      expect(lines[1].split(',').at(-1)).toBe('303.3')
      expect(lines.at(-1)).toContain(',final-row,')
      expect(lines.at(-1)?.split(',').at(-1)).toBe('')
    } finally {
      window.URL.createObjectURL = originalCreateObjectURL
      window.URL.revokeObjectURL = originalRevokeObjectURL
      clickSpy.mockRestore()
    }
  })

  // Mounting the user Usage view with pending and running background exports populates the
  // active count on the toolbar button. Direct CSV download remains available while those
  // background tasks are still running.
  it('displays active background export count on the toolbar button without disabling it', async () => {
    listExportTasks.mockResolvedValueOnce({
      items: [
        { id: 21, status: 'running' },
        { id: 20, status: 'pending' },
      ],
      total: 2,
      page: 1,
      page_size: 10,
      pages: 1,
    })

    const wrapper = mountUsageView()
    await flushPromises()

    const exportBtn = wrapper.get('[data-testid="user-usage-export-btn"]')
    expect(exportBtn.attributes('disabled')).toBeUndefined()
    expect(exportBtn.text()).toBe('Export (2)')

    const dialog = wrapper.findComponent(UsageExportDialogStub)
    dialog.vm.$emit('tasksChanged', 0)
    await flushPromises()
    expect(exportBtn.text()).toBe('Export')
  })

  // Regular users must never see upstream protocol routes, dialects, or conversion
  // loss diagnostics on /usage. User UsageView must pass showProtocolConversion=false
  // and showUpstreamEndpoint=false to the shared UsageTable component.
  it('explicitly disables protocol conversion and upstream endpoint display on user UsageTable', async () => {
    const wrapper = mountUsageView()
    await flushPromises()

    const table = wrapper.findComponent(UsageTableStub)
    expect(table.exists()).toBe(true)
    expect(table.props('showProtocolConversion')).toBe(false)
    expect(table.props('showUpstreamEndpoint')).toBe(false)
  })

  // Mounting the usage view starts getCurrentTeam immediately alongside personal key and
  // group requests instead of waiting for personal lookups to finish first, then chains
  // team keys and owner members once team identity resolves.
  it('starts team identity discovery in parallel with personal filter requests', async () => {
    let resolvePersonalKeys!: (value: { items: Array<{ id: number; name: string }> }) => void
    let resolveCurrentTeam!: (value: {
      team: { id: number; name: string }
      membership: { user_id: number; role: string }
    }) => void
    list.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolvePersonalKeys = resolve
        }),
    )
    getCurrentTeam.mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          resolveCurrentTeam = resolve
        }),
    )
    getTeamKeys.mockResolvedValueOnce([{ id: 12, name: 'team-key' }])
    getTeamMembers.mockResolvedValueOnce([{ user_id: 1, username: 'Owner', role: 'owner' }])

    mountUsageView()

    expect(list).toHaveBeenCalledWith(1, 100, { scope: 'personal' })
    expect(getAvailable).toHaveBeenCalledWith('personal', undefined, false)
    expect(getCurrentTeam).toHaveBeenCalledOnce()
    expect(getTeamKeys).not.toHaveBeenCalled()
    expect(getTeamMembers).not.toHaveBeenCalled()

    resolveCurrentTeam({
      team: { id: 3, name: 'Core' },
      membership: { user_id: 1, role: 'owner' },
    })
    await flushPromises()

    expect(getTeamKeys).toHaveBeenCalledOnce()
    expect(getTeamMembers).toHaveBeenCalledOnce()

    resolvePersonalKeys({ items: [{ id: 1, name: 'personal-key' }] })
    await flushPromises()
    expect(getTeamMemberUsage).toHaveBeenCalledOnce()
  })

  // When a team owner is demoted to member or leaves the team (including flat status: 404
  // errors from client.ts), UsageView clears owner charts, removes the member column, and
  // invalidates in-flight memberUsage calls immediately even if teamAPI.keys subsequently fails.
  it('clears owner charts and member columns immediately on demotion or flat 404 even when teamAPI.keys fails', async () => {
    const consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      getCurrentTeam.mockResolvedValueOnce({
        team: { id: 7, name: 'Core' },
        membership: { user_id: 1, role: 'owner' },
        owner: { user_id: 1, role: 'owner' },
      })
      getTeamKeys.mockResolvedValueOnce([{ id: 12, name: 'team-key' }])
      getTeamMembers.mockResolvedValueOnce([{ user_id: 1, username: 'Owner', role: 'owner' }])
      getTeamMemberUsage.mockResolvedValueOnce([
        {
          actor_user_id: 1,
          display_name: 'Owner',
          status: 'active',
          summary: {
            actual_cost: 2,
            request_count: 3,
            input_tokens: 10,
            output_tokens: 5,
            daily: [],
          },
        },
      ])

      const wrapper = mountUsageView()
      await flushPromises()
      expect(wrapper.find('[data-tour="team-member-usage-charts"]').exists()).toBe(true)
      expect(
        (wrapper.findComponent(UsageTableStub).props('columns') as Array<{ key: string }>).map(
          (col) => col.key,
        ),
      ).toContain('user')

      let resolveStaleMemberUsage!: (rows: unknown[]) => void
      getTeamMemberUsage.mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            resolveStaleMemberUsage = resolve
          }),
      )
      ;(wrapper.vm as any).refreshData()

      getCurrentTeam.mockResolvedValueOnce({
        team: { id: 7, name: 'Core' },
        membership: { user_id: 1, role: 'member' },
        owner: { user_id: 2, role: 'owner' },
      })
      getTeamKeys.mockRejectedValueOnce({ status: 500, message: 'team keys failed' })

      window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'en' }))
      await flushPromises()

      resolveStaleMemberUsage([
        {
          actor_user_id: 1,
          display_name: 'Stale Owner',
          status: 'active',
          summary: {
            actual_cost: 9,
            request_count: 9,
            input_tokens: 9,
            output_tokens: 9,
            daily: [],
          },
        },
      ])
      await flushPromises()

      expect(wrapper.find('[data-tour="team-member-usage-charts"]').exists()).toBe(false)
      expect(
        (wrapper.findComponent(UsageTableStub).props('columns') as Array<{ key: string }>).map(
          (col) => col.key,
        ),
      ).not.toContain('user')
      expect((wrapper.vm as any).teamMemberSeries).toEqual([])

      getCurrentTeam.mockRejectedValueOnce({ status: 404, message: 'Not Found' })
      list.mockResolvedValueOnce({ items: [{ id: 55, name: 'flat-404-personal-key' }] })
      window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'zh-Hans' }))
      await flushPromises()

      const keyOptions = wrapper
        .findAllComponents({ name: 'FilterOptions' })
        .flatMap((item) => item.props('options') || [])
      expect(keyOptions).toContainEqual(
        expect.objectContaining({ value: 55, label: 'flat-404-personal-key' }),
      )
    } finally {
      consoleErrorSpy.mockRestore()
    }
  })

  // Concurrent teamAPI.keys and teamAPI.members rejections prioritize unexpected server
  // errors (such as 500) over TEAM_MEMBERSHIP_REQUIRED regardless of which promise settles first.
  it.each(['members-first', 'keys-first'] as const)(
    'prioritizes 500 errors over TEAM_MEMBERSHIP_REQUIRED when %s rejects first',
    async (order) => {
      const consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
      try {
        const wrapper = mountUsageView()
        await flushPromises()
        consoleErrorSpy.mockClear()

        getCurrentTeam.mockResolvedValueOnce({
          team: { id: 7, name: 'Core' },
          membership: { user_id: 1, role: 'owner' },
          owner: { user_id: 1, role: 'owner' },
        })
        list.mockResolvedValueOnce({ items: [{ id: 88, name: 'should-not-publish' }] })

        let rejectKeys!: (reason: unknown) => void
        let rejectMembers!: (reason: unknown) => void
        getTeamKeys.mockImplementationOnce(
          () =>
            new Promise((_, reject) => {
              rejectKeys = reject
            }),
        )
        getTeamMembers.mockImplementationOnce(
          () =>
            new Promise((_, reject) => {
              rejectMembers = reject
            }),
        )

        window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'en' }))
        await flushPromises()

        const serverError = { status: 500, message: 'Internal Server Error' }
        const membershipMissing = { status: 403, reason: 'TEAM_MEMBERSHIP_REQUIRED' }
        if (order === 'members-first') {
          rejectMembers(membershipMissing)
          await Promise.resolve()
          rejectKeys(serverError)
        } else {
          rejectKeys(membershipMissing)
          await Promise.resolve()
          rejectMembers(serverError)
        }
        await flushPromises()

        expect(consoleErrorSpy).toHaveBeenCalledWith(
          'Failed to load usage filter options:',
          serverError,
        )
        const keyOptions = wrapper
          .findAllComponents({ name: 'FilterOptions' })
          .flatMap((item) => item.props('options') || [])
        expect(keyOptions).not.toContainEqual(
          expect.objectContaining({ value: 88, label: 'should-not-publish' }),
        )
        wrapper.unmount()
      } finally {
        consoleErrorSpy.mockRestore()
      }
    },
  )

  // When an existing team owner refreshes options and members() rejects with
  // TEAM_MEMBERSHIP_REQUIRED while keys() rejects with 500, owner columns, member series,
  // and in-flight memberUsage calls are invalidated immediately before reporting the 500 error.
  it.each(['members-first', 'keys-first'] as const)(
    'clears stale owner charts on mixed 500 and TEAM_MEMBERSHIP_REQUIRED (%s) and on team or user switches',
    async (order) => {
      const consoleErrorSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
      try {
        getCurrentTeam.mockResolvedValueOnce({
          team: { id: 7, name: 'Team A' },
          membership: { user_id: 1, role: 'owner' },
          owner: { user_id: 1, role: 'owner' },
        })
        getTeamKeys.mockResolvedValueOnce([{ id: 12, name: 'team-a-key' }])
        getTeamMembers.mockResolvedValueOnce([{ user_id: 1, username: 'Owner A', role: 'owner' }])
        getTeamMemberUsage.mockResolvedValueOnce([
          {
            actor_user_id: 1,
            display_name: 'Owner A',
            status: 'active',
            summary: {
              actual_cost: 4,
              request_count: 2,
              input_tokens: 10,
              output_tokens: 5,
              daily: [],
            },
          },
        ])

        const wrapper = mountUsageView()
        await flushPromises()
        expect((wrapper.vm as any).teamMemberSeries).toHaveLength(1)
        expect(
          (wrapper.findComponent(UsageTableStub).props('columns') as Array<{ key: string }>).map(
            (col) => col.key,
          ),
        ).toContain('user')

        let resolveStaleTeamAUsage!: (rows: unknown[]) => void
        getTeamMemberUsage.mockImplementationOnce(
          () =>
            new Promise((resolve) => {
              resolveStaleTeamAUsage = resolve
            }),
        )
        ;(wrapper.vm as any).refreshData()

        getCurrentTeam.mockResolvedValueOnce({
          team: { id: 7, name: 'Team A' },
          membership: { user_id: 1, role: 'owner' },
          owner: { user_id: 1, role: 'owner' },
        })
        let rejectKeys!: (reason: unknown) => void
        let rejectMembers!: (reason: unknown) => void
        getTeamKeys.mockImplementationOnce(
          () =>
            new Promise((_, reject) => {
              rejectKeys = reject
            }),
        )
        getTeamMembers.mockImplementationOnce(
          () =>
            new Promise((_, reject) => {
              rejectMembers = reject
            }),
        )

        consoleErrorSpy.mockClear()
        window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'en' }))
        await flushPromises()

        const serverError = { status: 500, message: 'Keys Server Error' }
        const membershipMissing = { status: 403, reason: 'TEAM_MEMBERSHIP_REQUIRED' }
        if (order === 'members-first') {
          rejectMembers(membershipMissing)
          await flushPromises()

          // Owner charts and columns must already be hidden while keys() is still pending,
          // and a late memberUsage response arriving before keys() settles cannot backfill.
          expect(wrapper.find('[data-tour="team-member-usage-charts"]').exists()).toBe(false)
          expect(
            (wrapper.findComponent(UsageTableStub).props('columns') as Array<{ key: string }>).map(
              (col) => col.key,
            ),
          ).not.toContain('user')
          expect((wrapper.vm as any).teamMemberSeries).toEqual([])

          resolveStaleTeamAUsage([
            {
              actor_user_id: 1,
              display_name: 'Late Team A Owner Before Keys 500',
              status: 'active',
              summary: {
                actual_cost: 9,
                request_count: 9,
                input_tokens: 9,
                output_tokens: 9,
                daily: [],
              },
            },
          ])
          await flushPromises()
          expect((wrapper.vm as any).teamMemberSeries).toEqual([])

          rejectKeys(serverError)
        } else {
          rejectKeys(membershipMissing)
          await flushPromises()

          expect(wrapper.find('[data-tour="team-member-usage-charts"]').exists()).toBe(false)
          expect(
            (wrapper.findComponent(UsageTableStub).props('columns') as Array<{ key: string }>).map(
              (col) => col.key,
            ),
          ).not.toContain('user')
          expect((wrapper.vm as any).teamMemberSeries).toEqual([])

          rejectMembers(serverError)
        }
        await flushPromises()

        expect(consoleErrorSpy).toHaveBeenCalledWith(
          'Failed to load usage filter options:',
          serverError,
        )
        expect(wrapper.find('[data-tour="team-member-usage-charts"]').exists()).toBe(false)
        expect(
          (wrapper.findComponent(UsageTableStub).props('columns') as Array<{ key: string }>).map(
            (col) => col.key,
          ),
        ).not.toContain('user')
        expect((wrapper.vm as any).teamMemberSeries).toEqual([])

        resolveStaleTeamAUsage([
          {
            actor_user_id: 1,
            display_name: 'Late Team A Owner',
            status: 'active',
            summary: {
              actual_cost: 9,
              request_count: 9,
              input_tokens: 9,
              output_tokens: 9,
              daily: [],
            },
          },
        ])
        await flushPromises()
        expect((wrapper.vm as any).teamMemberSeries).toEqual([])

        // Restore Team A owner state, then switch to Team B owner with a stale Team A
        // memberUsage request in flight and Team B keys failing with 500.
        getCurrentTeam.mockResolvedValueOnce({
          team: { id: 7, name: 'Team A' },
          membership: { user_id: 1, role: 'owner' },
          owner: { user_id: 1, role: 'owner' },
        })
        getTeamKeys.mockResolvedValueOnce([{ id: 12, name: 'team-a-key' }])
        getTeamMembers.mockResolvedValueOnce([{ user_id: 1, username: 'Owner A', role: 'owner' }])
        getTeamMemberUsage.mockResolvedValueOnce([
          {
            actor_user_id: 1,
            display_name: 'Owner A',
            status: 'active',
            summary: {
              actual_cost: 3,
              request_count: 1,
              input_tokens: 10,
              output_tokens: 5,
              daily: [],
            },
          },
        ])
        window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'zh-Hans' }))
        await flushPromises()
        expect((wrapper.vm as any).teamMemberSeries).toHaveLength(1)

        let resolveLateTeamAForTeamB!: (rows: unknown[]) => void
        getTeamMemberUsage.mockImplementationOnce(
          () =>
            new Promise((resolve) => {
              resolveLateTeamAForTeamB = resolve
            }),
        )
        ;(wrapper.vm as any).refreshData()

        getCurrentTeam.mockResolvedValueOnce({
          team: { id: 8, name: 'Team B' },
          membership: { user_id: 2, role: 'owner' },
          owner: { user_id: 2, role: 'owner' },
        })
        getTeamKeys.mockRejectedValueOnce(serverError)
        getTeamMembers.mockResolvedValueOnce([{ user_id: 2, username: 'Owner B', role: 'owner' }])

        window.dispatchEvent(new CustomEvent('locale-changed', { detail: 'en' }))
        await flushPromises()

        expect((wrapper.vm as any).teamMemberSeries).toEqual([])
        expect((wrapper.vm as any).teamMembers).toEqual([])

        resolveLateTeamAForTeamB([
          {
            actor_user_id: 1,
            display_name: 'Team A Ghost',
            status: 'active',
            summary: {
              actual_cost: 9,
              request_count: 9,
              input_tokens: 9,
              output_tokens: 9,
              daily: [],
            },
          },
        ])
        await flushPromises()
        expect((wrapper.vm as any).teamMemberSeries).toEqual([])
        wrapper.unmount()
      } finally {
        consoleErrorSpy.mockRestore()
      }
    },
  )
})

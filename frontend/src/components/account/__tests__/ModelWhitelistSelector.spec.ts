import { describe, expect, it, vi, beforeEach } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import ModelWhitelistSelector from '../ModelWhitelistSelector.vue'

const {
  getOpenAIOAuthImportDefaults,
  syncUpstreamModels,
  syncUpstreamModelsPreview,
  showError,
  showInfo,
  showSuccess,
  copyToClipboard
} = vi.hoisted(() => ({
  getOpenAIOAuthImportDefaults: vi.fn(),
  syncUpstreamModels: vi.fn(),
  syncUpstreamModelsPreview: vi.fn(),
  showError: vi.fn(),
  showInfo: vi.fn(),
  showSuccess: vi.fn(),
  copyToClipboard: vi.fn().mockResolvedValue(true)
}))

vi.mock('@/api/admin/settings', () => ({ getOpenAIOAuthImportDefaults }))

vi.mock('@/api/admin/accounts', () => ({
  accountsAPI: {
    syncUpstreamModels,
    syncUpstreamModelsPreview
  }
}))

vi.mock('@/stores/app', () => ({
  useAppStore: () => ({
    showError,
    showInfo,
    showSuccess
  })
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copyToClipboard })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, unknown>) => params ? `${key}:${JSON.stringify(params)}` : key
    })
  }
})

function mountSelector(props: Record<string, unknown> = {}) {
  return mount(ModelWhitelistSelector, {
    props: {
      modelValue: [],
      platform: 'openai',
      ...props
    },
    global: {
      stubs: {
        ModelIcon: true,
        Icon: true
      }
    }
  })
}

describe('ModelWhitelistSelector', () => {
  beforeEach(() => {
    getOpenAIOAuthImportDefaults.mockReset()
    syncUpstreamModels.mockReset()
    syncUpstreamModelsPreview.mockReset()
    showError.mockReset()
    showInfo.mockReset()
    showSuccess.mockReset()
    copyToClipboard.mockReset()
    copyToClipboard.mockResolvedValue(true)
  })

  it.each([
    { platform: 'openai', accountId: 7 },
    { platform: undefined, platforms: ['openai'] }
  ])('OpenAI 同步使用最新系统白名单完整替换已有模型：%j', async (props) => {
    getOpenAIOAuthImportDefaults
      .mockResolvedValueOnce({ credentials: { model_whitelist: ['gpt-6-sol', ' gpt-6-astra ', 'gpt-6-sol'] } })
      .mockResolvedValueOnce({ credentials: { model_whitelist: ['gpt-6-sol'] } })
    const wrapper = mountSelector({ ...props, modelValue: ['old-model', 'gpt-5.6'] })
    const button = wrapper.findAll('button').find(item => item.text().includes('admin.accounts.fillRelatedModels'))!

    await button.trigger('click')
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')?.[0]?.[0]).toEqual(['gpt-6-sol', 'gpt-6-astra'])
    expect(showSuccess).toHaveBeenCalledWith('admin.accounts.syncConfiguredModelsSuccess:{"count":2}')

    await button.trigger('click')
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')?.[1]?.[0]).toEqual(['gpt-6-sol'])
    expect(getOpenAIOAuthImportDefaults).toHaveBeenCalledTimes(2)
    expect(syncUpstreamModels).not.toHaveBeenCalled()
    expect(syncUpstreamModelsPreview).not.toHaveBeenCalled()
  })

  it('系统白名单显式为空时清空表单，不回退到内置模型', async () => {
    getOpenAIOAuthImportDefaults.mockResolvedValue({ credentials: { model_whitelist: [] } })
    const wrapper = mountSelector({ modelValue: ['gpt-6-sol'] })
    await wrapper.findAll('button').find(item => item.text().includes('admin.accounts.fillRelatedModels'))!.trigger('click')
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toEqual([[[]]])
  })

  it.each(['network', 'missing', 'invalid'])('读取失败或异常数据保留当前白名单并允许重试：%s', async (failure) => {
    if (failure === 'network') {
      getOpenAIOAuthImportDefaults.mockRejectedValue(new Error('offline'))
    } else {
      getOpenAIOAuthImportDefaults.mockResolvedValue({ credentials: failure === 'missing' ? {} : { model_whitelist: [null] } })
    }
    const wrapper = mountSelector({ modelValue: ['gpt-6-sol'] })
    const button = wrapper.findAll('button').find(item => item.text().includes('admin.accounts.fillRelatedModels'))!
    await button.trigger('click')
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    expect(showError).toHaveBeenCalledWith('admin.accounts.syncConfiguredModelsFailed')
    expect(button.attributes('disabled')).toBeUndefined()
  })

  it.each([
    { platform: 'anthropic' },
    { accountId: 8 },
    { modelValue: ['manually-added-model'] }
  ])('等待期间禁用重复同步，表单变化后丢弃旧响应：%j', async (nextProps) => {
    let resolve!: (value: unknown) => void
    getOpenAIOAuthImportDefaults.mockReturnValue(new Promise(done => { resolve = done }))
    const wrapper = mountSelector({ accountId: 7 })
    const button = wrapper.findAll('button').find(item => item.text().includes('admin.accounts.fillRelatedModels'))!
    await button.trigger('click')
    expect(button.attributes('disabled')).toBeDefined()
    await button.trigger('click')
    expect(getOpenAIOAuthImportDefaults).toHaveBeenCalledTimes(1)
    await wrapper.setProps(nextProps)
    resolve({ credentials: { model_whitelist: ['gpt-6-sol'] } })
    await flushPromises()
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
    expect(showSuccess).not.toHaveBeenCalled()
  })

  it('其它平台继续补齐原有候选模型', async () => {
    const wrapper = mountSelector({ platform: 'qoder', models: ['qoder-model'], modelValue: ['custom-model'] })
    await wrapper.findAll('button').find(item => item.text().includes('admin.accounts.fillRelatedModels'))!.trigger('click')
    expect(wrapper.emitted('update:modelValue')).toEqual([[['custom-model', 'qoder-model']]])
    expect(getOpenAIOAuthImportDefaults).not.toHaveBeenCalled()
  })

  it('复制模型 ID 时不会选中模型', async () => {
    const wrapper = mountSelector()
    await wrapper.get('div.cursor-pointer').trigger('click')

    const row = wrapper
      .findAll('[data-testid="model-option"]')
      .find(candidate => candidate.text().includes('gpt-5.6-sol'))
    expect(row).toBeTruthy()

    const copyButton = row!.get('[data-testid="copy-model-id"]')
    expect(copyButton.attributes('aria-label')).toBe('common.copy gpt-5.6-sol')
    await copyButton.trigger('click')
    await flushPromises()

    expect(copyToClipboard).toHaveBeenCalledWith('gpt-5.6-sol')
    expect(wrapper.emitted('update:modelValue')).toBeUndefined()
  })

  it('模型选择行为保持不变', async () => {
    const wrapper = mountSelector()
    await wrapper.get('div.cursor-pointer').trigger('click')

    const row = wrapper
      .findAll('[data-testid="model-option"]')
      .find(candidate => candidate.text().includes('gpt-5.6-sol'))
    expect(row).toBeTruthy()
    await row!.get('[data-testid="select-model"]').trigger('click')

    expect(wrapper.emitted('update:modelValue')).toEqual([[['gpt-5.6-sol']]])
    expect(copyToClipboard).not.toHaveBeenCalled()
  })

  it('创建账号时使用临时凭证同步上游模型', async () => {
    syncUpstreamModelsPreview.mockResolvedValue({ models: ['gpt-5.1', 'o3', 'gpt-5.1'] })
    const syncCredentials = {
      platform: 'openai',
      type: 'apikey',
      base_url: 'https://openai.example.com/v1',
      api_key: 'openai-key'
    }
    const wrapper = mountSelector({ syncCredentials })

    const button = wrapper.findAll('button').find((item) => item.text().includes('admin.accounts.syncUpstreamModels'))
    expect(button).toBeTruthy()
    await button!.trigger('click')

    expect(syncUpstreamModelsPreview).toHaveBeenCalledWith(syncCredentials)
    expect(syncUpstreamModels).not.toHaveBeenCalled()
    expect(wrapper.emitted('update:modelValue')?.[0]?.[0]).toEqual(['gpt-5.1', 'o3'])
    expect(showSuccess).toHaveBeenCalled()
  })

  it('编辑账号时仍使用账号 ID 同步上游模型', async () => {
    syncUpstreamModels.mockResolvedValue({ models: ['claude-sonnet-4-5'] })
    const wrapper = mountSelector({
      platform: 'anthropic',
      accountId: 7,
      syncCredentials: {
        platform: 'anthropic',
        type: 'apikey',
        api_key: 'should-not-use'
      }
    })

    const button = wrapper.findAll('button').find((item) => item.text().includes('admin.accounts.syncUpstreamModels'))
    expect(button).toBeTruthy()
    await button!.trigger('click')

    expect(syncUpstreamModels).toHaveBeenCalledWith(7)
    expect(syncUpstreamModelsPreview).not.toHaveBeenCalled()
    expect(wrapper.emitted('update:modelValue')?.[0]?.[0]).toEqual(['claude-sonnet-4-5'])
  })
})

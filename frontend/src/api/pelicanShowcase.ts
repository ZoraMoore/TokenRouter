import { apiClient } from './client'

/**
 * pelicanShowcase.ts reads gallery visibility and manages the settings that
 * govern publication. Reads and writes project the same fields so turning off
 * one cleanup option preserves the configured value for a later change.
 */

export interface PelicanVisibility {
  enabled: boolean
  api_enabled: boolean
}

export interface PelicanShowcaseSettings extends PelicanVisibility {
  max_items: number
  auto_cleanup: boolean
  retention_days: number
}

const settingsPath = '/admin/pelican-showcase/settings'

// showcaseSettings selects the same five fields on reads and writes so flags
// and numeric limits agree with the form.
function showcaseSettings(value: PelicanShowcaseSettings): PelicanShowcaseSettings {
  if (
    !value ||
    typeof value.enabled !== 'boolean' ||
    typeof value.api_enabled !== 'boolean' ||
    typeof value.auto_cleanup !== 'boolean' ||
    !Number.isInteger(value.max_items) ||
    value.max_items < 1 ||
    value.max_items > 100 ||
    !Number.isInteger(value.retention_days) ||
    value.retention_days < 1 ||
    value.retention_days > 90
  ) {
    throw new Error('用户展示设置格式有误')
  }
  const { enabled, api_enabled, auto_cleanup, max_items, retention_days } = value
  return { enabled, api_enabled, max_items, auto_cleanup, retention_days }
}

export async function getPelicanVisibility(signal: AbortSignal): Promise<PelicanVisibility> {
  const { data } = await apiClient.get<PelicanVisibility>('/pelican-tests/visibility', { signal })
  if (!data || typeof data.enabled !== 'boolean' || typeof data.api_enabled !== 'boolean')
    throw new Error('用户展示状态格式有误')
  return { enabled: data.enabled, api_enabled: data.api_enabled }
}

export async function getShowcaseSettings(signal: AbortSignal): Promise<PelicanShowcaseSettings> {
  const { data } = await apiClient.get<PelicanShowcaseSettings>(settingsPath, { signal })
  return showcaseSettings(data)
}

// updateShowcaseSettings submits all settings together. Disabling age-based
// cleanup retains the number of days for the next time an administrator enables
// it.
export async function updateShowcaseSettings(
  input: PelicanShowcaseSettings,
): Promise<PelicanShowcaseSettings> {
  const { data } = await apiClient.put<PelicanShowcaseSettings>(
    settingsPath,
    showcaseSettings(input),
  )
  return showcaseSettings(data)
}

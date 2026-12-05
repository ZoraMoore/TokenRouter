import { apiClient } from './client'

/**
 * pelicanShowcase.ts validates showcase visibility and administrator retention
 * settings at the HTTP boundary. Reads and writes use one settings shape,
 * retaining cleanup parameters when switches are disabled so subsequent edits
 * preserve the saved configuration.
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

// showcaseSettings validates the complete showcase settings object and returns
// only its five supported fields. Invalid booleans, noninteger limits, or
// out-of-range retention values throw before callers can publish or submit the
// settings.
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

// updateShowcaseSettings validates and submits the complete showcase
// configuration, then returns validated server settings. Disabling age-based
// cleanup retains the day count so enabling cleanup later can reuse the saved
// interval.
export async function updateShowcaseSettings(
  input: PelicanShowcaseSettings,
): Promise<PelicanShowcaseSettings> {
  const { data } = await apiClient.put<PelicanShowcaseSettings>(
    settingsPath,
    showcaseSettings(input),
  )
  return showcaseSettings(data)
}

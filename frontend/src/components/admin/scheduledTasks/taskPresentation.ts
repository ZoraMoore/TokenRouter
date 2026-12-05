import type { ScheduledTaskDraft, ScheduledTaskRunStatus } from '@/api/admin/scheduledTasks'
import { formatDateTime, formatDateTimeToMinute } from '@/utils/format'

/**
 * taskPresentation.ts prepares scheduled-task edit payloads and display labels
 * for task history. Group order preserves the administrator's model matching
 * order, and displayed timestamps use the server scheduling timezone with
 * browser handling for legacy Local values.
 */

export const ACTIVE_RUN_POLL_MS = 2500

export function isActiveRun(status: ScheduledTaskRunStatus | null | undefined): boolean {
  return status === 'queued' || status === 'running'
}

export function runBadge(status: ScheduledTaskRunStatus): string {
  if (status === 'finished') return 'badge-success'
  return isActiveRun(status) ? 'badge-primary' : 'badge-gray'
}

// taskDraft copies editable task fields into a submission payload and trims
// textual input. Only the selected scope retains its target identifiers, copied
// arrays preserve selection order, and Cron whitespace is normalized.
export function taskDraft(form: ScheduledTaskDraft): ScheduledTaskDraft {
  return {
    name: form.name.trim(),
    kind: form.kind,
    scope: form.scope,
    group_ids: form.scope === 'groups' ? [...(form.group_ids ?? [])] : [],
    provider_ids: form.scope === 'providers' ? [...(form.provider_ids ?? [])] : [],
    model: form.model.trim(),
    cron_expression: form.cron_expression.trim().replace(/\s+/g, ' '),
    enabled: form.enabled,
  }
}

// formatRunTime renders a run timestamp using the supplied server scheduling
// timezone. Invalid timezone names, including legacy Local values, fall back to
// browser-local minute formatting; errors other than RangeError propagate.
export function formatRunTime(value: string, timezone: string): string {
  try {
    return formatDateTime(value, {
      year: 'numeric',
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      hour12: false,
      timeZone: timezone || undefined,
    })
  } catch (error) {
    if (!(error instanceof RangeError)) throw error
    return formatDateTimeToMinute(value)
  }
}

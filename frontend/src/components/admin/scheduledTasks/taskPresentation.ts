import type { ScheduledTaskDraft, ScheduledTaskRunStatus } from '@/api/admin/scheduledTasks'
import { formatDateTime, formatDateTimeToMinute } from '@/utils/format'

/**
 * taskPresentation.ts translates maintenance plan fields and run statuses
 * into values used by the schedule editor and history dialog. The submitted
 * draft preserves the selected group order, and the time formatter uses the
 * scheduling zone supplied by the server.
 */

export const ACTIVE_RUN_POLL_MS = 2500

export function isActiveRun(status: ScheduledTaskRunStatus | null | undefined): boolean {
  return status === 'queued' || status === 'running'
}

export function runBadge(status: ScheduledTaskRunStatus): string {
  if (status === 'finished') return 'badge-success'
  return isActiveRun(status) ? 'badge-primary' : 'badge-gray'
}

// taskDraft submits editable plan fields. Group order determines which test
// model matches first and must follow the administrator's selection.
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

// formatRunTime uses the server scheduling zone for the time column. The legacy
// Local value delegates formatting to the browser zone.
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

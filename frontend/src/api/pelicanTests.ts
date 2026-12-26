import { apiClient } from './client'

/**
 * pelicanTests.ts defines the questions, plan kinds and result records used
 * by the Pelican gallery. Each sample carries the model and question that
 * produced it so an older answer can remain identifiable after its plan
 * changes.
 */

export const pelicanQuestionKinds = ['pelican', 'candy', 'custom_svg', 'custom_text'] as const
export type PelicanQuestionKind = (typeof pelicanQuestionKinds)[number]
// Scheduled plans also accept protocol probes. The question dialog offers only
// the four answer types declared above.
export const pelicanPlanKinds = [...pelicanQuestionKinds, 'state_probe'] as const
export type PelicanPlanKind = (typeof pelicanPlanKinds)[number]
export const pelicanEfforts = ['low', 'medium', 'high', 'xhigh'] as const
export type PelicanEffort = (typeof pelicanEfforts)[number]
export type PelicanReviewStatus = 'passed' | 'suspected'
export type PelicanStatus = 'pending_review' | PelicanReviewStatus | 'inconclusive'
export type PelicanRunState = 'idle' | 'queued' | 'running'

// PelicanResult records reasoning effort at submission time. Older samples may
// omit it, while default identifies an explicit choice to use the model
// setting.
export interface PelicanResult {
  id: number
  model_id: string
  question_kind: PelicanPlanKind
  question_name?: string
  reasoning_effort?: PelicanEffort | 'default' | 'none' | ''
  status: PelicanStatus
  tested_at: string
  latency_ms: number
  detail_code?: string
  schedule_action?: 'disabled' | 'already_disabled' | 'account_changed' | 'recheck_queued'
}

export interface PelicanResultDetail extends PelicanResult {
  prompt: string
  criteria: string[]
  answer: string
  raw_answer?: string
}

// PelicanCandyAnswer carries plain text for the list preview. Fetch the result
// detail to read the complete answer.
export interface PelicanCandyAnswer extends PelicanResult {
  question_kind: 'candy'
  answer_preview: string
}

export interface PelicanModel {
  model_id: string
  question_kind: PelicanPlanKind
  question_name?: string
  reasoning_effort?: PelicanEffort | ''
  // Each artwork retains its original model and question so changing a plan
  // leaves earlier answers under the question they answered.
  artworks?: PelicanResult[]
  answers?: PelicanCandyAnswer[]
  enabled: boolean
  run_state: PelicanRunState
  next_run_at?: string | null
  latest: PelicanResult | null
}

export function isPelicanArtwork(kind: PelicanPlanKind): boolean {
  return kind === 'pelican' || kind === 'custom_svg'
}

export function isCustomQuestion(kind: PelicanPlanKind): boolean {
  return kind === 'custom_svg' || kind === 'custom_text'
}

export interface PelicanGroup {
  group_id: number
  group_name: string
  models: PelicanModel[]
}

export async function listPelicanGroups(signal: AbortSignal): Promise<PelicanGroup[]> {
  const { data } = await apiClient.get<PelicanGroup[]>('/pelican-tests', { signal })
  return data
}

export async function getPelicanResult(
  id: number,
  signal: AbortSignal,
): Promise<PelicanResultDetail> {
  const { data } = await apiClient.get<PelicanResultDetail>(`/pelican-tests/results/${id}`, {
    signal,
  })
  return data
}

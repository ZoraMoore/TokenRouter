import { apiClient } from './client'

/**
 * pelicanTests.ts defines pelican question kinds and result records shared by
 * user and administrator views. Results retain their original question metadata
 * and reasoning effort, allowing historical artwork and candy answers to remain
 * interpretable after plan edits.
 */

export const pelicanQuestionKinds = ['pelican', 'candy', 'custom_svg', 'custom_text'] as const
export type PelicanQuestionKind = (typeof pelicanQuestionKinds)[number]
// Protocol probes can have their own schedules; the answer dialog uses only the
// four question types above.
export const pelicanPlanKinds = [...pelicanQuestionKinds, 'state_probe'] as const
export type PelicanPlanKind = (typeof pelicanPlanKinds)[number]
export const pelicanEfforts = ['low', 'medium', 'high', 'xhigh'] as const
export type PelicanEffort = (typeof pelicanEfforts)[number]
export type PelicanReviewStatus = 'passed' | 'suspected'
export type PelicanStatus = 'pending_review' | PelicanReviewStatus | 'inconclusive'
export type PelicanRunState = 'idle' | 'queued' | 'running'

// Summaries retain the reasoning effort used for the answer. Older samples may
// omit it; default means that request used model defaults.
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

// User lists include a plain-text candy answer preview, while the detail
// endpoint returns the complete answer.
export interface PelicanCandyAnswer extends PelicanResult {
  question_kind: 'candy'
  answer_preview: string
}

export interface PelicanModel {
  model_id: string
  question_kind: PelicanPlanKind
  question_name?: string
  reasoning_effort?: PelicanEffort | ''
  // Artwork retains the question type and model used when answering, so
  // changing a plan's question does not regroup old artwork incorrectly.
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

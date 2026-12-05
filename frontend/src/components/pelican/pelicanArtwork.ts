import {
  isPelicanArtwork,
  pelicanEfforts,
  type PelicanCandyAnswer,
  type PelicanGroup,
  type PelicanModel,
  type PelicanPlanKind,
  type PelicanResult,
  type PelicanResultDetail,
} from '@/api/pelicanTests'
import { overriddenQuestionName } from '@/i18n/pelicanQuestionNames'
import { extractPelicanMarkup } from './pelicanMarkup'

/**
 * pelicanArtwork.ts extracts artwork bodies and formats metadata for cards and
 * detail views. Historical records may hold standalone SVG, while current
 * records retain original source; question grouping uses recorded metadata so
 * later plan edits do not hide older artwork.
 */

export type PelicanArtworkBody = { html: string; image?: never } | { image: string; html?: never }

// pelicanArtworkBody returns previewable artwork for a drawing result, or null
// when it is unavailable. Current records use extracted original source; legacy
// records without raw answers may use a standalone SVG image instead.
export function pelicanArtworkBody(
  sample: Pick<PelicanResultDetail, 'question_kind' | 'status' | 'raw_answer'> & {
    answer?: string
  },
): PelicanArtworkBody | null {
  if (!isPelicanArtwork(sample.question_kind) || sample.status === 'inconclusive') return null
  if (sample.raw_answer) {
    const html = extractPelicanMarkup(sample.raw_answer)
    return html ? { html } : null
  }
  const image = pelicanImageSource(sample.answer || '')
  return image ? { image } : null
}

// pelicanImageSource extracts SVG from an answer and returns an encoded image
// URL. Missing closing markup or encoding failure returns an empty string,
// while SVG without a namespace receives the standard SVG namespace.
export function pelicanImageSource(answer: string): string {
  const start = answer.search(/<svg(?=[\s>])/i)
  const end = answer.lastIndexOf('</svg')
  if (start < 0 || end < start) return ''
  const closing = /^<\/svg\s*>/.exec(answer.slice(end))
  if (!closing) return ''
  let svg = answer.slice(start, end + closing[0].length)
  const opening = svg.slice(0, svg.indexOf('>') + 1)
  if (!/\sxmlns\s*=/.test(opening))
    svg = svg.replace(/^<svg/i, '<svg xmlns="http://www.w3.org/2000/svg"')
  try {
    return 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(svg)
  } catch {
    return ''
  }
}

const recordedEfforts = new Set<string>([...pelicanEfforts, 'default', 'none'])

export function effortLabel(effort: PelicanResult['reasoning_effort']): string {
  return 'pelicanTests.effort.' + (effort && recordedEfforts.has(effort) ? effort : 'unknown')
}

// durationLabel formats elapsed time for translated result labels. Durations
// below one hundred milliseconds keep their millisecond value; other durations
// display seconds rounded to one decimal place.
export function durationLabel(
  t: (key: string, params: Record<string, unknown>) => string,
  ms: number,
): string {
  if (ms < 100) return t('pelicanTests.durationMillis', { ms })
  return t('pelicanTests.durationSeconds', { seconds: (ms / 1000).toFixed(1) })
}

interface QuestionRow {
  group: PelicanGroup
  models: PelicanModel[]
  samples: (PelicanResult | PelicanCandyAnswer)[]
}

interface QuestionSection {
  key: string
  kind: PelicanPlanKind
  name?: string
  drawing: boolean
  rows: QuestionRow[]
}

// pelicanQuestionSections groups plans and answers by recorded question kind
// and name for gallery presentation. A plan contributes its current
// configuration, while historical drawings contribute their original question
// identity, preserving access after administrators edit the plan.
//
// Each group maintains a separate row within the shared question section. Candy
// answers and artwork enter those rows through their respective fields; omitted
// artwork collections may fall back to the latest usable result. Samples sort
// newest first, and drawing sections precede textual sections.
export function pelicanQuestionSections(groups: PelicanGroup[]): QuestionSection[] {
  const questions = new Map<string, QuestionSection>()
  for (const group of groups) {
    const groupRows = new Map<string, QuestionRow>()
    function rowFor(source: Pick<PelicanModel, 'question_kind' | 'question_name'>): QuestionRow {
      const kind = source.question_kind
      const name = overriddenQuestionName(source)
      const key = JSON.stringify([kind, name || ''])
      const existing = groupRows.get(key)
      if (existing) return existing
      let question = questions.get(key)
      if (!question) {
        question = { key, kind, name, drawing: isPelicanArtwork(kind), rows: [] }
        questions.set(key, question)
      }
      const row = { group, models: [], samples: [] }
      groupRows.set(key, row)
      question.rows.push(row)
      return row
    }
    for (const model of group.models) {
      const row = rowFor(model)
      row.models.push(model)
      if (model.question_kind === 'candy' && model.answers) {
        row.samples.push(...model.answers)
      }
      // When a list omits its artwork collection, use the latest previewable
      // drawing answer so older list responses still display artwork.
      const latest = model.latest
      const artworks =
        model.artworks ?? (latest && latest.status !== 'inconclusive' ? [latest] : [])
      for (const artwork of artworks) {
        if (isPelicanArtwork(artwork.question_kind)) rowFor(artwork).samples.push(artwork)
      }
    }
    for (const row of groupRows.values()) {
      row.samples.sort(newestSampleFirst)
    }
  }
  return Array.from(questions.values()).sort((a, b) => Number(b.drawing) - Number(a.drawing))
}

function newestSampleFirst(a: PelicanResult, b: PelicanResult): number {
  const millis = Date.parse(b.tested_at) - Date.parse(a.tested_at)
  if (millis) return millis
  // Date.parse retains only milliseconds, but database answers recorded within
  // the same millisecond can still differ by several microseconds.
  const fraction = (time: string) => Number(time.match(/\.\d+/)?.[0] || 0)
  return fraction(b.tested_at) - fraction(a.tested_at) || b.id - a.id
}

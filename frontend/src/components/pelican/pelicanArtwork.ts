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
 * pelicanArtwork.ts prepares recorded answers for gallery cards and detail
 * views. A schedule describes the current question, but a recorded drawing
 * belongs to the question and model that produced it. Grouping uses the saved
 * question title so editing a schedule cannot move older artwork under a
 * replacement prompt.
 *
 * Both views read the same answer source, including earlier records that
 * contain only an SVG. A manifest without a collection can still expose its
 * latest previewable answer. Sorting considers the fractional timestamp
 * beyond browser millisecond precision so near-simultaneous samples retain
 * their database order.
 */

export type PelicanArtworkBody = { html: string; image?: never } | { image: string; html?: never }

// pelicanArtworkBody supplies the same answer to cards and details. Older
// records can contain only a self-contained SVG.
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

// pelicanImageSource extracts SVG markup even when wrapped in HTML. The image
// element then uses the browser's image decoder to display it.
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

// durationLabel shows the original millisecond count below a tenth of a second
// and otherwise rounds seconds to one decimal place.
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

// pelicanQuestionSections groups current schedules by their present question.
// Artwork keeps its recorded title so earlier samples stay discoverable after a
// plan edit.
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
      // When the manifest omits the collection, use the latest drawing that the
      // preview can display.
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
  // Date.parse retains only milliseconds. Compare the remaining fraction to
  // order database samples recorded within the same millisecond.
  const fraction = (time: string) => Number(time.match(/\.\d+/)?.[0] || 0)
  return fraction(b.tested_at) - fraction(a.tested_at) || b.id - a.id
}

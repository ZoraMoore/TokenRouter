import type { PelicanPlanKind } from '@/api/pelicanTests'

/**
 * pelicanQuestionNames.ts resolves displayed Pelican question titles across
 * locales. Built-in names and older records without a saved title use the
 * active language, while an administrator's edited title or custom question
 * retains its original wording.
 */

export const pelicanBuiltinNames = {
  en: { pelican: 'Pelican SVG', candy: 'Candy puzzle' },
  'zh-Hans': { pelican: '鹈鹕 SVG', candy: '糖果题' },
}

// overriddenQuestionName preserves custom or renamed titles. A stored built-in
// title or an older blank title uses the current interface language.
export function overriddenQuestionName(question: {
  question_kind: PelicanPlanKind
  question_name?: string
}): string | undefined {
  const { question_kind: kind, question_name: name } = question
  if (kind === 'pelican' || kind === 'candy') {
    if (name === pelicanBuiltinNames['zh-Hans'][kind] || name === pelicanBuiltinNames.en[kind])
      return undefined
  }
  return name || undefined
}

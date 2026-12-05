import type { PelicanPlanKind } from '@/api/pelicanTests'

/**
 * pelicanQuestionNames.ts resolves saved pelican question names for the current
 * interface language. Built-in names and legacy empty values use translations,
 * while custom names and administrator-renamed questions retain their stored
 * text so user-authored labels remain intact.
 */

export const pelicanBuiltinNames = {
  en: { pelican: 'Pelican SVG', candy: 'Candy puzzle' },
  'zh-Hans': { pelican: '鹈鹕 SVG', candy: '糖果题' },
}

// overriddenQuestionName returns a stored name only when it differs from known
// built-in names. Built-in and legacy empty names remain available for UI
// translation, while custom and administrator-renamed questions retain their
// original text.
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

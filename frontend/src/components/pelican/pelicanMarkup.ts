// pelicanMarkup.ts extracts artwork from model answers that may contain drafts,
// explanations, and fenced source. The last supported artwork candidate wins,
// allowing a final drawing to supersede an earlier draft. Unfenced tag mentions
// inside prose are not sufficient to replace a standalone artwork candidate.
//
// Completeness is checked against the original source before a browser can
// repair truncated markup. Document closing tags and balanced SVG depth define
// the accepted boundary, while script, style, title, and textarea bodies are
// skipped because their text can resemble document tags without closing the
// surrounding artwork.

// artworkBlock selects the last artwork candidate from a model answer
// containing prose or fenced drafts. Supported code fences permit inline
// artwork tags, while unfenced prose requires a standalone tag, reducing
// accidental selection of explanatory mentions.
function artworkBlock(answer: string) {
  const fence = /^[ \t]*```([^\s`]*)[ \t]*\r?$/gm
  const artworkTag = /<(?:!doctype\s+html|html|svg|canvas)(?=[\s/>]|$)/i
  const standaloneTag = /^[ \t]*<(?:!doctype\s+html|html|svg|canvas)(?=[\s/>]|$)/im
  let last = ''
  let start = 0
  let language: string | null = null
  function consider(block: string) {
    // Explanations outside fences may mention <svg>; artwork starting on a new
    // line can replace an earlier draft.
    if (language && !/^(?:html|svg|xml)$/i.test(language)) return
    const tag = language === null ? standaloneTag : artworkTag
    if (tag.test(block)) last = block
  }
  for (const match of answer.matchAll(fence)) {
    if (language !== null && match[1]) continue
    consider(answer.slice(start, match.index))
    language = language === null ? match[1] : null
    start = match.index + match[0].length
  }
  if (start === 0) return answer
  consider(answer.slice(start))
  return last
}

// extractPelicanMarkup returns complete artwork markup from the last candidate,
// or an empty string when closing structure is missing. Scanning runs on
// original model text because browser parsing can repair truncated HTML and
// conceal an unfinished answer.
//
// Document closing tags determine the returned document range, while SVG depth
// must balance before standalone artwork can be accepted. Bodies of scripts,
// styles, titles, and textareas are skipped because their contents can contain
// tag-like strings that do not close the surrounding artwork.
export function extractPelicanMarkup(answer: string): string {
  const text = artworkBlock(answer)
  const tags =
    /<!--|<(\/)?(!doctype\s+html|[a-z][\w:-]*)(?=[\s/>])(?:[^"'><]|"[^"]*"|'[^']*')*>|<\/?[a-z][\w:-]*(?=[\s/>]|$)/gi
  let start = -1
  let doctype = -1
  let documentStart = -1
  let documentEnd = -1
  let markupEnd = 0
  let svgDepth = 0
  let hasSVG = false
  let tag: RegExpExecArray | null
  while ((tag = tags.exec(text))) {
    if (tag[0] === '<!--') {
      const end = text.indexOf('-->', tags.lastIndex)
      if (end < 0) return ''
      tags.lastIndex = end + 3
      continue
    }
    if (!tag[2]) return ''
    const name = tag[2].toLowerCase()
    const closing = !!tag[1]
    if (start < 0 && !closing) start = tag.index
    if (name.startsWith('!doctype')) {
      doctype = tag.index
      documentStart = doctype
      documentEnd = -1
      svgDepth = 0
    } else if (name === 'html') {
      if (closing) {
        documentEnd = tags.lastIndex
      } else {
        documentStart = doctype >= 0 ? doctype : tag.index
        documentEnd = -1
        doctype = -1
        svgDepth = 0
      }
    } else if (name === 'svg') {
      hasSVG = true
      if (closing) svgDepth--
      else if (!tag[0].endsWith('/>')) svgDepth++
      if (svgDepth < 0) return ''
    } else if (
      !closing &&
      /^(script|style|textarea|title)$/.test(name) &&
      !(svgDepth && tag[0].endsWith('/>'))
    ) {
      // These elements may contain strings that resemble document tags, so
      // scanning skips their bodies when locating the artwork boundary.
      const end = new RegExp('</' + name + '\\s*>', 'ig')
      end.lastIndex = tags.lastIndex
      if (!end.exec(text)) return ''
      tags.lastIndex = end.lastIndex
    }
    markupEnd = tags.lastIndex
  }
  if (svgDepth !== 0 || start < 0) return ''
  if (documentStart >= 0)
    return documentEnd > documentStart ? text.slice(documentStart, documentEnd) : ''
  return hasSVG ? text.slice(start, markupEnd) : ''
}

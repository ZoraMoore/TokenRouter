import type { IconDefinition, IconTag } from './types'

// createFallbackIcon.ts turns Lucide SVG node tuples into artwork with a
// centered scale pulse. The returned definition delegates playback to
// useIconAnimation, allowing static source shapes to participate in the same
// hover, focus, and cancellation lifecycle.

// createFallbackIcon returns a definition that renders nodes inside one
// animated group. The renderer closes over the supplied node array, so callers
// keep that array and its attribute objects stable after construction.
export function createFallbackIcon(
  name: string,
  nodes: Array<[IconTag, Record<string, string>]>,
): IconDefinition {
  return {
    name,
    scale: true,
    render: (node) => nodes.map(([tag, attributes]) => node(tag, attributes)),
  }
}

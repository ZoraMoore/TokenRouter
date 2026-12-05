import { h } from 'vue'
import type { RenderIconNode } from './types'

/**
 * renderIconNode.ts renders registered SVG nodes using their initial artwork
 * variants. Decorative shapes remain outside keyboard navigation, and normalized
 * path lengths keep static dash geometry consistent with the starting appearance
 * used by animated artwork.
 */

// Decorative shapes stay outside the Tab order while mouse clicks continue
// bubbling to the surrounding interactive control.
export const artworkFocusAttrs = { tabindex: -1, focusable: 'false' }

/** renderIconNode renders SVG geometry from its initial variant; resting translation, rotation, and scale use identity transforms. */
export const renderStaticIconNode: RenderIconNode = (tag, props, children) => {
  const {
    animate: _animate,
    custom: _custom,
    initial,
    transition: _transition,
    variants,
    ...attrs
  } = props
  const frame = typeof initial === 'string' ? variants?.[initial] : undefined
  if (frame && typeof frame !== 'function') {
    const { d, x1, x2, fill, strokeWidth, strokeDashoffset, pathLength } = frame
    if (d !== undefined) attrs.d = d
    if (x1 !== undefined) attrs.x1 = x1
    if (x2 !== undefined) attrs.x2 = x2
    if (fill !== undefined) attrs.fill = fill
    if (strokeWidth !== undefined) attrs['stroke-width'] = strokeWidth
    if (strokeDashoffset !== undefined) attrs['stroke-dashoffset'] = strokeDashoffset
    if (pathLength !== undefined) {
      // Path drawing uses normalized lengths, so static artwork receives the
      // same initial dash parameters as the animated version.
      attrs.pathLength = 1
      attrs['stroke-dasharray'] = `${pathLength} ${frame.pathSpacing ?? 1}`
      attrs['stroke-dashoffset'] = -Number(frame.pathOffset ?? 0)
    }
  }
  return h(
    tag,
    { ...attrs, ...artworkFocusAttrs },
    typeof children === 'function' ? children() : children,
  )
}

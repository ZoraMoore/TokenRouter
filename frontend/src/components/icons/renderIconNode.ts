import { h } from 'vue'
import type { RenderIconNode } from './types'

/**
 * renderIconNode.ts renders the resting geometry of shared icons from the
 * same drawing definitions used for animation. It preserves normalized dash
 * lengths for strokes and keeps decorative elements outside the keyboard
 * focus order so the surrounding control owns interaction.
 */

// Decorative shapes stay outside the tab order while pointer clicks continue to
// reach the enclosing control.
export const artworkFocusAttrs = { tabindex: -1, focusable: 'false' }

/**
 * renderStaticIconNode draws the initial SVG geometry. Translation, rotation
 * and scale use their identity transforms while the artwork rests.
 */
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
      // Use normalized path lengths so resting dashes match the first frame of
      // a progressive stroke animation.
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

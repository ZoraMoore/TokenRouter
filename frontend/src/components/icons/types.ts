import type { VNode, VNodeChild } from 'vue'
import type { MotionProps, useAnimationControls } from 'motion-v'

// types.ts defines the artwork interface shared by the registry, SVG wrapper,
// and animation lifecycle. Artwork supplies render nodes and ordered playback
// targets, while useIconAnimation owns interaction state and the controls that
// drive those nodes.

// IconControls is the motion-v controller shared by one rendered icon instance.
export type IconControls = ReturnType<typeof useAnimationControls>
// IconAnimation describes one target accepted by the controller start
// operation.
export type IconAnimation = Parameters<IconControls['start']>[0]
// IconVariants maps motion group targets to their SVG animation definitions.
export type IconVariants = NonNullable<MotionProps<'g'>['variants']>

export type IconTag = 'g' | 'path' | 'circle' | 'rect' | 'line' | 'polyline' | 'polygon' | 'ellipse'

export type IconNodeProps = Record<string, unknown> &
  Pick<MotionProps<'g'>, 'custom' | 'initial' | 'style' | 'transition' | 'variants'> & {
    animate?: true
  }

// RenderIconNode supplies SVG paths and variants to both renderers. Evaluate
// child nodes lazily so Motion inherits the parent variants.
export type RenderIconNode = (
  tag: IconTag,
  props: IconNodeProps,
  children?: VNodeChild[] | (() => VNodeChild[]),
) => VNode

interface IconArtwork<Result extends VNodeChild = VNodeChild> {
  name: string
  render: (node: RenderIconNode, strokeWidth: number) => Result
}

export interface AnimatedIconDefinition extends IconArtwork {
  normal: string
  // animate lists targets in playback order; useIconAnimation awaits each
  // target before starting its successor.
  animate: IconAnimation[]
}

export type IconDefinition = AnimatedIconDefinition | (IconArtwork<VNode[]> & { scale: true })

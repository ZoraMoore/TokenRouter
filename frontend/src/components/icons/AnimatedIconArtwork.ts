import { defineComponent, h, onBeforeUnmount, onMounted, watch, type PropType } from 'vue'
import { motion, useAnimationControls } from 'motion-v'
import { artworkFocusAttrs, renderStaticIconNode } from './renderIconNode'
import type { AnimatedIconDefinition, RenderIconNode } from './types'
import type { IconAnimationPhase } from './useIconAnimation'

/**
 * AnimatedIconArtwork.ts animates individual SVG elements for the shared icon
 * control. An interaction can start before Vue mounts the animation subtree,
 * so the controller observes the current phase once its children have
 * subscribed. This lets a newly mounted drawing start in the state requested
 * by the outer control.
 *
 * Returning to the icon can interrupt a reset. The animation sequence tracks
 * updates so an earlier reset cannot take the drawing back to its resting
 * state during the next interaction. The parent receives a completion signal
 * when the reset finishes and can then restore static artwork.
 */

/**
 * AnimatedIconArtwork starts each element's animation and signals when reset
 * finishes so the parent can restore static artwork.
 */
export default defineComponent({
  name: 'AnimatedIconArtwork',
  props: {
    definition: { type: Object as PropType<AnimatedIconDefinition>, required: true },
    strokeWidth: { type: Number, required: true },
    phase: { type: Function as PropType<() => IconAnimationPhase>, required: true },
  },
  emits: ['reset'],
  setup(props, { emit }) {
    const controls = useAnimationControls()
    let generation = 0

    const draw: RenderIconNode = (tag, props, children) => {
      const { animate, ...attrs } = props
      if (attrs.initial === undefined) return renderStaticIconNode(tag, attrs, children)

      return h(
        motion[tag],
        {
          ...attrs,
          ...artworkFocusAttrs,
          animate: animate ? controls : undefined,
        },
        Array.isArray(children) ? () => children : children,
      )
    }

    const update = async (phase: IconAnimationPhase) => {
      const current = ++generation
      controls.stop()
      if (phase === 'reset') {
        await controls.start(props.definition.normal)
        if (current === generation && props.phase() === 'reset') emit('reset')
      }
      if (phase === 'play') {
        for (const target of props.definition.animate) {
          if (current !== generation || props.phase() !== 'play') return
          await controls.start(target)
        }
      }
    }

    onMounted(() => {
      // Replay the hover, focus or application state that mounted the artwork
      // after children subscribe to the controller.
      // Leaving and returning in the same event cycle cancels the previous
      // sequence before starting the next one.
      watch(() => props.phase(), update, { immediate: true, flush: 'sync' })
    })
    onBeforeUnmount(() => {
      ++generation
      controls.stop()
    })

    return () => props.definition.render(draw, props.strokeWidth)
  },
})

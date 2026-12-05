import { defineComponent, h, onBeforeUnmount, onMounted, watch, type PropType } from 'vue'
import { motion, useAnimationControls } from 'motion-v'
import { artworkFocusAttrs, renderStaticIconNode } from './renderIconNode'
import type { AnimatedIconDefinition, RenderIconNode } from './types'
import type { IconAnimationPhase } from './useIconAnimation'

/**
 * AnimatedIconArtwork.ts renders animated icon children and coordinates the
 * return to static artwork after reset. Interaction state is replayed once child
 * controllers subscribe, and a renewed interaction cancels the previous sequence
 * before starting another playback cycle.
 */

/** AnimatedIconArtwork starts per-element animation and notifies the wrapper after reset so static artwork can replace it.*/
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
      // Replay the hover, focus, or activity state that triggered mounting
      // after child nodes subscribe to the animation controller.
      // Leaving and returning within one event cycle cancels the previous
      // sequence and starts playback again for the current interaction.
      watch(() => props.phase(), update, { immediate: true, flush: 'sync' })
    })
    onBeforeUnmount(() => {
      ++generation
      controls.stop()
    })

    return () => props.definition.render(draw, props.strokeWidth)
  },
})

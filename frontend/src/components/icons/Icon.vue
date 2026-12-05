<script lang="ts">
import { defineComponent, h, normalizeClass, ref, shallowRef, type PropType } from 'vue'
import AnimatedIconArtwork from './AnimatedIconArtwork'
import { icons, type IconName } from './registry'
import { artworkFocusAttrs, renderStaticIconNode } from './renderIconNode'
import { useIconAnimation } from './useIconAnimation'

// Icon.vue renders registered artwork inside a stable SVG root with shared size
// and accessibility defaults. The keyed Artwork child remounts when the
// semantic name changes, while root attributes, caller events, and outer CSS
// transforms remain on the wrapper.

// IconSize selects square dimensions: xs is 12px, sm 16px, md 18px, lg
// 24px, and xl 32px before caller dimensions override either axis.
type IconSize = 'xs' | 'sm' | 'md' | 'lg' | 'xl'
// SIZE_CLASSES maps the five size presets to height and width utilities applied
// when callers omit those dimensions.
const SIZE_CLASSES: Record<IconSize, [string, string]> = {
  xs: ['h-3', 'w-3'],
  sm: ['h-4', 'w-4'],
  md: ['h-[18px]', 'w-[18px]'],
  lg: ['h-6', 'w-6'],
  xl: ['h-8', 'w-8'],
}

export default defineComponent({
  name: 'Icon',
  inheritAttrs: false,
  props: {
    // name selects a registry entry and also keys the inner artwork component
    // for replacement.
    name: { type: String as PropType<IconName>, required: true },
    // size supplies default dimensions; caller height, width, or matching
    // utility classes take precedence independently.
    size: { type: String as PropType<IconSize>, default: 'md' },
    strokeWidth: { type: Number, default: 1.75 }, // SVG stroke width
    // animateOnHover enables pointer and focus feedback; animationActive can
    // still request playback when this is false.
    animateOnHover: { type: Boolean, default: true },
    // animationActive requests playback independently of hover, while disabled
    // and reduced-motion conditions still suppress animation.
    animationActive: { type: Boolean, default: false },
  },
  // setup connects the root SVG to its animation controller and returns the
  // root renderer. Mounted and updated hooks remove internal artwork nodes from
  // sequential focus after their motion handlers attach.
  setup(props, { attrs, slots }) {
    // svgRef and controls belong to this mounted wrapper; definition reads the
    // current registry entry for rendering and target resets.
    const svgRef = ref<SVGSVGElement | null>(null)
    const animatedArtwork = shallowRef<InstanceType<typeof AnimatedIconArtwork> | null>(null)
    const { phase, finishReset } = useIconAnimation(
      svgRef,
      () => props.animateOnHover,
      () => props.animationActive,
      () => props.name,
      () => animatedArtwork.value !== null,
    )

    const drawArtwork = (name: IconName) => {
      const definition = icons[name]
      if ('scale' in definition) {
        return h(
          'g',
          {
            key: name,
            ...artworkFocusAttrs,
            class: phase.value === 'play' ? 'icon-scale-feedback' : undefined,
          },
          definition.render(renderStaticIconNode, props.strokeWidth),
        )
      }
      // The root SVG continues receiving clicks and focus while playback
      // replaces its internal artwork, preserving the interactive target.
      if (phase.value === 'idle') {
        return definition.render(renderStaticIconNode, props.strokeWidth)
      }
      return h(AnimatedIconArtwork, {
        key: name,
        ref: animatedArtwork,
        definition,
        strokeWidth: props.strokeWidth,
        phase: () => (props.name === name ? phase.value : 'idle'),
        onReset: finishReset,
      })
    }

    return () => {
      const className = normalizeClass(attrs.class)
      const [height, width] = SIZE_CLASSES[props.size]
      const labelled = Boolean(attrs['aria-label'] || attrs['aria-labelledby'])

      return h(
        'svg',
        {
          xmlns: 'http://www.w3.org/2000/svg',
          fill: 'none',
          viewBox: '0 0 24 24',
          stroke: 'currentColor',
          'stroke-width': props.strokeWidth,
          'stroke-linecap': 'round',
          'stroke-linejoin': 'round',
          'aria-hidden': labelled ? undefined : true,
          role: labelled ? 'img' : undefined,
          focusable: 'false',
          tabindex: -1,
          ...attrs,
          ref: svgRef,
          'data-animated-icon': icons[props.name].name,
          // Explicit caller dimensions take precedence, so omit size-tier
          // classes when the caller supplies dimensions to the icon.
          class: [
            'shrink-0 select-none',
            !attrs.height && !/(?:^|\s)(?:\S+:)?(?:h-|size-)/.test(className) && height,
            !attrs.width && !/(?:^|\s)(?:\S+:)?(?:w-|size-)/.test(className) && width,
            className,
          ],
        },
        [drawArtwork(props.name), slots.default?.()],
      )
    }
  },
})
</script>

<style>
@keyframes icon-scale-feedback {
  50% {
    transform: scale(1.06);
  }
}

.icon-scale-feedback {
  transform-origin: 12px 12px;
  animation: icon-scale-feedback 400ms cubic-bezier(0.42, 0, 0.58, 1);
}

@media (prefers-reduced-motion: reduce) {
  .icon-scale-feedback {
    animation: none;
  }
}
</style>

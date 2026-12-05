import { onBeforeUnmount, onMounted, shallowRef, watch, type Ref } from 'vue'

export type IconAnimationPhase = 'idle' | 'play' | 'reset'

// useIconAnimation.ts binds decorative artwork playback to pointer, focus, and
// programmatic activity on the nearest interactive element. Hover and focus
// remain independent so leaving one interaction source does not reset an icon
// still held active by another. Disabled ancestors, loading state, and the
// reduced-motion preference suppress playback as those conditions change.
//
// Each playback transition advances a generation before stopping the current
// controller. Awaited animation steps check that generation before starting
// their successor, preventing a cancelled sequence from resuming after playback
// replacement, an artwork replacement, or unmount. Cleanup releases listeners,
// watchers, and attribute observation owned by the mounted instance.

// INTERACTIVE_SELECTOR identifies controls whose text and surrounding hit area
// share the icon feedback trigger.
const INTERACTIVE_SELECTOR = [
  'button',
  'a[href]',
  'summary',
  'label',
  '[data-icon-trigger]',
  '[role="button"]',
  '[role="tab"]',
  '[role="menuitem"]',
  '[role="menuitemcheckbox"]',
  '[role="menuitemradio"]',
  '[role="option"]',
  '[role="checkbox"]',
  '[role="radio"]',
  '[role="switch"]',
].join(', ')

// useIconAnimation returns the controller for one icon and installs interaction
// handling when its SVG mounts. Call it during component setup with reactive
// getters for artwork and activation; the optional programmatic getter defaults
// to false.
//
// The nearest matching ancestor owns pointer and focus feedback, with a
// standalone SVG acting as its own trigger. Generation checks stop an awaited
// sequence from starting another step after cancellation, while unmount removes
// the listeners and watchers registered for that mounted SVG.
export function useIconAnimation(
  svgRef: Ref<SVGSVGElement | null>,
  enabled: () => boolean,
  animationActive: () => boolean,
  name: () => string,
  hasAnimatedArtwork: () => boolean,
) {
  const phase = shallowRef<IconAnimationPhase>('idle')
  let cleanup: (() => void) | undefined
  let update: (() => void) | undefined

  onMounted(() => {
    const svg = svgRef.value
    if (!svg) return

    // trigger captures the mounted interaction host, labelledControl resolves
    // label forwarding, and media supplies the live reduced-motion condition
    // used by update.
    const trigger = svg.closest(INTERACTIVE_SELECTOR) ?? svg
    const labelledControl = trigger instanceof HTMLLabelElement ? trigger.control : null
    let hovered = false
    let focused = false
    let media: MediaQueryList | undefined
    let observer: MutationObserver | undefined

    const check: () => void = () => {
      const requested = animationActive() || (enabled() && (hovered || focused))
      if (!requested && phase.value === 'idle') {
        stopTracking()
        return
      }

      // Observe reduced-motion, disabled, and inert changes only after the
      // control enters a feedback state, when those changes affect playback.
      if (!observer) {
        media = window.matchMedia('(prefers-reduced-motion: reduce)')
        media.addEventListener('change', check)
        observer = new MutationObserver(check)
        let ancestor: Element | null = svg
        while (ancestor) {
          observer.observe(ancestor, {
            attributeFilter:
              ancestor === svg
                ? ['disabled', 'aria-disabled', 'inert', 'class']
                : ['disabled', 'aria-disabled', 'inert'],
          })
          ancestor = ancestor.parentElement
        }
        if (labelledControl) {
          observer.observe(labelledControl, {
            attributeFilter: ['disabled', 'aria-disabled', 'inert'],
          })
        }
      }

      const suppressed =
        (!enabled() && !animationActive()) ||
        media?.matches ||
        trigger.matches(':disabled') ||
        labelledControl?.matches(':disabled, [aria-disabled="true"], [inert]') ||
        Boolean(svg.closest('fieldset:disabled, [aria-disabled="true"], [inert]')) ||
        svg.classList.contains('animate-spin')

      if (suppressed) phase.value = 'idle'
      else if (requested) phase.value = 'play'
      else if (phase.value === 'play') phase.value = hasAnimatedArtwork() ? 'reset' : 'idle'

      if (!requested && phase.value === 'idle') stopTracking()
    }

    const stopTracking = () => {
      observer?.disconnect()
      observer = undefined
      media?.removeEventListener('change', check)
      media = undefined
    }
    const enter = (event: Event) => {
      // Touch pointer entry is ignored because a tap has no matching hover
      // lifetime to reset this decorative feedback.
      if ('pointerType' in event && event.pointerType === 'touch') return
      hovered = true
      check()
    }
    // leave clears pointer activity and reconciles the remaining focus or
    // programmatic activation. A focused trigger can therefore keep its current
    // sequence active after the pointer moves away.
    const leave = () => {
      hovered = false
      check()
    }
    // focus records focus activity and redirects focus received by decorative
    // SVG nodes. Labels forward to their associated form control; other HTML
    // triggers receive focus directly, and an SVG that remains focused is
    // blurred before activity is recomputed.
    const focus = (event: Event) => {
      // A negative tabindex still permits programmatic or pointer focus, so
      // forward or clear decorative focus before treating it as control
      // activity.
      if (event.target instanceof SVGElement && svg.contains(event.target)) {
        const control = labelledControl ?? trigger
        if (control instanceof HTMLElement) control.focus({ preventScroll: true })
        const activeElement = svg.ownerDocument.activeElement
        if (activeElement instanceof SVGElement && svg.contains(activeElement)) {
          activeElement.blur()
          focused = false
          check()
          return
        }
      }
      focused = true
      check()
    }
    // blur clears focus activity when focus leaves the trigger subtree.
    // Transfers between descendants retain activity, allowing a control with
    // nested content to keep feedback during internal focus changes.
    const blur = (event: Event) => {
      const { relatedTarget } = event as FocusEvent
      if (relatedTarget instanceof Node && trigger.contains(relatedTarget)) return
      focused = false
      check()
    }

    trigger.addEventListener('pointerenter', enter)
    trigger.addEventListener('pointerleave', leave)
    trigger.addEventListener('focusin', focus)
    trigger.addEventListener('focusout', blur)

    const unwatch = watch(
      [enabled, animationActive, name],
      ([, , currentName], [, , previousName]) => {
        if (currentName !== previousName && phase.value === 'reset') phase.value = 'idle'
        check()
      },
    )
    update = check
    cleanup = () => {
      stopTracking()
      unwatch()
      trigger.removeEventListener('pointerenter', enter)
      trigger.removeEventListener('pointerleave', leave)
      trigger.removeEventListener('focusin', focus)
      trigger.removeEventListener('focusout', blur)
    }
    check()
  })

  const finishReset = () => {
    if (phase.value !== 'reset') return
    phase.value = 'idle'
    update?.()
  }

  onBeforeUnmount(() => cleanup?.())
  return { phase, finishReset }
}

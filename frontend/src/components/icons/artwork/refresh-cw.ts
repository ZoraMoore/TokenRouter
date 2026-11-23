// Artwork and element animations adapted from Lucide Animated.
// See ../README.md for the license and pinned version.
// https://github.com/pqoqubbw/icons/blob/072c38b1b04ea738d90a084485ccaad4b890ddca/icons/refresh-cw.tsx
import type { IconDefinition } from '../types'

// refresh-cw.ts renders paired refresh arrows that rotate together inside the
// outer SVG. Their common group uses a spring to move between zero and fifty
// degrees, leaving continuous loading rotation to the caller's separate SVG
// classes and state.

// icon binds the refresh-cw SVG renderer to ['animate'] for playback by
// useIconAnimation through the shared controls.
const icon: IconDefinition = {
  name: 'refresh-cw',
  normal: 'normal',
  animate: ['animate'],
  render: (node) =>
    node(
      'g',
      {
        animate: true,
        transition: { type: 'spring', stiffness: 250, damping: 25 },
        variants: {
          normal: { rotate: '0deg' },
          animate: { rotate: '50deg' },
        },
        initial: 'normal',
      },
      () => [
        node(
          'path',
          {
            d: 'M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8',
          },
          [],
        ),
        node(
          'path',
          {
            d: 'M21 3v5h-5',
          },
          [],
        ),
        node(
          'path',
          {
            d: 'M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16',
          },
          [],
        ),
        node(
          'path',
          {
            d: 'M8 16H3v5',
          },
          [],
        ),
      ],
    ),
}

export default icon

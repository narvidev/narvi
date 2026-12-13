// NarviLogo is the v2 mark with its wordmark (docs/design/brand/README.md),
// drawn inline so it takes the theme's own colors: the arch and the
// wordmark in var(--ink), the spark in var(--spark). Path data, viewBox and
// sizes are those of the mockups' App shell and Sign in views
// (docs/design/mockups.html).
//
// The arch and spark are the favicon cut (docs/design/brand/svg/favicon/),
// which the brand README prescribes below ~48px: a heavier stroke and a
// larger spark, so the doorway still reads at the header's 20px. Both
// heights this UI draws are below that line, which is why `height` is
// limited to them; a logo at 48px or more takes the mark cut
// (svg/mark/) instead, and needs its own path data and viewBox.
//
// One accessible name, "Narvi", on the <svg role="img">; the shapes inside
// are hidden from assistive technology.

const VIEWBOX = { x: 44, y: 20, width: 856.1, height: 208 }

export type NarviLogoHeight = 20 | 36

export function NarviLogo({ height }: { height: NarviLogoHeight }) {
  const width = Math.round(((height * VIEWBOX.width) / VIEWBOX.height) * 10) / 10
  return (
    <svg
      className="narvi-logo"
      role="img"
      aria-label="Narvi"
      width={width}
      height={height}
      viewBox={`${VIEWBOX.x} ${VIEWBOX.y} ${VIEWBOX.width} ${VIEWBOX.height}`}
    >
      <g aria-hidden="true">
        <path
          fill="var(--ink)"
          d="M 44 228 L 44 104 A 84.0 84.0 0 0 1 212 104 L 212 228 L 184 228 L 184 104 L 171.9 69.17 L 147.66 48.0 L 108.34 48.0 L 84.1 69.17 L 72 104 L 72 228 Z"
        />
        <path
          fill="var(--spark)"
          d="M 128 75 Q 133.92 100.08 159 106 Q 133.92 111.92 128 137 Q 122.08 111.92 97 106 Q 122.08 100.08 128 75 Z"
        />
        <g fill="var(--ink)" fillRule="evenodd" transform="translate(287 71.8) scale(2.9)">
          <path d="M 0 36 L 0 0 L 5.4 0 L 22.6 26.8 L 22.6 0 L 28 0 L 28 36 L 22.6 36 L 5.4 9.2 L 5.4 36 Z" />
          <path d="M 66 0 L 82 36 L 76.1 36 L 72.3 27.2 L 59.7 27.2 L 55.9 36 L 50 36 L 66 0 Z M 66 7.8 L 61.7 22.2 L 70.3 22.2 Z" />
          <path d="M 104 0 L 119.5 0 C 126.8 0 131.5 4.2 131.5 10.6 C 131.5 15.8 128.3 19.6 123.1 20.8 L 132.2 36 L 125.9 36 L 117.4 21.4 L 109.4 21.4 L 109.4 36 L 104 36 Z M 109.4 5 L 109.4 16.5 L 119.1 16.5 C 123.5 16.5 126 14.2 126 10.7 C 126 7.2 123.5 5 119.1 5 Z" />
          <path d="M 152 0 L 158 0 L 168 28.4 L 178 0 L 184 0 L 170.7 36 L 165.3 36 Z" />
          <path d="M 206 0 L 211.4 0 L 211.4 36 L 206 36 Z" />
        </g>
      </g>
    </svg>
  )
}

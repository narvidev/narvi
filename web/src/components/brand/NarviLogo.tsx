// NarviLogo is the final logo, mark and wordmark, drawn inline from the kit
// in docs/design/brand/ (README.md there; TOKENS.json names the kit's
// version): the shapes, gradients and wordmark transform of
// svg/logo-horizontal/narvi-logo-horizontal-transparent-{light,dark}.svg,
// value for value. Only the viewBox differs: it is cropped to the drawing
// itself (the arch's left edge at x 38.26, its apex at y 31.16, its feet at
// y 168.83, the wordmark's right edge at 204 + 233.75 × 1.62), so `height`
// is the mark's own height. The mockups' App shell and Sign in views
// (docs/design/mockups.html) draw the same logo at the same sizes.
//
// The kit draws one logo per theme, and their gradients differ in stop
// count and offset, so both drawings are here and styles/base.css shows the
// one for the theme in force, by the same four states tokens.css keys its
// colors on. Every gradient id carries this instance's useId(): two logos on
// one page would otherwise share ids, and every url(#…) would resolve to
// whichever came first, a logo that may be hidden.
//
// One accessible name, "Narvi", on the <svg role="img">; the shapes inside
// are hidden from assistive technology.

import { useId } from 'react'

const VIEWBOX = { x: 38.26, y: 31.16, width: 544.415, height: 137.67 }

export type NarviLogoHeight = 20 | 36

type GradientName = 'outL' | 'outR' | 'inL' | 'inR' | 'footL' | 'footR' | 'star' | 'wm'
type Stops = readonly (readonly [offset: string, color: string])[]

// Each gradient's line, the same in both drawings; all are userSpaceOnUse.
const LINES: Record<GradientName, readonly [x1: string, y1: string, x2: string, y2: string]> = {
  outL: ['100.0', '31.16', '38.26', '168.83'],
  outR: ['100.0', '31.16', '161.74', '168.83'],
  inL: ['100.0', '48.45', '56.26', '153.89'],
  inR: ['100.0', '48.45', '143.74', '153.89'],
  footL: ['58.42', '147.95', '38.26', '168.83'],
  footR: ['141.58', '147.95', '161.74', '168.83'],
  star: ['100.0', '85.49', '100.0', '145.25'],
  wm: ['0', '0', '0', '51'],
}

const GRADIENT_NAMES = Object.keys(LINES) as GradientName[]

// The mark's facets, each filled with the gradient of its name, back to front.
const FACETS: readonly (readonly [GradientName, string])[] = [
  ['outL', 'M 100.0 31.16 L 61.39 57.88 A 53.68 53.68 0 0 0 38.26 102.02 L 38.26 168.83 L 52.48 147.95 L 52.48 102.02 A 39.46 39.46 0 0 1 69.48 69.57 L 100.0 48.45 Z'],
  ['outR', 'M 100.0 31.16 L 138.61 57.88 A 53.68 53.68 0 0 1 161.74 102.02 L 161.74 168.83 L 147.52 147.95 L 147.52 102.02 A 39.46 39.46 0 0 0 130.52 69.57 L 100.0 48.45 Z'],
  ['inL', 'M 100.0 48.45 L 69.48 69.57 A 39.46 39.46 0 0 0 52.48 102.02 L 52.48 147.95 L 64.0 153.89 L 64.0 102.02 A 27.94 27.94 0 0 1 76.04 79.04 L 100.0 62.46 Z'],
  ['inR', 'M 100.0 48.45 L 130.52 69.57 A 39.46 39.46 0 0 1 147.52 102.02 L 147.52 147.95 L 136.0 153.89 L 136.0 102.02 A 27.94 27.94 0 0 0 123.96 79.04 L 100.0 62.46 Z'],
  ['footL', 'M 38.26 168.83 L 52.48 147.95 L 64.0 153.89 Z'],
  ['footR', 'M 161.74 168.83 L 147.52 147.95 L 136.0 153.89 Z'],
  ['star', 'M 100.0 85.49 Q 104.63 110.44 126.46 115.37 Q 104.63 120.3 100.0 145.25 Q 95.37 120.3 73.54 115.37 Q 95.37 110.44 100.0 85.49 Z'],
]

// The spark's inner core, one flat color per drawing.
const CORE = 'M 100.0 100.61 Q 102.65 112.86 112.6 115.37 Q 102.65 117.88 100.0 130.13 Q 97.35 117.88 87.4 115.37 Q 97.35 112.86 100.0 100.61 Z'

const WORDMARK_TRANSFORM = 'translate(204, 58.7) scale(1.62)'
const WORDMARK = [
  'M 0 51 L 0 0 L 12 0 L 35.25 31.25 L 35.25 0 L 46.5 0 L 46.5 51 L 35 51 L 11.25 19.25 L 11.25 51 Z',
  'M 74 0 L 87 0 L 108 51 L 95.5 51 L 91.2 40.25 L 69.8 40.25 L 65.5 51 L 53 51 Z M 80.5 12.25 L 73.2 32.25 L 87.8 32.25 Z',
  'M 114.75 0 L 137.5 0 C 149.8 0 157.0 6.5 157.0 16.8 C 157.0 24.8 152.3 30.8 144.4 33.0 L 158.5 51 L 144.8 51 L 132.5 34.8 L 126.0 34.8 L 126.0 51 L 114.75 51 Z M 126.0 9.75 L 126.0 26.25 L 136.8 26.25 C 142.4 26.25 145.6 22.8 145.6 18.0 C 145.6 13.2 142.4 9.75 136.8 9.75 Z',
  'M 162.25 0 L 174.8 0 L 188.6 37.25 L 202.4 0 L 215.0 0 L 195.25 51 L 182.0 51 Z',
  'M 222.25 0 L 233.75 0 L 233.75 51 L 222.25 51 Z',
]

// The light drawing is the kit's transparent-light logo (a dark arch, for a
// light surface), the dark drawing its transparent-dark one.
const THEMES = {
  light: {
    core: '#BAE6FD',
    stops: {
      outL: [['0%', '#334155'], ['48%', '#1E293B'], ['100%', '#0F172A']],
      outR: [['0%', '#1E293B'], ['52%', '#0F172A'], ['100%', '#0B0F17']],
      inL: [['0%', '#64748B'], ['50%', '#475569'], ['100%', '#334155']],
      inR: [['0%', '#94A3B8'], ['55%', '#64748B'], ['100%', '#475569']],
      footL: [['0%', '#475569'], ['100%', '#0F172A']],
      footR: [['0%', '#64748B'], ['100%', '#0B0F17']],
      star: [['0%', '#0EA5E9'], ['100%', '#0284C7']],
      wm: [['0%', '#1E293B'], ['100%', '#0B0F17']],
    },
  },
  dark: {
    core: '#E0F2FE',
    stops: {
      outL: [['0%', '#FFFFFF'], ['38%', '#F1F5F9'], ['72%', '#CBD6E1'], ['100%', '#B8C9D7']],
      outR: [['0%', '#E5EDF5'], ['32%', '#DCE5EE'], ['72%', '#B6C7D6'], ['100%', '#AEC1D0']],
      inL: [['0%', '#5B738A'], ['48%', '#6A839A'], ['82%', '#8FA7BC'], ['100%', '#A8BCCB']],
      inR: [['0%', '#5D768D'], ['48%', '#768FA5'], ['82%', '#9CB2C7'], ['100%', '#AFC2D0']],
      footL: [['0%', '#8399AE'], ['100%', '#566E85']],
      footR: [['0%', '#899FB4'], ['100%', '#5D758C']],
      star: [['0%', '#3EC4F8'], ['100%', '#2BB5F2']],
      wm: [['0%', '#F8FAFC'], ['52%', '#DCE5EC'], ['100%', '#C6D0DC']],
    },
  },
} as const satisfies Record<string, { core: string; stops: Record<GradientName, Stops> }>

type Theme = keyof typeof THEMES
const THEME_NAMES = Object.keys(THEMES) as Theme[]

export function NarviLogo({ height }: { height: NarviLogoHeight }) {
  const instance = useId()
  const gradientId = (theme: Theme, name: GradientName) => `${instance}-${theme}-${name}`
  const fill = (theme: Theme, name: GradientName) => `url(#${gradientId(theme, name)})`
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
        {/* Outside the per-theme groups: a gradient under display: none
            does not paint in every browser. */}
        <defs>
          {THEME_NAMES.flatMap((theme) =>
            GRADIENT_NAMES.map((name) => {
              const [x1, y1, x2, y2] = LINES[name]
              return (
                <linearGradient
                  key={gradientId(theme, name)}
                  id={gradientId(theme, name)}
                  x1={x1}
                  y1={y1}
                  x2={x2}
                  y2={y2}
                  gradientUnits="userSpaceOnUse"
                >
                  {THEMES[theme].stops[name].map(([offset, color]) => (
                    <stop key={offset} offset={offset} stopColor={color} />
                  ))}
                </linearGradient>
              )
            }),
          )}
        </defs>
        {THEME_NAMES.map((theme) => (
          <g key={theme} className={`narvi-logo-${theme}`}>
            {FACETS.map(([name, d]) => (
              <path key={name} d={d} fill={fill(theme, name)} />
            ))}
            <path d={CORE} fill={THEMES[theme].core} />
            <g transform={WORDMARK_TRANSFORM} fill={fill(theme, 'wm')}>
              {WORDMARK.map((d) => (
                <path key={d} d={d} fillRule="evenodd" />
              ))}
            </g>
          </g>
        ))}
      </g>
    </svg>
  )
}

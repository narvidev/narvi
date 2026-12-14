// narviLogo.test.tsx pins NarviLogo to the brand kit in docs/design/brand/:
// each of its two drawings is the kit's horizontal transparent logo for that
// theme (svg/logo-horizontal/narvi-logo-horizontal-transparent-{light,dark}.svg),
// shape for shape and gradient for gradient, and two logos on one page never
// share a gradient id.
import { readFileSync } from 'node:fs'

import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { NarviLogo } from '../NarviLogo'

const brandDir = new URL('../../../../../docs/design/brand/', import.meta.url)

function brandSvg(file: string): string {
  return readFileSync(new URL(file, brandDir), 'utf8')
}

function attributes(tag: string): Record<string, string> {
  return Object.fromEntries([...tag.matchAll(/([\w:-]+)="([^"]*)"/g)].map((m) => [m[1], m[2]]))
}

// An id's own name is what follows its last hyphen: outL, star, wm, ...
// The kit prefixes it with hlogo-tdark-, NarviLogo with its instance id and
// theme, so shapes and gradients compare by that name alone.
function gradientName(id: string): string {
  return id.slice(id.lastIndexOf('-') + 1)
}

function byName(fill: string | undefined): string | undefined {
  return fill?.replace(/^url\(#(.*)\)$/, (_, id: string) => `url(#${gradientName(id)})`)
}

/** Every <path> and <g transform> in order, with its fill named. */
function shapes(svg: string): string[] {
  return [...svg.matchAll(/<(path|g)\b([^>]*)>/g)]
    .map(([, tag, attrs]) => ({ tag, a: attributes(attrs ?? '') }))
    .filter(({ tag, a }) => tag === 'path' || a.transform !== undefined)
    .map(({ tag, a }) => JSON.stringify([tag, a.d ?? a.transform, byName(a.fill) ?? null, a['fill-rule'] ?? null]))
}

/** Every gradient whose id passes `keep`, by name: its line, units and stops. */
function gradients(svg: string, keep: (id: string) => boolean): Record<string, string> {
  const out: Record<string, string> = {}
  for (const [, attrs, body] of svg.matchAll(/<linearGradient\b([^>]*)>([\s\S]*?)<\/linearGradient>/g)) {
    const a = attributes(attrs ?? '')
    if (!keep(a.id ?? '')) continue
    const stops = [...(body ?? '').matchAll(/<stop\b([^>]*)>/g)].map((m) => attributes(m[1] ?? '')).map((s) => `${s.offset} ${s['stop-color']}`)
    out[gradientName(a.id ?? '')] = JSON.stringify([a.x1, a.y1, a.x2, a.y2, a.gradientUnits, stops])
  }
  return out
}

describe('NarviLogo', () => {
  const html = renderToStaticMarkup(<NarviLogo height={20} />)
  const lightStart = html.indexOf('<g class="narvi-logo-light">')
  const darkStart = html.indexOf('<g class="narvi-logo-dark">')
  const drawings = {
    light: html.slice(lightStart, darkStart),
    dark: html.slice(darkStart),
  }

  it('draws one group per theme, light then dark', () => {
    expect(lightStart).toBeGreaterThan(0)
    expect(darkStart).toBeGreaterThan(lightStart)
  })

  it.each(['light', 'dark'] as const)('draws the kit transparent-%s logo, shape for shape', (theme) => {
    const kit = brandSvg(`svg/logo-horizontal/narvi-logo-horizontal-transparent-${theme}.svg`)
    const kitShapes = shapes(kit.slice(kit.indexOf('</defs>')))
    expect(kitShapes).toHaveLength(14)
    expect(shapes(drawings[theme].replace(/^<g class="[^"]*">/, ''))).toEqual(kitShapes)
  })

  it.each(['light', 'dark'] as const)('fills the %s drawing with the kit gradients', (theme) => {
    const kit = gradients(brandSvg(`svg/logo-horizontal/narvi-logo-horizontal-transparent-${theme}.svg`), () => true)
    expect(Object.keys(kit)).toHaveLength(8)
    expect(gradients(html, (id) => id.includes(`-${theme}-`))).toEqual(kit)
  })

  it.each([
    [20, '79.1'],
    [36, '142.4'],
  ] as const)('is %ipx tall and %spx wide, the mockups sizes', (height, width) => {
    const html = renderToStaticMarkup(<NarviLogo height={height} />)
    expect(html).toContain(`width="${width}" height="${height}" viewBox="38.26 31.16 544.415 137.67"`)
  })

  it('has one accessible name, Narvi, and hides its shapes', () => {
    const html = renderToStaticMarkup(<NarviLogo height={36} />)
    expect(html.match(/aria-label=/g)).toHaveLength(1)
    expect(html).toContain('role="img" aria-label="Narvi"')
    expect(html).toContain('<svg class="narvi-logo" role="img" aria-label="Narvi"')
    expect(html).toMatch(/^<svg[^>]*><g aria-hidden="true">/)
    expect(html.replace(/<[^>]*>/g, '')).toBe('')
  })

  it('gives two logos on one page their own gradient ids, each referenced only by its own logo', () => {
    const page = renderToStaticMarkup(
      <>
        <NarviLogo height={20} />
        <NarviLogo height={36} />
      </>,
    )
    const logos = page.split('</svg>').filter((s) => s !== '')
    expect(logos).toHaveLength(2)
    const ids = logos.map((logo) => [...logo.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]))
    for (const own of ids) expect(own).toHaveLength(16)
    const all = ids.flat()
    expect(new Set(all).size).toBe(all.length)
    logos.forEach((logo, i) => {
      const refs = [...logo.matchAll(/url\(#([^)]+)\)/g)].map((m) => m[1])
      expect(refs.length).toBeGreaterThan(0)
      for (const ref of refs) expect(ids[i], `logo ${i} references #${ref}`).toContain(ref)
    })
  })
})

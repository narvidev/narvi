// narviLogo.test.tsx pins NarviLogo's shapes to the brand sources in
// docs/design/brand/: the favicon cut of the arch and spark (svg/favicon/),
// which the brand README prescribes below ~48px -- every height NarviLogo
// takes -- and the wordmark of the horizontal logo.
import { readFileSync } from 'node:fs'

import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'

import { NarviLogo } from '../NarviLogo'

const brandDir = new URL('../../../../../docs/design/brand/', import.meta.url)

function brandSvg(file: string): string {
  return readFileSync(new URL(file, brandDir), 'utf8')
}

function pathData(svg: string): string[] {
  return [...svg.matchAll(/<path\b[^>]*\bd="([^"]+)"/g)].map((m) => m[1])
}

describe('NarviLogo', () => {
  it('uses the favicon cut of the arch and spark, in --ink and --spark', () => {
    const favicon = brandSvg('svg/favicon/favicon.svg')
    const arch = favicon.match(/class="arch" d="([^"]+)"/)?.[1]
    const spark = favicon.match(/class="star" d="([^"]+)"/)?.[1]
    expect(arch).toBeDefined()
    expect(spark).toBeDefined()
    const html = renderToStaticMarkup(<NarviLogo height={20} />)
    expect(html).toContain(`<path fill="var(--ink)" d="${arch}"`)
    expect(html).toContain(`<path fill="var(--spark)" d="${spark}"`)
  })

  it('draws the brand wordmark in --ink', () => {
    const logo = brandSvg('svg/logo-horizontal/narvi-logo-horizontal-transparent-light.svg')
    const wordmark = pathData(logo).slice(2)
    expect(wordmark).toHaveLength(5)
    const html = renderToStaticMarkup(<NarviLogo height={20} />)
    expect(pathData(html).slice(2)).toEqual(wordmark)
    expect(html).toContain('<g fill="var(--ink)" fill-rule="evenodd"')
  })

  it.each([
    [20, '82.3'],
    [36, '148.2'],
  ] as const)('is %ipx tall and %spx wide, the mockups sizes', (height, width) => {
    const html = renderToStaticMarkup(<NarviLogo height={height} />)
    expect(html).toContain(`width="${width}" height="${height}"`)
  })

  it('has one accessible name, Narvi, and hides its shapes', () => {
    const html = renderToStaticMarkup(<NarviLogo height={36} />)
    expect(html.match(/aria-label=/g)).toHaveLength(1)
    expect(html).toContain('role="img" aria-label="Narvi"')
    expect(html).toContain('<g aria-hidden="true">')
    expect(html.replace(/<[^>]*>/g, '')).toBe('')
  })
})

// publicAssets.test.ts keeps web/public/ (the favicon set and the web app
// manifest Vite copies to the bundle root) an exact copy of the brand
// sources in docs/design/brand/. A copy that drifts, a file added to
// web/public/ with no brand source, or an index.html or manifest link to a
// file the bundle does not ship each fail here. To resync after a brand
// change, cp the source named in the failure over the copy.
import { readdirSync, readFileSync } from 'node:fs'

import { describe, expect, it } from 'vitest'

const webRoot = new URL('../../../../', import.meta.url)
const publicDir = new URL('public/', webRoot)
const brandDir = new URL('../docs/design/brand/', webRoot)

// Every file web/public/ ships, and the docs/design/brand/ file it copies.
const COPIES: Record<string, string> = {
  'favicon.svg': 'svg/favicon/favicon.svg',
  'favicon-16x16.png': 'png/favicon/favicon-16x16.png',
  'favicon-32x32.png': 'png/favicon/favicon-32x32.png',
  'favicon-48x48.png': 'png/favicon/favicon-48x48.png',
  'apple-touch-icon.png': 'png/favicon/apple-touch-icon.png',
  'android-chrome-192x192.png': 'png/favicon/android-chrome-192x192.png',
  'android-chrome-512x512.png': 'png/favicon/android-chrome-512x512.png',
  'site.webmanifest': 'site.webmanifest',
}

describe('web/public is a byte-for-byte copy of docs/design/brand', () => {
  it('ships exactly the listed copies, nothing else', () => {
    expect(readdirSync(publicDir).sort()).toEqual(Object.keys(COPIES).sort())
  })

  it.each(Object.entries(COPIES))('web/public/%s equals docs/design/brand/%s', (copy, source) => {
    const got = readFileSync(new URL(copy, publicDir))
    const want = readFileSync(new URL(source, brandDir))
    expect(got.equals(want), `web/public/${copy} drifted: cp docs/design/brand/${source} web/public/${copy}`).toBe(true)
  })

  it('every root-relative link in index.html names a shipped copy', () => {
    const html = readFileSync(new URL('index.html', webRoot), 'utf8')
    const hrefs = [...html.matchAll(/<link\b[^>]*\bhref="\/([^"]+)"/g)].map((m) => m[1])
    expect(hrefs.length).toBeGreaterThan(0)
    for (const href of hrefs) expect(Object.keys(COPIES), `index.html links /${href}`).toContain(href)
  })

  it('every icon the manifest names is a shipped copy', () => {
    const manifest = JSON.parse(readFileSync(new URL('site.webmanifest', publicDir), 'utf8')) as { icons: { src: string }[] }
    expect(manifest.icons.length).toBeGreaterThan(0)
    for (const icon of manifest.icons) {
      expect(icon.src.startsWith('/'), `manifest icon ${icon.src} is not root-relative`).toBe(true)
      expect(Object.keys(COPIES), `manifest names ${icon.src}`).toContain(icon.src.slice(1))
    }
  })
})

// workflowCanvasVars.test.ts fails when the workflow canvas's palette rule in
// session.css sets a variable the canvas library never reads, or when its
// dot grid and fill drift from the reference mockups' .wfcanvas. Both
// happened: the dot color was set under a name no version of the library
// reads, so the grid kept the library's own grey, and the library's major 13
// gave the canvas a #141414 fill of its own in the dark theme, where the
// mockups show the panel's --surface through it.
import { readFileSync } from 'node:fs'

import { describe, expect, it } from 'vitest'

const session = readFileSync(new URL('../session.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const library = readFileSync(new URL('../../../node_modules/@xyflow/react/dist/style.css', import.meta.url), 'utf8')
const mockups = readFileSync(new URL('../../../../docs/design/mockups.html', import.meta.url), 'utf8')

// declarations returns every custom property the first rule for selector
// declares in css, with its value, whitespace collapsed.
function declarations(css: string, selector: string): Map<string, string> {
  const start = css.indexOf(`${selector} {`)
  if (start < 0) throw new Error(`no rule for ${selector}`)
  const body = css.slice(css.indexOf('{', start) + 1, css.indexOf('}', start))
  const out = new Map<string, string>()
  for (const m of body.matchAll(/(--[\w-]+)\s*:\s*([^;]+);/g)) out.set(m[1], m[2].replace(/\s+/g, ' ').trim())
  return out
}

const canvas = declarations(session, '.react-flow.wfcanvas-wrap')

describe('the workflow canvas palette rule', () => {
  it('sets only variables the canvas library reads', () => {
    const unread = [...canvas.keys()].filter((name) => !library.includes(`var(${name},`) && !library.includes(`var(${name})`))
    expect([...canvas.keys()].length).toBeGreaterThan(0)
    expect(unread).toEqual([])
  })

  it('gives the canvas no fill of its own, as the mockups draw it', () => {
    expect(canvas.get('--xy-background-color')).toBe('transparent')
  })

  it('draws the dot grid in the color of the mockups', () => {
    const grid = /\.wfcanvas\{[^}]*background-image:\s*radial-gradient\((color-mix\(.*?\))\s+1px/.exec(mockups)
    expect(grid).not.toBeNull()
    const normalize = (v: string) => v.replace(/\s+/g, '').toLowerCase()
    expect(normalize(canvas.get('--xy-background-pattern-color') ?? '')).toBe(normalize(grid![1]))
  })
})

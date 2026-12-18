// statePanelLayout.test.ts -- the state panel's halves sit side by side
// from a centre column of 760px and stack below it (mockups decisions 67
// and 70; a default, docs/DECISIONS.md). The panel spans the centre
// column, so the rule is a container query on the panel's own width: this
// test reads it in session.css, and the rendered view is measured at 1440
// and 1280px in the pull request that built it.
import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

const css = readFileSync(new URL('../session.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

/** The declarations of the first rule whose selector is exactly `selector` in `block`. */
function rule(block: string, selector: string): string | null {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  return new RegExp(`(?:^|[}\\s])${escaped}\\s*\\{([^}]*)\\}`).exec(block)?.[1] ?? null
}

describe('the state panel stacks under a 760px centre column, side by side from it', () => {
  it('the panel is a size container on its inline axis', () => {
    expect(rule(css, '.spanel')).toMatch(/container:\s*spanel\s*\/\s*inline-size/)
  })

  it('stacks its halves by default', () => {
    expect(rule(css, '.sp')).toMatch(/grid-template-columns:\s*minmax\(0,\s*1fr\);/)
  })

  // MUTATION TEST: change the query to 700px and re-run -- this fails.
  it('sets them side by side from 760px of its own width', () => {
    const query = /@container\s+spanel\s*\(min-width:\s*(\d+)px\)\s*\{([\s\S]*?\})\s*\}/.exec(css)
    expect(query?.[1]).toBe('760')
    expect(rule(query?.[2] ?? '', '.sp')).toMatch(/grid-template-columns:\s*minmax\(0,\s*1fr\)\s+minmax\(0,\s*1fr\)/)
  })

  it('keeps the centre track from growing past the window: minmax(0, 1fr) between the 268px list and the 272px rail', () => {
    expect(rule(css, '.app')).toMatch(/grid-template-columns:\s*268px\s+minmax\(0,\s*1fr\)\s+272px/)
  })
})

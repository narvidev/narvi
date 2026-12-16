// classRules.test.ts fails when a component renders a class that no
// stylesheet under web/src defines. Such a class falls back to the
// browser's defaults without a sound: the analytics charts once drew every
// day as a full-width stripe and the Run history rail as native grey
// buttons, because .cols, .hbar and .linklike had no rule. It reads every
// static className="..." in the app's .tsx files and every class selector
// in the .css files; a class built at runtime (a template literal, a
// ternary) is out of its reach.
import { readdirSync, readFileSync } from 'node:fs'

import { describe, expect, it } from 'vitest'

const srcDir = new URL('../../', import.meta.url)

// Classes rendered with no rule when this test was written. They are
// wrappers or test hooks today; whether each needs a rule is still open.
// A new unstyled class must be added here on purpose, never by accident.
const KNOWN_UNSTYLED = ['modelcell', 'modelform', 'tool-block', 'turn-block']

const files = (readdirSync(srcDir, { recursive: true }) as string[]).filter((f) => !f.split(/[\\/]/).includes('__tests__'))
const read = (f: string) => readFileSync(new URL(f, srcDir), 'utf8')

const defined = new Set<string>()
for (const f of files.filter((f) => f.endsWith('.css'))) {
  const css = read(f).replace(/\/\*[\s\S]*?\*\//g, '')
  for (const m of css.matchAll(/\.(-?[_a-zA-Z][\w-]*)/g)) defined.add(m[1])
}

// Each rendered class, with the files that render it.
const rendered = new Map<string, Set<string>>()
for (const f of files.filter((f) => f.endsWith('.tsx'))) {
  for (const m of read(f).matchAll(/className="([^"]*)"/g)) {
    for (const c of m[1].split(/\s+/).filter(Boolean)) {
      if (!rendered.has(c)) rendered.set(c, new Set())
      rendered.get(c)!.add(f)
    }
  }
}

describe('every class a component renders has a stylesheet rule', () => {
  it('reads the app', () => {
    expect(defined.size).toBeGreaterThan(100)
    expect(rendered.size).toBeGreaterThan(100)
  })

  it('no rendered class is missing a rule, apart from the known list', () => {
    const missing = [...rendered]
      .filter(([c]) => !defined.has(c) && !KNOWN_UNSTYLED.includes(c))
      .map(([c, where]) => `.${c} (${[...where].join(', ')})`)
    expect(missing, 'rendered with no rule under web/src: add the rule, or list the class in KNOWN_UNSTYLED with the reason').toEqual([])
  })

  it.each(KNOWN_UNSTYLED)('the known unstyled class %s is still rendered and still has no rule', (c) => {
    expect(rendered.has(c), `${c} is no longer rendered: drop it from KNOWN_UNSTYLED`).toBe(true)
    expect(defined.has(c), `${c} now has a rule: drop it from KNOWN_UNSTYLED`).toBe(false)
  })
})

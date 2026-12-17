// tokens.test.ts fails when tokens.css and the reference mockups disagree on
// a color. tokens.css copies its four theme blocks from the four blocks of
// docs/design/mockups.html (the default, the prefers-color-scheme one and
// the two explicit data-theme ones), and §12 has the web match the mockups
// at screenshot level: a value changed on one side only would make the
// web trail its spec without a sound. It extracts every declaration of
// each block on both sides and compares them in order, block by block,
// with case, whitespace, quotes and leading zeros normalized, since the
// two files differ only in formatting.
import { readdirSync, readFileSync } from 'node:fs'

import { describe, expect, it } from 'vitest'

const tokens = readFileSync(new URL('../tokens.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
const mockups = readFileSync(new URL('../../../../docs/design/mockups.html', import.meta.url), 'utf8')
const mockupStyle = mockups.slice(mockups.indexOf('<style>'), mockups.indexOf('</style>'))

// body returns the text between the brace that follows the first match of
// selector at or after from, and the brace that closes it, and where that
// block starts and ends in css.
function body(css: string, selector: RegExp, from = 0): { text: string; start: number; end: number } {
  const re = new RegExp(selector.source, 'g')
  re.lastIndex = from
  const m = re.exec(css)
  if (!m) throw new Error(`no block for ${selector}`)
  const open = css.indexOf('{', m.index + m[0].length - 1)
  let depth = 0
  for (let i = open; i < css.length; i++) {
    if (css[i] === '{') depth++
    else if (css[i] === '}' && --depth === 0) return { text: css.slice(open + 1, i), start: m.index, end: i + 1 }
  }
  throw new Error(`unclosed block for ${selector}`)
}

// The four blocks, in the order both files declare them: the default, the
// dark system default, then the two explicit overrides.
function blocks(css: string): Record<string, string> {
  const media = body(css, /@media\s*\(prefers-color-scheme:\s*dark\)\s*\{/)
  return {
    default: body(css, /:root\s*\{/).text,
    'prefers-color-scheme: dark': body(media.text, /:root\s*\{/).text,
    'data-theme light': body(css, /:root\[data-theme=["']light["']\]\s*\{/).text,
    'data-theme dark': body(css, /:root\[data-theme=["']dark["']\]\s*\{/).text,
  }
}

const normalize = (value: string) =>
  value
    .toLowerCase()
    .replace(/'/g, '"')
    .replace(/(^|[^\d.])0\./g, '$1.')
    .replace(/\s+/g, '')

function declarations(block: string): string[] {
  return block
    .split(';')
    .map((d) => d.trim())
    .filter(Boolean)
    .map((d) => {
      const colon = d.indexOf(':')
      return `${d.slice(0, colon).trim()}: ${normalize(d.slice(colon + 1))}`
    })
}

const ours = blocks(tokens)
const spec = blocks(mockupStyle)

// tokens.css with its four theme blocks cut out: what remains may declare
// the type, spacing and radius scales, never a theme variable again.
function outsideTheBlocks(css: string): string {
  const cuts = [
    body(css, /@media\s*\(prefers-color-scheme:\s*dark\)\s*\{/),
    body(css, /:root\s*\{/),
    body(css, /:root\[data-theme=["']light["']\]\s*\{/),
    body(css, /:root\[data-theme=["']dark["']\]\s*\{/),
  ].sort((a, b) => b.start - a.start)
  let rest = css
  for (const c of cuts) rest = rest.slice(0, c.start) + rest.slice(c.end)
  return rest
}
const themeNames = new Set(declarations(spec.default).map((d) => d.slice(0, d.indexOf(':'))))
const declaredNames = (css: string) => [...css.matchAll(/(--[\w-]+)\s*:/g)].map((m) => m[1])
const srcDir = new URL('../../', import.meta.url)
const otherSheets = (readdirSync(srcDir, { recursive: true }) as string[]).filter((f) => f.endsWith('.css') && !f.endsWith('tokens.css'))

describe('tokens.css holds the mockups theme blocks, value for value', () => {
  it('reads both files', () => {
    expect(declarations(spec.default).length).toBeGreaterThan(15)
    expect(declarations(ours.default).length).toBeGreaterThan(15)
  })

  it.each(Object.keys(spec))('the %s block matches the mockups', (name) => {
    expect(declarations(ours[name])).toEqual(declarations(spec[name]))
  })

  it('declares no theme variable anywhere else: not again in tokens.css, not in any other stylesheet', () => {
    expect(otherSheets.length).toBeGreaterThan(3)
    const redeclared = [
      ...declaredNames(outsideTheBlocks(tokens)).filter((n) => themeNames.has(n)).map((n) => `tokens.css: ${n}`),
      ...otherSheets.flatMap((f) =>
        declaredNames(readFileSync(new URL(f, srcDir), 'utf8').replace(/\/\*[\s\S]*?\*\//g, ''))
          .filter((n) => themeNames.has(n))
          .map((n) => `${f}: ${n}`),
      ),
    ]
    expect(redeclared, 'a theme variable declared outside the four blocks overrides the mockups value').toEqual([])
  })

  it('declares the two explicit themes identically to the default and the dark system default', () => {
    expect(declarations(ours['data-theme light'])).toEqual(declarations(ours.default).filter((d) => !/^--(mono|sans):/.test(d)))
    expect(declarations(ours['data-theme dark'])).toEqual(declarations(ours['prefers-color-scheme: dark']))
  })
})

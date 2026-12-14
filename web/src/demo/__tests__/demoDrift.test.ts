// What the demo copies from elsewhere stays a copy: demo.html is
// index.html but for its title, its entry script and its own comment, and
// each role row the demo enforces (../authz.ts) is the server's row in
// internal/domain/authz/authorize.go, read from the Go source itself.
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { describe, expect, it } from 'vitest'

import { DEMO_AUTHZ_MATRIX } from '../authz'

const here = path.dirname(fileURLToPath(import.meta.url))
const webRoot = path.resolve(here, '../../..')
const repoRoot = path.resolve(webRoot, '..')

describe('demo.html', () => {
  it('is index.html with only its title, its entry script and its comment changed', () => {
    const index = readFileSync(path.join(webRoot, 'index.html'), 'utf8')
    const demo = readFileSync(path.join(webRoot, 'demo.html'), 'utf8')
      .replace(/ {4}<!-- The demo entry[\s\S]*?-->\n/, '')
      .replace('<title>Narvi (demo)</title>', '<title>Narvi</title>')
      .replace('src="/src/demo/main.tsx"', 'src="/src/main.tsx"')
    expect(demo).toBe(index)
  })
})

describe('the demo role matrix', () => {
  const actionGo = readFileSync(path.join(repoRoot, 'internal/domain/authz/action.go'), 'utf8')
  const authorizeGo = readFileSync(path.join(repoRoot, 'internal/domain/authz/authorize.go'), 'utf8')

  /** Go constant name -> the action string it stands for, e.g. ActionPromptSession -> prompt_session. */
  const constants = new Map([...actionGo.matchAll(/\b(Action\w+)\s+Action\s*=\s*"(\w+)"/g)].map((m) => [m[2] ?? '', m[1] ?? '']))
  const roles = (list: string | undefined) => (list ?? '').split(',').map((r) => r.trim().replace(/^Role/, '').toLowerCase()).filter((r) => r !== '')

  it.each(Object.entries(DEMO_AUTHZ_MATRIX))('%s matches the server row', (action, demoRow) => {
    const constant = constants.get(action)
    expect(constant, `no Go constant for ${action}`).toBeDefined()
    const row = new RegExp(`\\b${constant}:\\s*\\{allow: roles\\(([^)]*)\\)(?:, allowIfOwned: roles\\(([^)]*)\\))?\\}`).exec(authorizeGo)
    expect(row, `no matrix row for ${constant}`).not.toBeNull()
    expect({ allow: roles(row?.[1]), allowIfOwned: roles(row?.[2]) }).toEqual({ allow: [...demoRow.allow], allowIfOwned: [...demoRow.allowIfOwned] })
  })
})

// What the demo copies from elsewhere stays a copy: demo.html is
// index.html but for its title, its entry script and its own comment, and
// each role row the demo enforces (../authz.ts) is the server's row in
// internal/domain/authz/authorize.go, read from the Go source itself.
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { describe, expect, it } from 'vitest'

import { DEMO_AUTHZ_MATRIX } from '../authz'
import { seedInbox, UNMET_REASONS } from '../inbox'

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

describe('the demo sandbox fingerprint', () => {
  // What a stamped build and a digest-pinned gen report (technical plan
  // §5.3): the agent's version is a commit the image build's NARVI_COMMIT
  // accepts, and the image digest one SESSION_CONFIG's imageDigest accepts,
  // each read from its own source.
  const script = readFileSync(path.join(webRoot, 'src/demo/script.ts'), 'utf8')
  const constant = (name: string) => new RegExp(`const ${name} = '([^']*)'`).exec(script)?.[1]

  it('names a commit the image build would stamp', () => {
    const dockerfile = readFileSync(path.join(repoRoot, 'deploy/sandbox-image/Dockerfile'), 'utf8')
    // The builder stage refuses a character outside its set, then a length outside its bounds.
    const check = /case "\$NARVI_COMMIT" in \*\[!([^\]]+)\]\*\) false ;; esac[\s\S]*?-ge (\d+) \][\s\S]*?-le (\d+) \]/.exec(dockerfile)
    expect(check, 'the builder stage checks NARVI_COMMIT by its characters and its length').not.toBeNull()
    const [, chars, min, max] = check ?? []
    expect(constant('AGENT_VERSION')).toMatch(new RegExp(`^[${chars ?? ''}]{${min ?? '1'},${max ?? '0'}}$`))
    expect(constant('AGENT_VERSION')).not.toBe('dev')
  })

  it('names a digest SESSION_CONFIG would state', () => {
    const schema = JSON.parse(readFileSync(path.join(repoRoot, 'contracts/session-config/v1/session-config.schema.json'), 'utf8')) as {
      $defs: { SessionConfig: { properties: { imageDigest: { pattern: string } } } }
    }
    expect(constant('IMAGE_DIGEST')).toMatch(new RegExp(schema.$defs.SessionConfig.properties.imageDigest.pattern))
  })
})

describe("the demo inbox's unmet criteria", () => {
  // Every sentence the demo lists is one the server writes: a Reason
  // constant of the merge assessment (internal/domain/autoapproval), read
  // from the Go source.
  const reasons = new Set(
    ['assess.go', 'eligibility.go']
      .map((file) => readFileSync(path.join(repoRoot, 'internal/domain/autoapproval', file), 'utf8'))
      .flatMap((src) => [...src.matchAll(/\bReason\w*\s+Reason\s*=\s*"((?:[^"\\]|\\.)*)"/g)].map((m) => m[1] ?? '')),
  )

  it.each(Object.entries(UNMET_REASONS))('%s is a sentence the server writes', (_name, reason) => {
    expect(reasons.has(reason), reason).toBe(true)
  })

  it('lists only those sentences, on every row and wherever a row moves', () => {
    const listed = seedInbox().flatMap((row) => [...(row.item.unmetCriteria ?? []), ...(row.movedSinceRead?.unmetCriteria ?? [])])
    expect(listed.length).toBeGreaterThan(0)
    for (const entry of listed) expect(Object.values(UNMET_REASONS), entry.reason).toContain(entry.reason)
  })
})

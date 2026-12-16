// Screens show an id by its first eight characters (an environment in
// Settings, a scope target, an automation's invocation), so two fixtures
// sharing those eight would read as one. Every UUID written in the demo's
// fixtures is distinct within its first eight characters, and so is every
// invocation id the backend derives from them.
import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

import { describe, expect, it } from 'vitest'

import * as endpoints from '../../api/endpoints'
import { startDemo } from './harness'

const demoDir = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..')
const UUID = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/g

/** sharedPrefixes groups distinct ids by their first eight characters and keeps the groups of more than one. */
function sharedPrefixes(ids: Iterable<string>): Record<string, string[]> {
  const groups = new Map<string, Set<string>>()
  for (const id of ids) groups.set(id.slice(0, 8), (groups.get(id.slice(0, 8)) ?? new Set()).add(id))
  return Object.fromEntries([...groups].filter(([, g]) => g.size > 1).map(([prefix, g]) => [prefix, [...g].sort()]))
}

describe('demo fixture ids', () => {
  it('never share their first eight characters', () => {
    const files = readdirSync(demoDir).filter((f) => /\.tsx?$/.test(f))
    const ids = files.flatMap((f) => readFileSync(path.join(demoDir, f), 'utf8').match(UUID) ?? [])
    expect(ids.length).toBeGreaterThan(50)
    expect(sharedPrefixes(ids)).toEqual({})
  })

  it('derive invocation ids that never share their first eight characters either', async () => {
    const demo = startDemo('admin')
    try {
      const automations = (await endpoints.listAutomations()).automations
      const invocations = (await Promise.all(automations.map((a) => endpoints.listAutomationInvocations(a.id)))).flatMap((r) => r.invocations)
      expect(invocations.length).toBeGreaterThan(1)
      expect(sharedPrefixes([...invocations.map((i) => i.id), ...automations.map((a) => a.id)])).toEqual({})
    } finally {
      demo.restore()
    }
  })
})

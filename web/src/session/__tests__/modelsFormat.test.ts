// modelsFormat.test.ts -- the two provider lists Settings offers, held to
// pi's generated catalogue (internal/app/modelcatalog/snapshot.json), which
// the server derives its own from: a key form offering a provider pi takes
// no key for, or an add form offering one the server refuses, would fail
// only once submitted.
import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'

import { ADDED_MODEL_PROVIDERS } from '../modelsFormat'
import { CREDENTIAL_PROVIDERS } from '../settingsFormat'

/** A provider of the catalogue: the variables pi reads its key from, absent for one it takes no key for (openai-codex, the ChatGPT link), and the one API pi serves its models through, null when they use two. */
interface CatalogueProvider {
  id: string
  api: string | null
  keyEnvNames?: string[]
}

const catalogue = (
  JSON.parse(readFileSync(new URL('../../../../internal/app/modelcatalog/snapshot.json', import.meta.url), 'utf8')) as { providers: CatalogueProvider[] }
).providers
const keyed = catalogue.filter((p) => (p.keyEnvNames ?? []).length > 0)

describe("the providers offered, against pi's generated catalogue", () => {
  it('reads a catalogue holding providers of each sort', () => {
    expect(keyed.length).toBeGreaterThan(0)
    expect(keyed.length).toBeLessThan(catalogue.length)
    expect(keyed.some((p) => p.api === null)).toBe(true)
  })

  it('takes a key for every provider pi takes one for, and for no other', () => {
    expect([...CREDENTIAL_PROVIDERS].sort()).toEqual(keyed.map((p) => p.id).sort())
  })

  it('adds a model under every one of them served through one API, and under no other', () => {
    expect([...ADDED_MODEL_PROVIDERS].sort()).toEqual(
      keyed
        .filter((p) => p.api !== null)
        .map((p) => p.id)
        .sort(),
    )
  })
})

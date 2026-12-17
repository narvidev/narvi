import { afterEach, describe, expect, it, vi } from 'vitest'

import type { MergeCriterion } from '@narvi/contracts/rest-dtos'
import { listDecisionInbox, mergePullRequest } from '../endpoints'
import { ApiError } from '../http'

afterEach(() => {
  vi.unstubAllGlobals()
})

function respondWith(body: unknown, status: number): void {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })),
  )
}

// MergeCriterion's criterion and kind are open enums (contracts/manifest.json's
// openEnums): a server newer than this bundle can send a criterion or a kind
// the generated union does not name. The read path must hand such an entry
// through as it arrived, its reason intact, so a later renderer can show it
// by its reason; it must never fail the whole inbox.
const unknownEntry = {
  criterion: 'unresolved_conversations',
  kind: 'held',
  subject: null,
  reason: 'a review conversation is still open',
  waived: false,
}

describe('unmetCriteria on the wire', () => {
  it('decodes an inbox row whose list carries a criterion and a kind this bundle does not know', async () => {
    respondWith(
      {
        items: [
          {
            kind: 'needs_review',
            title: 'a pull request',
            prNumber: 42,
            unmetCriteria: [{ criterion: 'ci', kind: 'waiting', subject: null, reason: 'CI is still running at the current head', waived: false }, unknownEntry],
          },
        ],
      },
      200,
    )

    const inbox = await listDecisionInbox()
    const list: MergeCriterion[] = inbox.items[0].unmetCriteria ?? []
    expect(list).toHaveLength(2)
    expect(list[1]).toEqual(unknownEntry)
  })

  it('keeps the 409 list on the ApiError body, beside its text', async () => {
    const error = 'this pull request does not meet the merge criteria: a review conversation is still open'
    respondWith({ error, unmetCriteria: [unknownEntry] }, 409)

    const refused = await mergePullRequest({ repoFullName: 'acme/widgets', prNumber: 42 }).catch((e: unknown) => e)
    expect(refused).toBeInstanceOf(ApiError)
    expect((refused as ApiError).status).toBe(409)
    expect((refused as ApiError).message).toBe(error)
    expect((refused as ApiError).body).toEqual({ error, unmetCriteria: [unknownEntry] })
  })
})

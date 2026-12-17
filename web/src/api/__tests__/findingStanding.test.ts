import { afterEach, describe, expect, it, vi } from 'vitest'

import type { ReviewReadoutFinding } from '@narvi/contracts/rest-dtos'
import { getReviewReadout, listDecisionInbox } from '../endpoints'

afterEach(() => {
  vi.unstubAllGlobals()
})

function respondWith(body: unknown, status: number): void {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } })),
  )
}

// ReviewReadoutFinding.standing and FindingCouldNotRead.kind are open enums
// (contracts/manifest.json's openEnums): a server newer than this bundle can
// send a standing or a kind the generated union does not name. The read path
// hands such a finding through as it arrived; it never fails the readout.
const unknownFinding = {
  identityHash: 'h1',
  sentinelKind: null,
  severity: 'high',
  filePath: 'internal/retry/retry.go',
  line: 12,
  description: 'Retries a non-idempotent call.',
  suggestedFix: null,
  status: 'open',
  rebuttalText: null,
  startLine: 12,
  endLine: 12,
  source: 'primary',
  additionCheck: null,
  standing: 'held_for_a_later_reason',
  couldNotRead: { kind: 'generated_code', reference: 'gen/api.pb.go' },
}

describe('a finding standing and its could-not-read field on the wire', () => {
  it('decodes a readout finding whose standing and kind this bundle does not know', async () => {
    respondWith({ repoFullName: 'acme/widgets', prNumber: 7, findings: [unknownFinding], history: [] }, 200)

    const readout = await getReviewReadout('s1')
    const finding: ReviewReadoutFinding = readout.findings[0]
    expect(finding).toEqual(unknownFinding)
  })

  it('decodes an inbox row carrying couldNotReadFindings beside findings', async () => {
    respondWith({ items: [{ kind: 'needs_review', title: 'a pull request', prNumber: 42, findings: 0, couldNotReadFindings: 2 }] }, 200)

    const inbox = await listDecisionInbox()
    expect(inbox.items[0].findings).toBe(0)
    expect(inbox.items[0].couldNotReadFindings).toBe(2)
  })
})

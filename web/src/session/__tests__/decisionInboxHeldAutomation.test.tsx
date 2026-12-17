// decisionInboxHeldAutomation.test.tsx -- a held automation's row in the
// decision inbox (technical plan §45.3: DecisionInboxItem.heldModelId). An
// automation can be auto-paused and held at once, so an administrator's
// queue can list two needs_attention rows with the same automationId: the
// held one is keyed apart and rendered as held (the model, why, a link to
// Settings → Models), never as "Auto-paused" with a Resume button, and the
// auto-paused one keeps its Resume.
import { createElement, type ReactNode } from 'react'
import { describe, expect, it, vi } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { DecisionInboxItem, ListDecisionInboxResponse, Member } from '@narvi/contracts/rest-dtos'

import { authQueryKeys, decisionInboxQueryKeys } from '../../api/queryKeys'
import { DecisionInboxRow, DecisionInboxView } from '../DecisionInboxView'
import { heldInboxText, isHeldAutomation, rowKeyFor } from '../decisionInboxFormat'

// Links render as anchors naming their target and search, as a static render has no router.
vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  return { ...actual, Link: ({ children, to, search }: { children?: ReactNode; to?: string; search?: object }) => createElement('a', { 'data-to': to, 'data-search': JSON.stringify(search ?? null) }, children) }
})

const AUTOMATION_ID = 'c2b8f4d0-6a3e-4b1f-9eba-3f4a5b6c7d33'

function item(overrides: Partial<DecisionInboxItem>): DecisionInboxItem {
  return {
    kind: 'needs_attention',
    heldByFreeze: false,
    heldModelId: null,
    heldReason: null,
    title: 'Nightly flaky-test sweep',
    enteredQueueAt: '2026-12-15T10:00:00Z',
    ageSeconds: 7200,
    stale: false,
    repoFullName: null,
    prNumber: null,
    htmlUrl: null,
    headSha: null,
    provenanceKind: null,
    provenanceRepoFullName: null,
    provenancePattern: null,
    riskLabel: null,
    ciGreen: null,
    findings: null,
    isHandoff: null,
    hasApprovingReview: null,
    hasChangesRequested: null,
    verdictId: null,
    acceptanceId: null,
    acceptanceJustification: null,
    acceptanceMergeable: null,
    acceptanceMergeBlockedReason: null,
    acceptedAt: null,
    acceptedBy: null,
    isRelease: null,
    manifestFindingsCount: null,
    manifestCoveragePartial: null,
    aggregateReviewTriggered: null,
    planId: null,
    planCutKept: null,
    planCutTotal: null,
    sessionId: null,
    failureReason: null,
    automationId: AUTOMATION_ID,
    artifactSummary: null,
    outboxId: null,
    outboxKind: null,
    lastError: null,
    ...overrides,
  }
}

const PAUSED = item({ artifactSummary: 'Failed: 1/1 target failed (narvi); 0 succeeded.', enteredQueueAt: '2026-12-14T10:00:00Z' })
const HELD = item({ heldModelId: 'anthropic/claude-next-2', heldReason: 'awaiting_confirmation' })

const ADMIN: Member = { id: 'a3f1c2d4-1b2c-4d3e-8f40-5a6b7c8d9e01', email: 'maya@acme.example', displayName: 'Maya', role: 'admin', disabled: false, createdAt: '2026-01-01T00:00:00Z', identities: [] }
const MEMBER: Member = { ...ADMIN, id: 'c5f3e4d6-3d4e-4f5a-8b62-7c8d9e0f1a03', email: 'priya@acme.example', displayName: 'Priya', role: 'member' }

/** renderQueue renders the whole home view for me over a queue holding items, as GET /api/decision-inbox answered it. */
function renderQueue(me: Member, items: DecisionInboxItem[]): string {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(authQueryKeys.me(), me)
  const response: ListDecisionInboxResponse = {
    items,
    autonomyFreeze: { frozen: false, frozenAt: null, frozenByUserId: null, frozenByDisplayName: null, reason: null },
    autonomyFreezeUnread: false,
    heldWorkflowAdvances: [],
    heldWorkflowAdvancesTotal: 0,
    scmAsOf: '2026-12-15T11:58:00Z',
    scmFetchFailed: false,
    requiredChecksNotRead: false,
    decisionLatencyMedianSeconds: null,
    decisionLatencySampleSize: 0,
    decisionLatencyComputed: false,
  }
  client.setQueryData(decisionInboxQueryKeys.list(), response)
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <DecisionInboxView />
    </QueryClientProvider>,
  )
}

function renderRow(row: DecisionInboxItem): string {
  return renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <DecisionInboxRow item={row} canMerge={false} />
    </QueryClientProvider>,
  )
}

describe('a held automation row', () => {
  it('is keyed apart from the same automation auto-paused', () => {
    expect(rowKeyFor(PAUSED)).toBe(`automation:${AUTOMATION_ID}`)
    expect(rowKeyFor(HELD)).toBe(`automation-held:${AUTOMATION_ID}`)
    expect([isHeldAutomation(HELD), isHeldAutomation(PAUSED)]).toEqual([true, false])
  })

  it('reads as held: the model and why, a link to Settings → Models, and no Resume', () => {
    const html = renderRow(HELD)
    expect(html).toContain('held · model not active')
    expect(html).toContain('Its launches wait, with no run and no strike, until anthropic/claude-next-2 is active: awaiting confirmation. They start once it is, the oldest first.')
    expect(html).toContain('data-to="/settings" data-search="{&quot;tab&quot;:&quot;models&quot;}"')
    expect(html).not.toContain('auto-paused')
    expect(html).not.toContain('Auto-paused after')
    expect(html).not.toContain('>Resume</button>')
  })

  it('keeps the auto-paused row as it was: the chip, the strikes, and Resume', () => {
    const html = renderRow(PAUSED)
    expect(html).toContain('auto-paused')
    expect(html).toContain('Auto-paused after 3 consecutive failed invocations.')
    expect(html).toContain('>Resume</button>')
    expect(html).not.toContain('held · model not active')
  })

  it('names a reason this client predates as the server wrote it', () => {
    expect(heldInboxText({ heldModelId: 'openai/gpt-next', heldReason: 'provider_sunset' })).toContain('until openai/gpt-next is active: provider sunset.')
  })
})

describe('both rows of one automation, together in the queue', () => {
  it('lists the auto-paused row and the held row, each as itself', () => {
    const html = renderQueue(ADMIN, [PAUSED, HELD])
    expect(html.split('Nightly flaky-test sweep').length - 1).toBe(2)
    expect(html.split('>Resume</button>').length - 1).toBe(1)
    expect(html).toContain('Auto-paused after 3 consecutive failed invocations.')
    expect(html).toContain('until anthropic/claude-next-2 is active: awaiting confirmation')
    expect(html.indexOf('Auto-paused after')).toBeLessThan(html.indexOf('until anthropic/claude-next-2 is active'))
  })
})

// The server shows a held automation's row to its creator whatever their
// role (decisioninbox.Build): the section must show it to them too, and
// never an empty section to a member with nothing in it.
describe('Needs attention for a member', () => {
  it('shows the section and the held row to the member who created the automation, with no Resume', () => {
    const html = renderQueue(MEMBER, [HELD])
    expect(html).toContain('Needs attention')
    expect(html).toContain('until anthropic/claude-next-2 is active: awaiting confirmation')
    expect(html).toContain('Settings › Models')
    expect(html).not.toContain('>Resume</button>')
  })

  it('shows a member with no such row no Needs attention section at all', () => {
    const html = renderQueue(MEMBER, [])
    expect(html).toContain('Ready to merge')
    expect(html).not.toContain('Needs attention')
  })

  it('shows an administrator the section even when it is empty', () => {
    expect(renderQueue(ADMIN, [])).toContain('Needs attention')
  })
})

// Mockups decision 65: one filled button per area. The queue's first row,
// in the order its sections render, carries its action filled; every other
// row's is secondary.
describe('the queue fills only its first row\'s action', () => {
  it('the first row carries Resume filled, the next one secondary', () => {
    const second = item({ automationId: 'd3c9a5e1-7b4f-4c2a-8fcb-4a5b6c7d8e44', title: 'Weekly changelog draft' })
    const html = renderQueue(ADMIN, [PAUSED, second])
    expect(html.match(/>Resume<\/button>/g)).toHaveLength(2)
    expect(html.match(/class="btn primary"[^>]*>Resume</g)).toHaveLength(1)
    expect(html.indexOf('class="btn primary"')).toBeLessThan(html.indexOf('Weekly changelog draft'))
  })

  it('the first row is the first section\'s, not the first item the server sent', () => {
    const pr = item({ kind: 'ready_to_merge', automationId: null, repoFullName: 'acme/widgets', prNumber: 7, htmlUrl: 'https://github.com/acme/widgets/pull/7', title: 'A PR', ciGreen: true, hasApprovingReview: true, hasChangesRequested: false, findings: 0, isHandoff: false })
    const html = renderQueue(ADMIN, [PAUSED, pr])
    expect(html).toMatch(/class="btn primary"[^>]*>Merge</)
    expect(html).toMatch(/class="btn"[^>]*>Resume</)
    expect(html.match(/class="btn primary"/g)).toHaveLength(1)
  })
})

// resumeExplanation.test.tsx -- what the failed turn's card and the
// decision inbox's failed-session row say Resume does. Resume sends a new
// turn, which runs on the session's sandbox while that sandbox can take it
// and on a new one otherwise: a turn its first dispatch's generation ran to
// its deadline leaves that sandbox live (retireGenOfResentTurn,
// internal/app/sessionactor/timerfired.go), and a stop the agent confirmed
// within its grace keeps it too (technical plan §3.3). So neither promises
// a fresh sandbox, whatever the reason the turn ended.
import { describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type * as ReactRouter from '@tanstack/react-router'

import type { DecisionInboxItem } from '@narvi/contracts/rest-dtos'

import type { EventEnvelope } from '../../ws/types'
import { DecisionInboxRow } from '../DecisionInboxView'
import { RESUME_EXPLANATION, Timeline } from '../Timeline'
import { buildTimelineModel } from '../timelineModel'

// The reader may resume (sessionRights.ts's prompt): the card offers Resume.
const RESUME_OFFERED = { allowed: true, who: null }

vi.mock('@tanstack/react-router', async (importOriginal) => {
  const actual = await importOriginal<typeof ReactRouter>()
  const { createElement } = await import('react')
  return { ...actual, Link: ({ children }: { children?: ReactNode }) => createElement('a', null, children) }
})

function render(node: ReactNode): string {
  return renderToStaticMarkup(<QueryClientProvider client={new QueryClient()}>{node}</QueryClientProvider>)
}

function endedTurn(outcome: 'failed' | 'cancelled', reason: string | null): EventEnvelope[] {
  return [
    { id: 1, type: 'tool_call', payload: { messageId: 'm1', callId: 'c1', toolName: 'Read', input: {} }, createdAt: '2026-12-18T10:00:00Z' },
    { id: 2, type: 'execution_complete', payload: { messageId: 'm2', outcome, reason }, createdAt: '2026-12-18T10:00:05Z' },
  ]
}

const escaped = (text: string) => text.replace(/'/g, '&#x27;')

describe('the failed turn card -- what Resume does, for every reason', () => {
  // MUTATION TEST: put back "resuming replays the same conversation on a
  // fresh sandbox" in FailureCard and re-run -- every case fails.
  it.each([
    ['failed', 'timeout'],
    ['failed', 'never_started'],
    ['failed', 'failed'],
    ['failed', 'heartbeat_silence'],
    ['failed', null],
    ['cancelled', 'cancelled'],
  ] as const)('a %s turn (reason %s) says Resume runs on the sandbox while it can take the turn, never a fresh one', (outcome, reason) => {
    const html = render(<Timeline sessionId="s1" turns={buildTimelineModel(endedTurn(outcome, reason)).turns} resume={RESUME_OFFERED} />)
    expect(html).toContain('Resume turn')
    expect(html).toContain(escaped(RESUME_EXPLANATION))
    expect(html).not.toContain('fresh sandbox')
  })

  it('says the sandbox is kept when it can take the turn, and a new one otherwise', () => {
    expect(RESUME_EXPLANATION).toContain("on the session's sandbox if it can still take the turn, on a new one otherwise")
    expect(RESUME_EXPLANATION).not.toMatch(/fresh|intact/)
  })
})

describe("the decision inbox's failed session row -- the same words", () => {
  const item: DecisionInboxItem = {
    kind: 'needs_attention',
    heldByFreeze: false,
    heldModelId: null,
    heldReason: null,
    title: 'A session',
    enteredQueueAt: '2026-12-18T10:00:00Z',
    ageSeconds: 60,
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
    sessionId: 's1',
    failureReason: 'timeout',
    automationId: null,
    artifactSummary: null,
    outboxId: null,
    outboxKind: null,
    lastError: null,
  }

  it('says what Resume does, never a fresh sandbox', () => {
    const html = render(<DecisionInboxRow item={item} canMerge={false} />)
    expect(html).toContain(escaped(RESUME_EXPLANATION))
    expect(html).not.toContain('fresh sandbox')
  })
})

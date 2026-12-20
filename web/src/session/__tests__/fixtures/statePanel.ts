// Fixtures for the state panel's tests: a status answer, a result answer,
// and a panel input, each with the fields a test does not name at a plain
// default.
import type { SessionActivity, SessionOutcome, SessionOutcomePullRequest, SessionOutcomeReview } from '@narvi/contracts/rest-dtos'

import { deriveSessionRights, reviewSessionKnowledge, type Reader } from '../../sessionRights'
import type { PanelInput } from '../../statePanelModel'

export const NOW = Date.parse('2026-12-18T14:40:00Z')
export const ANA = { userId: 'u-ana', displayName: 'Ana Ruiz' }
export const READERS = {
  creator: { id: 'u-ana', role: 'member' },
  otherMember: { id: 'u-kofi', role: 'member' },
  viewer: { id: 'u-lea', role: 'viewer' },
  maintainer: { id: 'u-sam', role: 'maintainer' },
  admin: { id: 'u-maya', role: 'admin' },
} as const satisfies Record<string, Reader>

export function activity(overrides: Partial<SessionActivity> = {}): SessionActivity {
  return {
    sessionId: 's1',
    activity: 'idle',
    settled: true,
    pendingTurns: 0,
    inFlightTurn: null,
    awaiting: null,
    escalation: null,
    lastRun: null,
    sandboxStatus: null,
    archived: false,
    suggestedDelaySeconds: 300,
    observedAt: '2026-12-18T14:40:00Z',
    ...overrides,
  }
}

export const ABSENT_REVIEW: SessionOutcomeReview = { state: 'absent', verdict: null, supersededVerdict: null, freshness: { state: 'not_applicable', reason: null } }

export function needsAPerson(freshness: SessionOutcomeReview['freshness']['state'] = 'current'): SessionOutcomeReview {
  return {
    state: 'assessed',
    verdict: {
      verdictId: 'v1',
      attemptId: null,
      headSha: 'c'.repeat(40),
      riskLevel: 'medium',
      shippable: 'needs_human',
      postedAt: '2026-12-18T14:25:00Z',
      context: { baseRef: 'main', baseSha: null, policyVersion: 1, ancestorChainLength: 0 },
    },
    supersededVerdict: null,
    freshness: { state: freshness, reason: null },
  }
}

export function pullRequest(overrides: Partial<SessionOutcomePullRequest> = {}): SessionOutcomePullRequest {
  return { repoFullName: 'acme/narvi', number: 1204, url: 'https://github.example/acme/narvi/pull/1204', createdAt: '2026-12-18T14:24:30Z', review: needsAPerson(), ...overrides }
}

export function outcome(overrides: Partial<SessionOutcome> = {}): SessionOutcome {
  return {
    sessionId: 's1',
    activity: 'finished',
    lastRun: null,
    reviewScope: 'none',
    pullRequests: [],
    excludedPullRequests: [],
    reviewedPullRequest: null,
    suggestedDelaySeconds: 300,
    ...overrides,
  }
}

export const REVIEWED = { repoFullName: 'acme/narvi', number: 1300, review: ABSENT_REVIEW }

/** panelInput is the panel's input for `status`, read by `reader` on Ana's session, its rights derived from the result read as they are in the view. */
export function panelInput(status: PanelInput['status'], options: { reader?: Reader | null; result?: PanelInput['result']; creator?: typeof ANA | null; extra?: Partial<PanelInput> } = {}): PanelInput {
  const reader = options.reader === undefined ? READERS.creator : options.reader
  const result = options.result ?? { state: 'answered', outcome: outcome() }
  const creator = options.creator === undefined ? ANA : options.creator
  const review = reviewSessionKnowledge(result)
  return {
    historyLoaded: true,
    historyFailed: false,
    eventCount: 412,
    status,
    result,
    reader,
    creatorName: creator?.displayName ?? null,
    rights: deriveSessionRights(reader, creator, review),
    review,
    turnRank: (id) => ({ t1: 1, t2: 2, t3: 3, t4: 4 })[id] ?? null,
    oldestPending: null,
    log: { openTurn: null, lastEvent: { type: 'token', at: '2026-12-18T14:39:55Z' }, bootPhases: [] },
    plan: null,
    build: { modelId: null, effort: null },
    quiet: { stale: false, sinceMs: Date.parse('2026-12-18T14:39:55Z') },
    nowMs: NOW,
    ...options.extra,
  }
}

/** A turn running with no event for 4 min, read by the member who started a session that reviews nothing: the panel offers Stop session. */
export const QUIET_FOR_PANEL: PanelInput = panelInput(
  { state: 'answered', activity: activity({ activity: 'running', settled: false, inFlightTurn: { turnId: 't3', state: 'processing', dispatchedAt: '2026-12-18T14:31:00Z' }, suggestedDelaySeconds: 5 }) },
  { extra: { quiet: { stale: true, sinceMs: Date.parse('2026-12-18T14:36:00Z') }, log: { openTurn: { firstEventId: 1, calls: 1, openCall: null }, lastEvent: { type: 'token', at: '2026-12-18T14:36:00Z' }, bootPhases: [] } } },
)

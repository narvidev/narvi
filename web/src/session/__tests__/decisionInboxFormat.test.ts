import { describe, expect, it } from 'vitest'

import type { DecisionInboxItem } from '@narvi/contracts/rest-dtos'

import {
  canMergeDecisionInboxItem,
  canMergeIfRequiredChecksPass,
  canMergeViaAcceptance,
  formatAgeSeconds,
  formatDecisionLatencySeconds,
  hasAcceptedOverride,
  prChipData,
  findingCountsText,
  provenanceText,
  releaseChipData,
  rowKeyFor,
  rowKind,
  sectionBlurb,
  sectionTitle,
} from '../decisionInboxFormat'

function baseItem(overrides: Partial<DecisionInboxItem> = {}): DecisionInboxItem {
  return {
    kind: 'ready_to_merge',
    heldByFreeze: false,
    heldModelId: null,
    heldReason: null,
    title: 'A normal title',
    enteredQueueAt: '2026-08-20T00:00:00Z',
    ageSeconds: 3600,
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
    automationId: null,
    artifactSummary: null,
    outboxId: null,
    outboxKind: null,
    lastError: null,
    ...overrides,
  }
}

describe('rowKind -- derives the row-type tag from field presence, never from `kind`', () => {
  it('a PR row (repoFullName set, not a handoff) is "pr"', () => {
    expect(rowKind(baseItem({ repoFullName: 'acme/widgets', prNumber: 1, isHandoff: false }))).toBe('pr')
  })

  it('a handoff PR row (isHandoff=true) inside kind=awaiting_approval is "handoff", not "pr"', () => {
    expect(rowKind(baseItem({ kind: 'awaiting_approval', repoFullName: 'acme/widgets', prNumber: 1, isHandoff: true }))).toBe('handoff')
  })

  it('a release-cut PR row (isRelease=true) inside kind=needs_review is "release", not "pr"', () => {
    expect(rowKind(baseItem({ kind: 'needs_review', repoFullName: 'acme/rockets', prNumber: 5, isHandoff: false, isRelease: true }))).toBe('release')
  })

  it('isRelease takes precedence over isHandoff being false, but never over isHandoff being true', () => {
    // A row cannot legitimately carry both flags true in practice (a
    // scoped-session handoff PR is not also a release cut), but the
    // dispatch ORDER itself is worth pinning: isHandoff is checked FIRST,
    // so a (hypothetically) mis-tagged row never silently renders as a
    // release cut instead of a handoff.
    expect(rowKind(baseItem({ kind: 'awaiting_approval', repoFullName: 'acme/rockets', prNumber: 5, isHandoff: true, isRelease: true }))).toBe('handoff')
  })

  it('a plan row is "plan"', () => {
    expect(rowKind(baseItem({ kind: 'awaiting_approval', planId: 'p1', sessionId: 's1' }))).toBe('plan')
  })

  it('an automation row is "automation"', () => {
    expect(rowKind(baseItem({ kind: 'needs_attention', automationId: 'a1' }))).toBe('automation')
  })

  it('an outbox row is "outbox"', () => {
    expect(rowKind(baseItem({ kind: 'needs_attention', outboxId: 'o1' }))).toBe('outbox')
  })

  it('a failed-session row is "session"', () => {
    expect(rowKind(baseItem({ kind: 'needs_attention', sessionId: 's1' }))).toBe('session')
  })
})

describe('provenanceText -- decision 34: every row says why it is yours', () => {
  it('renders "assigned to you directly"', () => {
    expect(provenanceText({ provenanceKind: 'assigned_directly', provenanceRepoFullName: null, provenancePattern: null })).toBe('assigned to you directly')
  })

  it('renders the requesting repo for requested_reviewer', () => {
    expect(provenanceText({ provenanceKind: 'requested_reviewer', provenanceRepoFullName: 'acme/payroll-api', provenancePattern: null })).toBe('requested reviewer · acme/payroll-api')
  })

  it('renders the winning CODEOWNERS pattern for codeowners', () => {
    expect(provenanceText({ provenanceKind: 'codeowners', provenanceRepoFullName: null, provenancePattern: 'internal/app/scheduler/**' })).toBe('yours via CODEOWNERS · internal/app/scheduler/**')
  })

  it('renders null (nothing) when provenanceKind is null -- never "unknown"', () => {
    expect(provenanceText({ provenanceKind: null, provenanceRepoFullName: null, provenancePattern: null })).toBeNull()
  })
})

describe('riskLabel chips via prChipData -- the wire value is "review:high-risk" etc, not "high"', () => {
  it('a high-risk label with open findings combines into one chip', () => {
    const chips = prChipData({ riskLabel: 'review:high-risk', findings: 2, ciGreen: true, hasChangesRequested: false, acceptanceId: null })
    expect(chips[0]).toEqual({ tone: 'crit', text: 'review: high risk · 2 findings' })
    expect(chips).toContainEqual({ tone: 'ok', text: 'CI green' })
  })

  // §26.6's amendment: unverified counter-review additions are shown apart
  // from the findings count, as the Code review view counts them.
  it('unverified additions are shown apart from the findings count, never in it', () => {
    const chips = prChipData({ riskLabel: 'review:low-risk', findings: 1, unverifiedAdditions: 2, ciGreen: true, hasChangesRequested: false, acceptanceId: null })
    expect(chips[0]).toEqual({ tone: 'ok', text: 'review: low risk · 1 finding · 2 unverified' })
  })

  it('only unverified additions: no findings count, the unverified count alone', () => {
    expect(prChipData({ riskLabel: 'review:low-risk', findings: 0, unverifiedAdditions: 1, ciGreen: true, hasChangesRequested: false, acceptanceId: null })[0]).toEqual({
      tone: 'ok',
      text: 'review: low risk · 1 unverified',
    })
    expect(prChipData({ riskLabel: null, findings: 0, unverifiedAdditions: 3, ciGreen: null, hasChangesRequested: false, acceptanceId: null })).toContainEqual({ tone: 'warn', text: '3 unverified' })
  })

  // §26.1 (mockups decision 72): the findings chip counts the author's
  // findings; those a person decides are said beside it, never at 0.
  it('"N for a person" beside the author\'s findings count, only when some finding waits on a person', () => {
    const base = { riskLabel: 'review:high-risk', findings: 2, ciGreen: true, hasChangesRequested: false, acceptanceId: null }
    const chips = prChipData({ ...base, couldNotReadFindings: 1 })
    expect(chips.slice(0, 2)).toEqual([
      { tone: 'crit', text: 'review: high risk · 2 findings' },
      { tone: 'warn', text: '1 for a person' },
    ])
    for (const couldNotReadFindings of [0, null, undefined]) {
      expect(prChipData({ ...base, couldNotReadFindings }).map((c) => c.text).join(' | '), String(couldNotReadFindings)).not.toContain('for a person')
    }
  })

  it('a low-risk label with zero findings omits the findings suffix', () => {
    const chips = prChipData({ riskLabel: 'review:low-risk', findings: 0, ciGreen: true, hasChangesRequested: false, acceptanceId: null })
    expect(chips[0]).toEqual({ tone: 'ok', text: 'review: low risk' })
  })

  it('null findings (could not be determined) never renders as a fabricated "0 findings"', () => {
    const chips = prChipData({ riskLabel: 'review:medium-risk', findings: null, ciGreen: true, hasChangesRequested: false, acceptanceId: null })
    expect(chips[0]).toEqual({ tone: 'warn', text: 'review: medium risk' })
  })

  it('null ciGreen (not a PR-shaped fact yet known) renders no CI chip at all', () => {
    const chips = prChipData({ riskLabel: null, findings: null, ciGreen: null, hasChangesRequested: false, acceptanceId: null })
    expect(chips.some((c) => c.text.includes('CI'))).toBe(false)
  })

  it('hasChangesRequested=true adds its own explicit chip', () => {
    const chips = prChipData({ riskLabel: null, findings: null, ciGreen: true, hasChangesRequested: true, acceptanceId: null })
    expect(chips).toContainEqual({ tone: 'crit', text: 'changes requested' })
  })

  // finding F5 (adversarial review): an accepted-but-engine-refused PR
  // (§21.1b) used to render on this queue INDISTINGUISHABLY from an
  // ordinary needs_review row -- these two cases pin the chip that now
  // makes it visible, and hasAcceptedOverride's own existence signal.
  it('a non-null acceptanceId adds an "accepted override" chip', () => {
    const chips = prChipData({ riskLabel: null, findings: null, ciGreen: true, hasChangesRequested: false, acceptanceId: 'acceptance-1' })
    expect(chips).toContainEqual({ tone: 'warn', text: 'accepted override' })
    expect(hasAcceptedOverride({ acceptanceId: 'acceptance-1' })).toBe(true)
  })

  it('a null acceptanceId (never accepted) renders no acceptance chip at all', () => {
    const chips = prChipData({ riskLabel: null, findings: null, ciGreen: true, hasChangesRequested: false, acceptanceId: null })
    expect(chips.some((c) => c.text.includes('accepted'))).toBe(false)
    expect(hasAcceptedOverride({ acceptanceId: null })).toBe(false)
  })
})

// Round 3, finding R1 (adversarial review, corrected): canMergeViaAcceptance
// answers a DIFFERENT question than hasAcceptedOverride above -- "does
// this acceptance actually unblock a merge right now", never "does an
// acceptance row exist". The pre-fix client used hasAcceptedOverride for
// BOTH questions, which rendered an enabled Merge button on a row the
// server refuses unconditionally (an open finding, changes requested...)
// purely because an acceptance row existed.
describe('canMergeViaAcceptance -- the server\'s own mergeability answer, never inferred from acceptanceId alone', () => {
  it('acceptanceId set AND acceptanceMergeable true -- mergeable', () => {
    expect(canMergeViaAcceptance({ acceptanceId: 'acceptance-1', acceptanceMergeable: true })).toBe(true)
  })

  it('acceptanceId set but acceptanceMergeable false -- NOT mergeable, even though an acceptance exists', () => {
    expect(canMergeViaAcceptance({ acceptanceId: 'acceptance-1', acceptanceMergeable: false })).toBe(false)
  })

  it('acceptanceId set but acceptanceMergeable null (a degraded/unknown read) -- NOT mergeable, fails closed', () => {
    expect(canMergeViaAcceptance({ acceptanceId: 'acceptance-1', acceptanceMergeable: null })).toBe(false)
  })

  it('acceptanceId null -- NOT mergeable regardless of acceptanceMergeable (the question does not apply)', () => {
    expect(canMergeViaAcceptance({ acceptanceId: null, acceptanceMergeable: true })).toBe(false)
  })
})

// canMergeIfRequiredChecksPass (technical plan §21.2): with GitHub outbound
// off, the server's own answer that a row meets everything but the
// requirements the inbox does not read. Only a true counts.
describe('canMergeIfRequiredChecksPass -- the server\'s own answer, never inferred', () => {
  it('true -- Merge is offered', () => {
    expect(canMergeIfRequiredChecksPass({ mergeableIfRequiredChecksPass: true })).toBe(true)
  })

  it('false -- not offered', () => {
    expect(canMergeIfRequiredChecksPass({ mergeableIfRequiredChecksPass: false })).toBe(false)
  })

  it('null (a row that is not a pull request) -- not offered', () => {
    expect(canMergeIfRequiredChecksPass({ mergeableIfRequiredChecksPass: null })).toBe(false)
  })

  it('absent (a server that predates the field) -- not offered', () => {
    expect(canMergeIfRequiredChecksPass({})).toBe(false)
  })
})

describe('releaseChipData -- a release-cut row never fabricates an aggregate-findings count', () => {
  it('zero manifest findings renders an "ok"-toned chip, not "crit"', () => {
    const chips = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: false, aggregateReviewTriggered: false, acceptanceId: null })
    expect(chips).toEqual([{ tone: 'ok', text: 'manifest: 0 flags' }])
  })

  it('one manifest finding uses the singular "flag", not "flags"', () => {
    const chips = releaseChipData({ manifestFindingsCount: 1, manifestCoveragePartial: false, aggregateReviewTriggered: false, acceptanceId: null })
    expect(chips[0]).toEqual({ tone: 'crit', text: 'manifest: 1 flag' })
  })

  it('multiple manifest findings render a "crit"-toned chip', () => {
    const chips = releaseChipData({ manifestFindingsCount: 3, manifestCoveragePartial: false, aggregateReviewTriggered: false, acceptanceId: null })
    expect(chips[0]).toEqual({ tone: 'crit', text: 'manifest: 3 flags' })
  })

  it('a null manifestFindingsCount (not actually a release cut) renders no manifest chip at all', () => {
    const chips = releaseChipData({ manifestFindingsCount: null, manifestCoveragePartial: null, aggregateReviewTriggered: null, acceptanceId: null })
    expect(chips.some((c) => c.text.includes('manifest'))).toBe(false)
  })

  it('aggregateReviewTriggered=true adds an honest "needed" chip, never a fabricated finding count -- the aggregate diff review pass itself is not computed anywhere in this system', () => {
    const chips = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: false, aggregateReviewTriggered: true, acceptanceId: null })
    expect(chips).toContainEqual({ tone: 'warn', text: 'aggregate review needed' })
    expect(chips.some((c) => /aggregate:\s*\d/.test(c.text))).toBe(false)
  })

  it('a TRUNCATED scan finding nothing is never an "ok" chip -- 0 over an incomplete set is not a clean release', () => {
    const chips = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: true, aggregateReviewTriggered: false, acceptanceId: null })
    expect(chips[0].tone).not.toBe('ok')
    expect(chips[0]).toEqual({ tone: 'warn', text: 'manifest: 0 flags (partial scan)' })
  })

  it('a truncated scan and a complete scan with the same count never render identically', () => {
    const complete = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: false, aggregateReviewTriggered: false, acceptanceId: null })
    const partial = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: true, aggregateReviewTriggered: false, acceptanceId: null })
    expect(partial).not.toEqual(complete)
  })

  it('a truncated scan that DID find flags stays "crit" and still says the scan was partial', () => {
    const chips = releaseChipData({ manifestFindingsCount: 2, manifestCoveragePartial: true, aggregateReviewTriggered: false, acceptanceId: null })
    expect(chips[0]).toEqual({ tone: 'crit', text: 'manifest: 2 flags (partial scan)' })
  })

  it('a null manifestCoveragePartial (a server that did not report coverage) is not treated as a complete scan claim', () => {
    // null rides isRelease's own gate, so it only occurs on a non-release
    // row -- where there is no manifest chip to over-claim with at all.
    const chips = releaseChipData({ manifestFindingsCount: null, manifestCoveragePartial: null, aggregateReviewTriggered: null, acceptanceId: null })
    expect(chips.some((c) => c.text.includes('manifest'))).toBe(false)
  })

  it('aggregateReviewTriggered=false renders no aggregate chip at all', () => {
    const chips = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: false, aggregateReviewTriggered: false, acceptanceId: null })
    expect(chips.some((c) => c.text.includes('aggregate'))).toBe(false)
  })

  // Confirmed-major fix: "aggregate review needed" used to render
  // PERMANENTLY once aggregateReviewTriggered was true, even long after
  // the composition pass had actually run and been decided --
  // compositionReviewed/compositionDecision are what let this row's own
  // chip move past that stale, unconditional text.
  it('triggered but not yet reviewed still renders the pending "needed" chip', () => {
    const chips = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: false, aggregateReviewTriggered: true, compositionReviewed: false, compositionDecision: null, acceptanceId: null })
    expect(chips).toContainEqual({ tone: 'warn', text: 'aggregate review needed' })
  })

  it('reviewed but still pending a human decision renders "decision needed", not the stale "aggregate review needed" text', () => {
    const chips = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: false, aggregateReviewTriggered: true, compositionReviewed: true, compositionDecision: 'pending', acceptanceId: null })
    expect(chips).toContainEqual({ tone: 'warn', text: 'composition: decision needed' })
    expect(chips.some((c) => c.text === 'aggregate review needed')).toBe(false)
  })

  it('reviewed and blocked renders a crit "blocked" chip', () => {
    const chips = releaseChipData({ manifestFindingsCount: 1, manifestCoveragePartial: false, aggregateReviewTriggered: true, compositionReviewed: true, compositionDecision: 'blocked', acceptanceId: null })
    expect(chips).toContainEqual({ tone: 'crit', text: 'composition: blocked' })
  })

  it('reviewed and acknowledged renders an ok "acknowledged" chip -- nothing left outstanding', () => {
    const chips = releaseChipData({ manifestFindingsCount: 0, manifestCoveragePartial: false, aggregateReviewTriggered: true, compositionReviewed: true, compositionDecision: 'acknowledged', acceptanceId: null })
    expect(chips).toContainEqual({ tone: 'ok', text: 'composition: acknowledged' })
    expect(chips.some((c) => c.text === 'aggregate review needed')).toBe(false)
  })

  it('an out-of-enum compositionDecision falls to the neutral "decision needed" branch, never the affirmative acknowledged one', () => {
    const chips = releaseChipData({
      manifestFindingsCount: 0,
      manifestCoveragePartial: false,
      aggregateReviewTriggered: true,
      compositionReviewed: true,
      // @ts-expect-error -- deliberately an out-of-enum value, proving the runtime default branch, not just the type system
      compositionDecision: 'garbled',
      acceptanceId: null,
    })
    expect(chips).toContainEqual({ tone: 'warn', text: 'composition: decision needed' })
    expect(chips.some((c) => c.text.includes('acknowledged'))).toBe(false)
  })

  // Round-5 finding V4: a release-cut row carrying an active, applicable
  // acceptance used to render NO trace of it at all -- releaseChipData
  // never called acceptedOverrideChipData, the same "accepted override"
  // chip prChipData has carried since finding F5. These two cases mirror
  // prChipData's own identical pair above (lines ~151-163).
  it('a non-null acceptanceId adds an "accepted override" chip, alongside any manifest/composition chips', () => {
    const chips = releaseChipData({
      manifestFindingsCount: 0,
      manifestCoveragePartial: false,
      aggregateReviewTriggered: false,
      acceptanceId: 'acceptance-1',
    })
    expect(chips).toContainEqual({ tone: 'warn', text: 'accepted override' })
    expect(chips).toContainEqual({ tone: 'ok', text: 'manifest: 0 flags' })
  })

  it('a null acceptanceId (never accepted) renders no acceptance chip at all', () => {
    const chips = releaseChipData({
      manifestFindingsCount: 0,
      manifestCoveragePartial: false,
      aggregateReviewTriggered: false,
      acceptanceId: null,
    })
    expect(chips.some((c) => c.text.includes('accepted'))).toBe(false)
  })
})

describe('formatAgeSeconds', () => {
  it('renders minutes under an hour', () => {
    expect(formatAgeSeconds(60 * 20)).toBe('20\u00a0min')
  })
  it('renders hours under a day', () => {
    expect(formatAgeSeconds(60 * 60 * 2)).toBe('2\u00a0h')
  })
  it('renders days at or beyond 24h', () => {
    expect(formatAgeSeconds(60 * 60 * 24 * 3)).toBe('3\u00a0d')
  })
  it('renders "just now" for sub-minute ages', () => {
    expect(formatAgeSeconds(10)).toBe('just now')
  })
})

describe('formatDecisionLatencySeconds -- one decimal once the unit is hours/days', () => {
  it('renders whole minutes under an hour', () => {
    expect(formatDecisionLatencySeconds(60 * 45)).toBe('45\u00a0min')
  })
  it('renders one decimal of hours (mockups.html: "3.2 h")', () => {
    expect(formatDecisionLatencySeconds(60 * 60 * 3.2)).toBe('3.2\u00a0h')
  })
  it('renders one decimal of days at or beyond 24h', () => {
    expect(formatDecisionLatencySeconds(60 * 60 * 24 * 1.5)).toBe('1.5\u00a0d')
  })
})

describe('sectionTitle/sectionBlurb -- exhaustive over every real Kind value', () => {
  it('covers all four kinds without throwing', () => {
    const kinds: DecisionInboxItem['kind'][] = ['ready_to_merge', 'needs_review', 'awaiting_approval', 'needs_attention']
    for (const kind of kinds) {
      expect(typeof sectionTitle(kind)).toBe('string')
      expect(typeof sectionBlurb(kind)).toBe('string')
    }
  })
})

describe('canMergeDecisionInboxItem -- viewer role sees the queue read-only (§16.2)', () => {
  it('denies a viewer', () => {
    expect(canMergeDecisionInboxItem('viewer')).toBe(false)
  })
  it('denies an unknown/undefined role (still loading, or unrecognized)', () => {
    expect(canMergeDecisionInboxItem(undefined)).toBe(false)
  })
  it('allows member/maintainer/admin', () => {
    expect(canMergeDecisionInboxItem('member')).toBe(true)
    expect(canMergeDecisionInboxItem('maintainer')).toBe(true)
    expect(canMergeDecisionInboxItem('admin')).toBe(true)
  })
})

describe('rowKeyFor -- a stable, collision-free React key per row shape', () => {
  it('keys a PR row by repo+number', () => {
    expect(rowKeyFor(baseItem({ repoFullName: 'acme/widgets', prNumber: 42 }))).toBe('pr:acme/widgets#42')
  })
  it('keys a plan row by planId', () => {
    expect(rowKeyFor(baseItem({ planId: 'p1' }))).toBe('plan:p1')
  })
  it('keys an automation row by automationId', () => {
    expect(rowKeyFor(baseItem({ automationId: 'a1' }))).toBe('automation:a1')
  })
  it('keys an outbox row by outboxId', () => {
    expect(rowKeyFor(baseItem({ outboxId: 'o1' }))).toBe('outbox:o1')
  })
  it('keys a session row by sessionId', () => {
    expect(rowKeyFor(baseItem({ sessionId: 's1' }))).toBe('session:s1')
  })
})

describe('findingCountsText (§26.6)', () => {
  it('names the findings, then the unverified additions apart', () => {
    expect(findingCountsText({ findings: 2, unverifiedAdditions: 1 })).toBe('2 findings · 1 unverified')
    expect(findingCountsText({ findings: 1, unverifiedAdditions: 0 })).toBe('1 finding')
    expect(findingCountsText({ findings: 0, unverifiedAdditions: 2 })).toBe('2 unverified')
  })

  it('says nothing when there is neither, or the count is unknown', () => {
    expect(findingCountsText({ findings: 0, unverifiedAdditions: 0 })).toBe('')
    expect(findingCountsText({ findings: 0 })).toBe('')
    expect(findingCountsText({ findings: null, unverifiedAdditions: 2 })).toBe('')
  })
})

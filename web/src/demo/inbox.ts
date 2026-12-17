// The decision inbox the demo opens on, already in the server's rank
// (§16.1: decision cost, then age). Every row is a generated
// DecisionInboxItem; prRow/otherRow only fill the fields a row of that
// shape leaves null, so each row below names what makes it that row.
import type { Automation, DecisionInboxItem, MergeCriterion } from '@narvi/contracts/rest-dtos'

import { PERSONAS } from './personas'
import { PLAN_ID, SESSION_IDS } from './sessions'

const HOUR = 3_600_000

export const AUTOMATION_ID = 'c2b8f432-6a3e-4b1f-9eba-3f4a5b6c7d32'
/** The automation whose model, added in Settings, awaits a second administrator: its launches are held (technical plan §45.3). */
export const HELD_AUTOMATION_ID = 'c2b8f433-6a3e-4b1f-9eba-3f4a5b6c7d33'
/** An automation on an active model added in Settings. */
export const ADDED_MODEL_AUTOMATION_ID = 'c2b8f434-6a3e-4b1f-9eba-3f4a5b6c7d34'
const OUTBOX_ID = 'd3c9a5e1-7b4f-4c2a-8fcb-4a5b6c7d8e43'

/**
 * A queued row, with what the demo needs to keep it current: when it entered
 * the queue, relative to the demo's start, and, for a pull request that moved
 * since the inbox read it, the row as it stands now (movedSinceRead). The
 * inbox is a read as of a minute ago (scmAsOf); a Merge click reads the pull
 * request live (technical plan §16.2), so the click finds the move, is
 * refused, and the next read lists the row as it stands.
 */
export interface DemoInboxRow {
  enteredAgoMs: number
  item: Omit<DecisionInboxItem, 'enteredQueueAt' | 'ageSeconds' | 'stale'>
  movedSinceRead?: Partial<RowFields>
}

type RowFields = Omit<DecisionInboxItem, 'enteredQueueAt' | 'ageSeconds' | 'stale'>

/**
 * The server's sentences for the criteria the demo lists: the domain's own
 * Reason constants (internal/domain/autoapproval), which a test reads from
 * the Go source.
 */
export const UNMET_REASONS = {
  openFinding: 'this pull request has an open, unresolved review finding',
  couldNotReadFinding: 'this pull request has an open review finding resting on what the reviewer could not read, which a person decides',
  notShippableAuto: "the verdict's shippable classification is not auto",
  staleVerdict: 'the verdict relied on was produced against an earlier commit',
  ciPending: 'CI is still running at the current head',
  ciFailed: 'CI failed at the current head',
  handoff: 'this pull request is a handoff item, not an ordinary code-review merge decision',
  releaseCut: 'this pull request is a release cut, decided by the release-manifest check, not an ordinary code-review merge decision',
} as const

function unmet(criterion: MergeCriterion['criterion'], kind: MergeCriterion['kind'], reason: string): MergeCriterion {
  return { criterion, kind, subject: null, reason, waived: false }
}

const NOT_A_PR = {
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
  unverifiedAdditions: null,
  couldNotReadFindings: null,
  isHandoff: null,
  hasApprovingReview: null,
  hasChangesRequested: null,
  verdictId: null,
  acceptanceId: null,
  acceptanceJustification: null,
  acceptedAt: null,
  acceptedBy: null,
  acceptanceMergeable: null,
  acceptanceMergeBlockedReason: null,
  mergeableIfRequiredChecksPass: null,
  isRelease: null,
  manifestFindingsCount: null,
  manifestCoveragePartial: null,
  aggregateReviewTriggered: null,
  compositionReviewed: null,
  compositionDecision: null,
} as const satisfies Partial<RowFields>

const NOT_OTHER = {
  heldByFreeze: false,
  heldModelId: null,
  heldReason: null,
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
} as const satisfies Partial<RowFields>

function prRow(kind: DecisionInboxItem['kind'], repo: string, number: number, title: string, fields: Partial<RowFields>): RowFields {
  return {
    ...NOT_OTHER,
    ...NOT_A_PR,
    kind,
    title,
    repoFullName: repo,
    prNumber: number,
    htmlUrl: `https://github.example/${repo}/pull/${number}`,
    headSha: number.toString(16).padStart(4, '0').repeat(10),
    provenanceKind: 'assigned_directly',
    riskLabel: 'review:low-risk',
    ciGreen: true,
    findings: 0,
    unverifiedAdditions: 0,
    couldNotReadFindings: 0,
    isHandoff: false,
    hasApprovingReview: false,
    hasChangesRequested: false,
    verdictId: `e4d0${String(number).padStart(4, '0')}-8c5a-4d3b-9adc-b6f2e4d0b6f2`,
    mergeableIfRequiredChecksPass: false,
    isRelease: false,
    unmetCriteria: [],
    ...fields,
  }
}

export function otherRow(kind: DecisionInboxItem['kind'], title: string, fields: Partial<RowFields>): RowFields {
  return { ...NOT_A_PR, ...NOT_OTHER, kind, title, ...fields }
}

export function seedInbox(): DemoInboxRow[] {
  return [
    {
      enteredAgoMs: 5 * HOUR,
      item: prRow('ready_to_merge', 'acme/payroll-api', 1204, '#1204 scheduler: exponential backoff on recovery sweep', { hasApprovingReview: true }),
    },
    {
      enteredAgoMs: 2 * HOUR,
      item: prRow('ready_to_merge', 'acme/payroll-api', 1198, '#1198 bump pgx to v5.6 across services', {
        provenanceKind: 'codeowners',
        provenancePattern: 'go.mod',
        sessionId: SESSION_IDS.done,
      }),
    },
    {
      // Its author pushed after the inbox read it: a Merge click finds the
      // verdict about the earlier commit and CI running at the new one.
      enteredAgoMs: 1 * HOUR,
      item: prRow('ready_to_merge', 'acme/storefront-web', 1209, '#1209 webhooks: retry delivery with jittered backoff', {
        provenanceKind: 'requested_reviewer',
        provenanceRepoFullName: 'acme/storefront-web',
      }),
      movedSinceRead: {
        kind: 'needs_review',
        ciGreen: false,
        unmetCriteria: [unmet('verdict_current', 'review', UNMET_REASONS.staleVerdict), unmet('ci', 'waiting', UNMET_REASONS.ciPending)],
      },
    },
    {
      enteredAgoMs: 74 * HOUR,
      item: prRow('needs_review', 'acme/storefront-web', 1187, '#1187 harden webhook signature validation', {
        provenanceKind: 'requested_reviewer',
        provenanceRepoFullName: 'acme/storefront-web',
        riskLabel: 'review:high-risk',
        findings: 2,
        couldNotReadFindings: 1,
        ciGreen: false,
        sessionId: SESSION_IDS.review,
        unmetCriteria: [
          unmet('open_findings', 'review', UNMET_REASONS.openFinding),
          unmet('could_not_read_findings', 'needs_person', UNMET_REASONS.couldNotReadFinding),
          unmet('ci', 'waiting', UNMET_REASONS.ciPending),
          unmet('shippable', 'review', UNMET_REASONS.notShippableAuto),
        ],
      }),
    },
    {
      enteredAgoMs: 7 * HOUR,
      item: prRow('needs_review', 'acme/payroll-api', 1213, 'release/2026.12.15 · 9 PRs', {
        provenanceKind: 'codeowners',
        provenancePattern: 'release/**',
        riskLabel: null,
        isRelease: true,
        manifestFindingsCount: 2,
        manifestCoveragePartial: false,
        aggregateReviewTriggered: true,
        compositionReviewed: true,
        compositionDecision: 'pending',
        sessionId: SESSION_IDS.release,
        unmetCriteria: [unmet('release_cut', 'needs_person', UNMET_REASONS.releaseCut)],
      }),
    },
    {
      enteredAgoMs: 20 * HOUR,
      item: prRow('needs_review', 'acme/payroll-api', 1190, '#1190 docs: rotate API auth examples', {
        provenanceKind: 'codeowners',
        provenancePattern: 'docs/**',
        ciGreen: false,
        unmetCriteria: [unmet('ci', 'failed', UNMET_REASONS.ciFailed)],
      }),
    },
    {
      enteredAgoMs: 2.5 * HOUR,
      item: otherRow('awaiting_approval', 'Move secrets to per-automation scope · plan v2', { planId: PLAN_ID, sessionId: SESSION_IDS.plan }),
    },
    {
      enteredAgoMs: 30 * HOUR,
      item: prRow('awaiting_approval', 'acme/storefront-web', 1211, '#1211 Storefront hero redesign', {
        isHandoff: true,
        riskLabel: 'review:medium-risk',
        unmetCriteria: [unmet('handoff', 'needs_person', UNMET_REASONS.handoff)],
      }),
    },
    {
      enteredAgoMs: 0.4 * HOUR,
      item: otherRow('needs_attention', 'Migrate invoice PDFs to the new renderer', { sessionId: SESSION_IDS.failed, failureReason: 'timeout' }),
    },
    {
      enteredAgoMs: 18 * HOUR,
      item: otherRow('needs_attention', 'Weekly changelog draft', {
        automationId: AUTOMATION_ID,
        artifactSummary: 'Last run: no release tag since release/2026.12.01, so there was nothing to compare against.',
      }),
    },
    {
      enteredAgoMs: 9 * HOUR,
      item: otherRow('needs_attention', 'Slack message to #release-notes', {
        outboxId: OUTBOX_ID,
        outboxKind: 'slack_message',
        lastError: 'channel_not_found: the channel was archived',
      }),
    },
  ]
}

/** heldRow is a held automation's needs_attention row (DecisionInboxItem.heldModelId): the backend opens it while the automation's model is inactive and drops it once the model is active, one row per spell. */
export function heldRow(automation: Automation): RowFields {
  return otherRow('needs_attention', automation.name, { automationId: automation.id, heldModelId: automation.heldModelId, heldReason: automation.heldReason })
}

/** seedAutomations is every automation the demo opens on: the auto-paused one, one whose model awaits a second administrator, one on an active model added in Settings. Holds are the backend's to set, from the models' state. */
export function seedAutomations(nowMs: number): Automation[] {
  const iso = (agoMs: number) => new Date(nowMs - agoMs).toISOString()
  const base = seedAutomation(nowMs)
  return [
    base,
    {
      ...base,
      id: HELD_AUTOMATION_ID,
      name: 'Nightly flaky-test sweep',
      prompt: 'Re-run the suites marked flaky, quarantine any test that failed twice, and open one pull request.',
      repos: [{ name: 'acme/narvi', url: 'https://github.example/acme/narvi', branch: null }],
      status: 'active',
      consecutiveFailures: 0,
      createdAt: iso(30 * 24 * HOUR),
      updatedAt: iso(2 * HOUR),
      triggerConfig: { schedule: '0 3 * * *', timezone: 'Europe/Paris' },
      lastRunAt: iso(50 * HOUR),
      lastRunStatus: 'succeeded',
      artifactSummary: 'Succeeded: 1/1 target.',
      runtime: 'pi',
      modelId: 'anthropic/claude-next-2',
      runHealth: { succeededRuns: 14, terminalRuns: 15 },
    },
    {
      ...base,
      id: ADDED_MODEL_AUTOMATION_ID,
      name: 'PR review on label review',
      prompt: 'Review the labelled pull request and post the findings.',
      repos: [{ name: 'acme/payroll-api', url: 'https://github.example/acme/payroll-api', branch: null }],
      status: 'active',
      consecutiveFailures: 0,
      createdBy: PERSONAS.admin.id,
      createdAt: iso(40 * 24 * HOUR),
      updatedAt: iso(3 * 24 * HOUR),
      triggerType: 'github',
      triggerConfig: { event: 'pull_request', action: 'labeled' },
      lastRunAt: iso(0.2 * HOUR),
      lastRunStatus: 'succeeded',
      artifactSummary: 'Succeeded: 1/1 target.',
      runtime: 'pi',
      modelId: 'anthropic/claude-next-1',
      runHealth: { succeededRuns: 47, terminalRuns: 48 },
    },
  ]
}

/** The automation behind the auto-paused inbox row, as GET /api/automations/:id answers it. */
export function seedAutomation(nowMs: number): Automation {
  const iso = (agoMs: number) => new Date(nowMs - agoMs).toISOString()
  return {
    id: AUTOMATION_ID,
    name: 'Weekly changelog draft',
    prompt: 'Draft the changelog for every pull request merged since the last release tag, grouped by area.',
    repos: [{ name: 'acme/payroll-api', url: 'https://github.example/acme/payroll-api', branch: null }],
    status: 'paused',
    consecutiveFailures: 3,
    createdBy: PERSONAS.maintainer.id,
    createdAt: iso(60 * 24 * HOUR),
    updatedAt: iso(18 * HOUR),
    triggerType: 'cron',
    triggerConfig: { schedule: '0 9 * * 1', timezone: 'Europe/Paris' },
    sandboxPathScope: null,
    sandboxMockConfigured: false,
    sandboxContractsPath: null,
    envVars: [],
    lastRunAt: iso(18 * HOUR),
    lastRunStatus: 'failed',
    artifactSummary: 'Last run: no release tag since release/2026.12.01, so there was nothing to compare against.',
    creatorUnauthorizedSince: null,
    sessionSpendCapUsd: 5,
    runtime: 'opencode',
    modelId: null,
    heldModelId: null,
    heldReason: null,
    runHealth: { succeededRuns: 9, terminalRuns: 12 },
  }
}

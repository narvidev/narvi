// The decision inbox the demo opens on, already in the server's rank
// (§16.1: decision cost, then age). Every row is a generated
// DecisionInboxItem; prRow/otherRow only fill the fields a row of that
// shape leaves null, so each row below names what makes it that row.
import type { Automation, DecisionInboxItem } from '@narvi/contracts/rest-dtos'

import { PERSONAS } from './personas'
import { PLAN_ID, SESSION_IDS } from './sessions'

const HOUR = 3_600_000

export const AUTOMATION_ID = 'c2b8f4d0-6a3e-4b1f-9eba-3f4a5b6c7d32'
const OUTBOX_ID = 'd3c9a5e1-7b4f-4c2a-8fcb-4a5b6c7d8e43'

/** A queued row, with what the demo needs to keep it current: when it entered the queue, relative to the demo's start. */
export interface DemoInboxRow {
  enteredAgoMs: number
  item: Omit<DecisionInboxItem, 'enteredQueueAt' | 'ageSeconds' | 'stale'>
}

type RowFields = Omit<DecisionInboxItem, 'enteredQueueAt' | 'ageSeconds' | 'stale'>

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
    isHandoff: false,
    hasApprovingReview: false,
    hasChangesRequested: false,
    verdictId: `e4d0b6f2-8c5a-4d3b-9adc-${String(number).padStart(12, '0')}`,
    mergeableIfRequiredChecksPass: false,
    isRelease: false,
    ...fields,
  }
}

function otherRow(kind: DecisionInboxItem['kind'], title: string, fields: Partial<RowFields>): RowFields {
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
      enteredAgoMs: 74 * HOUR,
      item: prRow('needs_review', 'acme/storefront-web', 1187, '#1187 harden webhook signature validation', {
        provenanceKind: 'requested_reviewer',
        provenanceRepoFullName: 'acme/storefront-web',
        riskLabel: 'review:high-risk',
        findings: 2,
        sessionId: SESSION_IDS.review,
      }),
    },
    {
      enteredAgoMs: 7 * HOUR,
      item: prRow('needs_review', 'acme/payroll-api', 1213, 'release/2026.12.15 · 9 PRs', {
        provenanceKind: 'codeowners',
        provenancePattern: 'release/**',
        riskLabel: null,
        isRelease: true,
        manifestFindingsCount: 1,
        manifestCoveragePartial: false,
        aggregateReviewTriggered: true,
        compositionReviewed: true,
        compositionDecision: 'pending',
        sessionId: SESSION_IDS.release,
      }),
    },
    {
      enteredAgoMs: 20 * HOUR,
      item: prRow('needs_review', 'acme/payroll-api', 1190, '#1190 docs: rotate API auth examples', {
        provenanceKind: 'codeowners',
        provenancePattern: 'docs/**',
        ciGreen: false,
      }),
    },
    {
      enteredAgoMs: 2.5 * HOUR,
      item: otherRow('awaiting_approval', 'Move secrets to per-automation scope · plan v2', { planId: PLAN_ID, sessionId: SESSION_IDS.plan }),
    },
    {
      enteredAgoMs: 30 * HOUR,
      item: prRow('awaiting_approval', 'acme/storefront-web', 1211, '#1211 Storefront hero redesign', { isHandoff: true, riskLabel: 'review:medium-risk' }),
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

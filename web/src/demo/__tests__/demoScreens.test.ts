// Every screen beyond the inbox and the sessions behaves like the server
// where the screen can tell: each role is refused what the server refuses
// it, with the server's status; a decision moves the state the way the
// server's transition rules move it, and refuses a second one; and the
// actions that run a turn (a workflow gate approved, a plan revised, a
// review re-run) play it on the session and leave their result where the
// screen reads it.
import { afterEach, describe, expect, it } from 'vitest'

import * as endpoints from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { PERSONAS, type DemoRole } from '../personas'
import { ENVIRONMENT_IDS } from '../secrets'
import { PLAN_ID, SESSION_IDS } from '../sessions'
import { CUSTOM_DEFINITION_ID, WORKFLOW_RUN_ID } from '../workflows'
import { startDemo, type DemoHarness } from './harness'

let demo: DemoHarness | null = null
afterEach(() => {
  demo?.restore()
  demo = null
})

function open(persona: DemoRole): DemoHarness {
  demo = startDemo(persona)
  return demo
}

async function statusOf(call: () => Promise<unknown>): Promise<number> {
  try {
    await call()
    return 200
  } catch (err) {
    if (err instanceof ApiError) return err.status
    throw err
  }
}

async function waitingAttempt() {
  const attempt = (await endpoints.getWorkflowRun(WORKFLOW_RUN_ID)).stepRuns.find((s) => s.status === 'awaiting_decision')
  if (!attempt) throw new Error('the workflow run has no attempt awaiting a decision')
  return attempt
}

const global = { kind: 'global' } as const
const reason = { reason: 'Provider incident: hold automatic merges.' }

describe('authorization on every other screen, as the server enforces it', () => {
  const cases: { name: string; persona: DemoRole; call: () => Promise<unknown>; status: number }[] = [
    { name: 'a viewer reads a review readout', persona: 'viewer', call: () => endpoints.getReviewReadout(SESSION_IDS.review), status: 200 },
    { name: 'a viewer cannot rebut a finding', persona: 'viewer', call: () => endpoints.rebutReviewFinding(SESSION_IDS.review, 'b7d2e8f1a043', { rebuttalText: 'no' }), status: 403 },
    { name: 'a member cannot re-run a review', persona: 'member', call: () => endpoints.retriggerReview(SESSION_IDS.review), status: 403 },
    { name: 'a maintainer blocks a release', persona: 'maintainer', call: () => endpoints.blockReleaseComposition(SESSION_IDS.release), status: 200 },
    { name: 'a maintainer cannot acknowledge a release', persona: 'maintainer', call: () => endpoints.acknowledgeReleaseComposition(SESSION_IDS.release), status: 403 },
    { name: 'a member cannot read the workflow definitions', persona: 'member', call: () => endpoints.listWorkflowDefinitions(), status: 403 },
    { name: 'a maintainer reads them', persona: 'maintainer', call: () => endpoints.listWorkflowDefinitions(), status: 200 },
    { name: 'a maintainer cannot activate a binding', persona: 'maintainer', call: () => endpoints.putWorkflowBinding({ lane: 'request', repoFullName: null, workflowDefinitionId: CUSTOM_DEFINITION_ID }), status: 403 },
    { name: "a member cannot decide a step of someone else's run", persona: 'member', call: async () => endpoints.decideWorkflowStep(WORKFLOW_RUN_ID, (await waitingAttempt()).id, { verdict: 'approve', text: null }), status: 403 },
    { name: 'a viewer reads the autonomy freeze', persona: 'viewer', call: () => endpoints.getAutonomyFreeze(), status: 200 },
    { name: 'a maintainer cannot freeze autonomy', persona: 'maintainer', call: () => endpoints.postFreezeAutonomy(reason), status: 403 },
    { name: 'a maintainer cannot turn a platform switch off', persona: 'maintainer', call: () => endpoints.postTurnPlatformSwitchOff('mcp', reason), status: 403 },
    { name: 'a maintainer cannot read the integrations', persona: 'maintainer', call: () => endpoints.getIntegrations(), status: 403 },
    { name: 'a viewer cannot link a ChatGPT account', persona: 'viewer', call: () => endpoints.startChatGPTLink(), status: 403 },
    { name: 'a viewer lists their own connected apps', persona: 'viewer', call: () => endpoints.listMyMCPAuthorizations(), status: 200 },
    { name: 'a maintainer cannot list members', persona: 'maintainer', call: () => endpoints.listMembers(), status: 403 },
    { name: 'a maintainer manages an environment secret', persona: 'maintainer', call: () => endpoints.listSandboxSecrets({ kind: 'environment', environmentId: ENVIRONMENT_IDS.payments }), status: 200 },
    { name: 'a maintainer cannot read global secrets', persona: 'maintainer', call: () => endpoints.listSandboxSecrets(global), status: 403 },
    { name: 'a member cannot list environments', persona: 'member', call: () => endpoints.listEnvironments(), status: 403 },
    { name: 'a maintainer cannot rotate the signing key', persona: 'maintainer', call: () => endpoints.rotateCloudIdentitySigningKey(), status: 403 },
    { name: 'a maintainer cannot edit prompt templates', persona: 'maintainer', call: () => endpoints.listPromptTemplates(), status: 403 },
    { name: 'a maintainer reads repository settings', persona: 'maintainer', call: () => endpoints.getRepoSettings('acme', 'payroll-api'), status: 200 },
    { name: 'a member cannot', persona: 'member', call: () => endpoints.getRepoSettings('acme', 'payroll-api'), status: 403 },
    { name: 'a maintainer sets the auto-approval criteria', persona: 'maintainer', call: () => endpoints.putAutoApprovalSettings('acme', 'payroll-api', { maxAutoApproveFilesChanged: 5, sensitiveBlastRadiusTags: null }), status: 200 },
    { name: 'a maintainer cannot arm auto-merge', persona: 'maintainer', call: () => endpoints.putAutoMergeToggle('acme', 'payroll-api', { enabled: false }), status: 403 },
    { name: 'a maintainer cannot read the shadow ledger', persona: 'maintainer', call: () => endpoints.getShadowLedger('acme', 'storefront-web'), status: 403 },
    { name: 'a viewer reads the analytics', persona: 'viewer', call: () => endpoints.getPlatformAnalytics(), status: 200 },
  ]

  it.each(cases)('$name', async ({ persona, call, status }) => {
    open(persona)
    expect(await statusOf(call)).toBe(status)
  })

  it('answers an unknown repository 404 and a session with no pull request 400, as the server does', async () => {
    open('admin')
    expect(await statusOf(() => endpoints.getRepoSettings('acme', 'no-such-repo'))).toBe(404)
    expect(await statusOf(() => endpoints.getReviewAnalytics('acme', 'no-such-repo'))).toBe(404)
    expect(await statusOf(() => endpoints.getReviewReadout(SESSION_IDS.cancelled))).toBe(400)
  })
})

describe('the release composition decision', () => {
  it('moves pending to blocked, back to pending, then acknowledged, and refuses any other step with 409', async () => {
    open('admin')
    expect((await endpoints.blockReleaseComposition(SESSION_IDS.release)).compositionDecision).toBe('blocked')
    await expect(endpoints.acknowledgeReleaseComposition(SESSION_IDS.release)).rejects.toMatchObject({ status: 409 })
    expect((await endpoints.unblockReleaseComposition(SESSION_IDS.release)).compositionDecision).toBe('pending')
    expect((await endpoints.acknowledgeReleaseComposition(SESSION_IDS.release)).compositionDecision).toBe('acknowledged')
    await expect(endpoints.unblockReleaseComposition(SESSION_IDS.release)).rejects.toMatchObject({ status: 409 })
    const row = (await endpoints.listDecisionInbox()).items.find((i) => i.isRelease === true)
    expect(row?.compositionDecision).toBe('acknowledged')
  })
})

describe('the code review readout', () => {
  it('rebuts an open finding once, and applies a suggestion only to an open finding', async () => {
    open('admin')
    expect((await endpoints.rebutReviewFinding(SESSION_IDS.review, 'b7d2e8f1a043', { rebuttalText: 'Fixed-length digests.' })).status).toBe('rebutted')
    await expect(endpoints.applySuggestion(SESSION_IDS.review, 'b7d2e8f1a043')).rejects.toMatchObject({ status: 409 })
    const applied = await endpoints.applySuggestion(SESSION_IDS.review, 'c4a9f6b3e518')
    expect(applied.applied).toBe(true)
    // What stays open is the finding a person decides, not the author (§26.1).
    const stillOpen = (await endpoints.getReviewReadout(SESSION_IDS.review)).findings.filter((f) => f.status === 'open')
    expect(stillOpen.map((f) => f.standing)).toEqual(['could_not_read'])
  })

  it('re-runs the review as a turn on the session, which posts a fresh verdict when it ends', async () => {
    const harness = open('admin')
    const before = (await endpoints.getReviewReadout(SESSION_IDS.review)).history.length
    await endpoints.retriggerReview(SESSION_IDS.review)
    await harness.scheduler.advance(60_000)
    const after = await endpoints.getReviewReadout(SESSION_IDS.review)
    expect(after.history.length).toBe(before + 1)
    expect((await endpoints.listSessionTurns(SESSION_IDS.review)).turns.at(-1)?.status).toBe('completed')
  })

  it('serves the header the posted comment shows: a why-line, and blockers that agree with the class, before and after a re-run', async () => {
    const harness = open('admin')
    const held = (await endpoints.getReviewReadout(SESSION_IDS.review)).latestVerdict
    expect(held?.shippable).toBe('needs_human')
    expect(held?.whyLine).toBeTruthy()
    expect(held?.blockers?.map((b) => b.input)).toEqual(['risk_level', 'open_findings', 'could_not_read'])
    const auto = (await endpoints.getReviewReadout(SESSION_IDS.done)).latestVerdict
    expect([auto?.shippable, auto?.blockers]).toEqual(['auto', []])
    expect(auto?.whyLine).toBeTruthy()

    // Every open finding rebutted, a re-run posts an auto verdict: no blocker.
    for (const hash of ['b7d2e8f1a043', 'c4a9f6b3e518', 'e81c5a7d3f92']) await endpoints.rebutReviewFinding(SESSION_IDS.review, hash, { rebuttalText: 'Handled.' })
    await endpoints.retriggerReview(SESSION_IDS.review)
    await harness.scheduler.advance(60_000)
    const rerun = (await endpoints.getReviewReadout(SESSION_IDS.review)).latestVerdict
    expect([rerun?.shippable, rerun?.blockers]).toEqual(['auto', []])
    // The re-run's own why-line: never the held verdict's reasons beside a ready-to-merge class.
    expect(rerun?.whyLine).not.toBe(held?.whyLine)
    expect(rerun?.whyLine).toBe('Every finding of the earlier review is answered, and this pass found nothing new.')
  })

  it('a re-run that leaves findings open says so in its own why-line, beside the blocker that counts them', async () => {
    const harness = open('admin')
    const held = (await endpoints.getReviewReadout(SESSION_IDS.review)).latestVerdict
    await endpoints.retriggerReview(SESSION_IDS.review)
    await harness.scheduler.advance(60_000)
    const rerun = (await endpoints.getReviewReadout(SESSION_IDS.review)).latestVerdict
    expect(rerun?.shippable).toBe('needs_human')
    expect(rerun?.blockers).toEqual([
      { input: 'open_findings', value: '1 high, 1 medium', level: 'needs_human' },
      { input: 'could_not_read', value: '1 high', level: 'needs_human' },
    ])
    expect(rerun?.whyLine).not.toBe(held?.whyLine)
    expect(rerun?.whyLine).toContain('still open (1 high, 1 medium)')
  })
})

describe('plan mode', () => {
  it('turns a revision into the next version once its turn ends: the one awaiting approval is superseded, and the inbox row follows', async () => {
    const harness = open('member')
    await endpoints.createTurn(SESSION_IDS.plan, { prompt: 'Keep the repository scope readable for a month', modelId: null, effort: null, planMode: true })
    await harness.scheduler.advance(60_000)
    const plans = (await endpoints.listPlans(SESSION_IDS.plan)).plans
    expect(plans.map((p) => [p.version, p.status])).toEqual([
      [1, 'superseded'],
      [2, 'superseded'],
      [3, 'awaiting_approval'],
    ])
    const rows = (await endpoints.listDecisionInbox()).items.filter((i) => i.planId !== null)
    expect(rows.map((r) => r.planId)).toEqual([plans[2]?.id])
    await expect(endpoints.approvePlan(SESSION_IDS.plan, PLAN_ID)).rejects.toMatchObject({ status: 409 })
  })

  it('rejects a plan once, and drops its inbox row', async () => {
    open('member')
    expect((await endpoints.rejectPlan(SESSION_IDS.plan, PLAN_ID)).status).toBe('rejected')
    await expect(endpoints.rejectPlan(SESSION_IDS.plan, PLAN_ID)).rejects.toMatchObject({ status: 409 })
    expect((await endpoints.listDecisionInbox()).items.some((i) => i.planId === PLAN_ID)).toBe(false)
  })
})

describe('the workflow run and its gate', () => {
  it('shows the needs-fix loop, and on approve opens the pull request in a live turn and completes the run', async () => {
    const harness = open('admin')
    const before = await endpoints.getWorkflowRun(WORKFLOW_RUN_ID)
    expect(before.stepRuns.map((s) => s.outcomeStatus)).toEqual(['ok', 'needs_fix', 'ok', 'ok'])
    expect((await endpoints.getSessionActivity(SESSION_IDS.workflow)).awaiting?.kind).toBe('workflow_step')
    const decided = await endpoints.decideWorkflowStep(WORKFLOW_RUN_ID, (await waitingAttempt()).id, { verdict: 'approve', text: null })
    expect([decided.stepRunStatus, decided.runStatus, decided.turnId === null]).toEqual(['completed', 'running', false])
    await expect(endpoints.decideWorkflowStep(WORKFLOW_RUN_ID, decided.stepRunId, { verdict: 'approve', text: null })).rejects.toMatchObject({ status: 409 })
    await harness.scheduler.advance(60_000)
    const after = await endpoints.getWorkflowRun(WORKFLOW_RUN_ID)
    expect([after.run.status, after.stepRuns.at(-1)?.status, after.stepRuns.at(-1)?.turnId]).toEqual(['completed', 'completed', decided.turnId])
    expect((await endpoints.listArtifacts(SESSION_IDS.workflow)).artifacts.some((a) => a.url === 'https://github.example/acme/payroll-api/pull/1222')).toBe(true)
    expect((await endpoints.getSessionActivity(SESSION_IDS.workflow)).activity).toBe('finished')
  })

  it('refuses a revise with no note, and a reject ends the run', async () => {
    open('maintainer')
    const attempt = await waitingAttempt()
    await expect(endpoints.decideWorkflowStep(WORKFLOW_RUN_ID, attempt.id, { verdict: 'revise', text: '  ' })).rejects.toMatchObject({ status: 400 })
    const rejected = await endpoints.decideWorkflowStep(WORKFLOW_RUN_ID, attempt.id, { verdict: 'reject', text: null })
    expect([rejected.stepRunStatus, rejected.runStatus, rejected.turnId]).toEqual(['failed', 'failed', null])
  })

  it('refuses an edit of a bound definition, and edits an unbound one as a new version', async () => {
    open('maintainer')
    const definitions = (await endpoints.listWorkflowDefinitions()).definitions
    const bound = definitions.find((d) => d.id === CUSTOM_DEFINITION_ID)
    const draft = definitions.find((d) => d.editRefusal === null)
    if (!bound || !draft) throw new Error('the seeded definitions are missing')
    expect(bound.editRefusal).toBe('bound')
    await expect(endpoints.putWorkflowDefinition(bound.id, { name: bound.name, steps: bound.steps })).rejects.toMatchObject({ status: 409 })
    expect((await endpoints.putWorkflowDefinition(draft.id, { name: 'Two-pass review, stricter', steps: draft.steps })).version).toBe(draft.version + 1)
  })
})

describe('Settings', () => {
  it('freezes autonomy once, shows it on the decision inbox, and audits both changes', async () => {
    open('admin')
    expect((await endpoints.postFreezeAutonomy(reason)).frozen).toBe(true)
    await expect(endpoints.postFreezeAutonomy(reason)).rejects.toMatchObject({ status: 409, message: 'autonomy is already frozen' })
    expect((await endpoints.listDecisionInbox()).autonomyFreeze.reason).toBe(reason.reason)
    await endpoints.postUnfreezeAutonomy()
    const actions = (await endpoints.listAuditLog({ limit: 5, offset: 0 })).entries.map((e) => e.action)
    expect(actions.slice(0, 2)).toEqual(['autonomy.unfrozen', 'autonomy.frozen'])
  })

  it('turns outbound GitHub off, which takes GitHub ingress off with it, and refuses a switch not writable at runtime', async () => {
    open('admin')
    const after = await endpoints.postTurnPlatformSwitchOff('outbound_github', reason)
    const ingress = after.switches.find((s) => s.name === 'ingress_github')
    expect([ingress?.effective, ingress?.turnedOff, ingress?.impliedOffBy]).toEqual([false, false, 'outbound_github'])
    await expect(endpoints.postTurnPlatformSwitchOff('mcp_dcr', reason)).rejects.toMatchObject({ status: 409 })
  })

  it('applies a role change at once, and never demotes the last administrator', async () => {
    open('admin')
    await endpoints.updateMemberRole('e7b5a6f8-5f6a-4b7c-8d84-9e0f1a2b3c05', { role: 'member' })
    await expect(endpoints.updateMemberRole(PERSONAS.admin.id, { role: 'maintainer' })).rejects.toMatchObject({ status: 409, message: 'cannot demote the last remaining admin' })
    await endpoints.updateMemberRole(PERSONAS.maintainer.id, { role: 'admin' })
    await endpoints.updateMemberRole(PERSONAS.admin.id, { role: 'viewer' })
    expect((await endpoints.getMe()).role).toBe('viewer')
    expect(await statusOf(() => endpoints.listMembers())).toBe(403)
  })

  it('completes a ChatGPT link on the demo clock, as a person entering the code would', async () => {
    const harness = open('member')
    expect((await endpoints.startChatGPTLink()).status).toBe('pending')
    await harness.scheduler.advance(15_000)
    expect((await endpoints.getChatGPTLinkStatus()).status).toBe('linked')
  })

  it('never answers a secret value, and refuses a name in a reserved namespace', async () => {
    open('admin')
    const created = await endpoints.createSandboxSecret(global, { name: 'GH_PACKAGES_TOKEN', value: 'demo-value' })
    expect(JSON.stringify(created)).not.toContain('demo-value')
    await expect(endpoints.createSandboxSecret(global, { name: 'NARVI_TOKEN', value: 'x' })).rejects.toMatchObject({ status: 400 })
    await expect(endpoints.createSandboxSecret(global, { name: 'GH_PACKAGES_TOKEN', value: 'x' })).rejects.toMatchObject({ status: 409 })
  })

  it('previews a template with its variables, and refuses a variable the template may not name', async () => {
    open('admin')
    expect((await endpoints.previewIntentTemplate({ name: 'intent_classifier_system', template: 'From {{surface}}.', vars: { surface: 'Slack' } })).assembled).toBe('From Slack.')
    await expect(endpoints.upsertIntentTemplate({ name: 'review_digest_footer', template: 'Hi {{surface}}' })).rejects.toMatchObject({ status: 400 })
  })
})

describe('repository settings', () => {
  it('revokes a repository, after which no session may start on it, and restores it once', async () => {
    open('admin')
    await endpoints.postRevokeRepoEntitlement('acme', 'payroll-api', { reason: 'Moving to the monorepo.' })
    const create = () => endpoints.createSession({ spawnSource: 'web', title: null, prompt: 'Tidy', repos: [{ name: 'acme/payroll-api', url: 'https://github.example/acme/payroll-api', branch: null }], modelId: null, effort: null, planMode: false })
    await expect(create()).rejects.toMatchObject({ status: 403 })
    await endpoints.postRestoreRepoEntitlement('acme', 'payroll-api')
    await expect(endpoints.postRestoreRepoEntitlement('acme', 'payroll-api')).rejects.toMatchObject({ status: 409 })
    expect((await create()).status).toBe('active')
  })

  it('makes a shadow repository live, and refuses one whose shadow-era rows are unhandled', async () => {
    open('admin')
    expect((await endpoints.postActivateShadowLedger('acme', 'storefront-web')).liveEgressEnabled).toBe(true)
    await expect(endpoints.postActivateShadowLedger('acme', 'billing-worker')).rejects.toMatchObject({ status: 409 })
  })

  it('refuses a zero review budget, which would read as unlimited', async () => {
    open('admin')
    await expect(endpoints.putReviewCostBudget('acme', 'payroll-api', { lightUsd: 0, deepUsd: null })).rejects.toMatchObject({ status: 400 })
  })
})

describe('analytics', () => {
  it('sums each day to the sessions created that day, and reads "not yet computed" for a repository with too few reviews', async () => {
    open('viewer')
    const platform = await endpoints.getPlatformAnalytics()
    const days = platform.sessionsPerDay ?? []
    expect(days.reduce((n, d) => n + d.createdCount + d.activeCount + d.completedCount + d.failedCount + d.cancelledCount, 0)).toBe(platform.sessionsTotal)
    expect((await endpoints.getReviewAnalytics('acme', 'narvi')).timeseriesComputed).toBe(false)
  })
})

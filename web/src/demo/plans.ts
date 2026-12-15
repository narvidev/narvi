// plans.ts fakes plan mode (technical plan §8.1, §12.2 item 3): every plan
// version of a session, with the rules the server applies to a decision.
// The plan session opens on v1, superseded by a "request changes", and v2,
// awaiting approval; approving starts the build, rejecting ends it, and a
// revision (a plan-mode turn from the composer or the plan screen's
// Request changes) proposes the next version once its turn ends,
// superseding the one awaiting approval, as the server's plan extraction
// does. The decision inbox row follows the plan awaiting approval.
import type { Plan, PlanStep } from '@narvi/contracts/rest-dtos'

import type { DemoBackend } from './backend'
import { otherRow } from './inbox'
import { caller, fail, forbidden, now, ok, route, type DemoRoute, type RouteContext } from './routing'
import { PLAN_ID, SESSION_IDS } from './sessions'

const HOUR = 3_600_000

const NOT_AWAITING = 'plan is not awaiting approval (already decided, or a stale id)'

function step(title: string, description: string, fileRefs: string[]): PlanStep {
  return { title, description, fileRefs }
}

function seedPlans(startMs: number): Plan[] {
  const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
  return [
    {
      id: 'a9e5c198-3d0b-4e8a-8b98-0c1d2e3f4a98',
      sessionId: SESSION_IDS.plan,
      version: 1,
      status: 'superseded',
      planModelId: 'anthropic/claude-opus-5',
      createdAt: iso(2.9 * HOUR),
      decidedAt: null,
      decidedBy: null,
      content: 'Plan v1: 1. move every secret from the repository scope to a new automation scope; 2. drop the repository scope; 3. tests.',
      structured: {
        steps: [
          step('Add the automation scope', 'A third scope beside repo and global.', ['internal/secrets/store.go']),
          step('Move every secret', 'One migration moves each automation secret and drops the repository rows.', ['migrations/000213_automation_secret_scope.up.sql']),
          step('Tests', 'Resolution order and the migration.', ['internal/secrets/store_test.go']),
        ],
        scopeEstimate: '3 files · 1 migration',
      },
      cut: null,
    },
    {
      id: PLAN_ID,
      sessionId: SESSION_IDS.plan,
      version: 2,
      status: 'awaiting_approval',
      planModelId: 'anthropic/claude-opus-5',
      createdAt: iso(2.5 * HOUR),
      decidedAt: null,
      decidedBy: null,
      content:
        "Plan v2, after your note on v1: 1. add an automation scope next to repo and global, resolved before both; 2. copy each automation's secrets once, in a migration that can run twice; 3. read automation secrets from the new scope only, behind a flag; 4. tests for the resolution order and the copy; 5. remove the flag once a week of runs is clean. Nothing is deleted from the repository scope.",
      structured: {
        steps: [
          step('Add the automation scope', 'A third scope next to repo and global, resolved before both, so an automation sees its own secret first.', ['internal/secrets/scope.go', 'internal/secrets/store.go']),
          step('Copy secrets once', "A migration copies each automation's secrets into its scope; it can run twice without duplicating a row.", ['migrations/000213_automation_secret_scope.up.sql']),
          step('Read from the new scope behind a flag', 'Automation runs read the new scope only while the flag is on; everything else is unchanged.', ['internal/automation/secrets.go', 'internal/platform/flags.go']),
          step('Tests', 'Table-driven tests for the resolution order, and the migration run twice.', ['internal/secrets/scope_test.go', 'migrations/migrate_test.go']),
          step('Remove the flag', 'After a week of clean runs, in a follow-up pull request.', []),
        ],
        scopeEstimate: '7 files · 1 migration · 1 flag',
      },
      cut: null,
    },
  ]
}

/** PlanState is the plans table the demo holds, every session's versions in one list. */
export class PlanState {
  private readonly plans: Plan[]

  constructor(startMs: number) {
    this.plans = seedPlans(startMs)
  }

  list(sessionId: string): Plan[] {
    return this.plans.filter((p) => p.sessionId === sessionId).sort((a, b) => a.version - b.version).map((p) => ({ ...p }))
  }

  find(sessionId: string, planId: string): Plan | null {
    return this.plans.find((p) => p.sessionId === sessionId && p.id === planId) ?? null
  }

  awaiting(sessionId: string): Plan | null {
    return this.plans.find((p) => p.sessionId === sessionId && p.status === 'awaiting_approval') ?? null
  }

  /**
   * propose records the plan a plan-mode turn of sessionId produced, at
   * iso: the next version, awaiting approval, superseding the one that
   * was; the decision inbox row moves to it.
   */
  propose(backend: DemoBackend, sessionId: string, planId: string, content: string, steps: PlanStep[], modelId: string | null, iso: string): void {
    const previous = this.awaiting(sessionId)
    if (previous) previous.status = 'superseded'
    const version = Math.max(0, ...this.plans.filter((p) => p.sessionId === sessionId).map((p) => p.version)) + 1
    const [first, ...rest] = steps
    this.plans.push({
      id: planId,
      sessionId,
      version,
      status: 'awaiting_approval',
      planModelId: modelId,
      createdAt: iso,
      decidedAt: null,
      decidedBy: null,
      content,
      structured: first ? { steps: [first, ...rest], scopeEstimate: `${steps.length} steps` } : null,
      cut: null,
    })
    backend.removeInboxRows((item) => item.sessionId === sessionId && item.planId !== null)
    const title = backend.session(sessionId)?.title ?? 'Plan'
    backend.addInboxRow(otherRow('awaiting_approval', `${title} · plan v${version}`, { planId, sessionId }))
  }

  decide(plan: Plan, status: 'approved' | 'rejected', by: string, iso: string): void {
    plan.status = status
    plan.decidedAt = iso
    plan.decidedBy = by
  }
}

/** The plan a decision names, once the server's checks pass: 404 for an unknown session, 403 for a role that may not decide it, 409 for a plan not awaiting approval. */
function decidable(ctx: RouteContext): Plan | ReturnType<typeof fail> {
  const { sessionId = '', planId = '' } = ctx.params
  if (ctx.backend.session(sessionId) === null) return fail(404, 'session not found')
  const refused = forbidden(ctx, 'approve_plan', ctx.backend.ownsOrJoined(sessionId))
  if (refused) return refused
  const plan = ctx.backend.plans.find(sessionId, planId)
  if (plan === null || plan.status !== 'awaiting_approval') return fail(409, NOT_AWAITING)
  return plan
}

function isPlan(value: Plan | ReturnType<typeof fail>): value is Plan {
  return 'version' in value
}

export const PLAN_ROUTES: readonly DemoRoute[] = [
  route('listPlans', 'GET', '/api/sessions/:sessionId/plans', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    return ctx.backend.session(sessionId) === null ? fail(404, 'session not found') : ok({ plans: ctx.backend.plans.list(sessionId) })
  }),
  route('approvePlan', 'POST', '/api/sessions/:sessionId/plans/:planId/approve', (ctx) => {
    const plan = decidable(ctx)
    if (!isPlan(plan)) return plan
    if (ctx.backend.busy(plan.sessionId)) return fail(409, 'a turn is already pending, dispatched, or processing for this session')
    ctx.backend.plans.decide(plan, 'approved', caller(ctx).id, now(ctx))
    ctx.backend.removeInboxRows((item) => item.planId === plan.id)
    return ok({ planId: plan.id, status: 'approved', turnId: ctx.backend.startApprovedBuild(plan.sessionId) })
  }),
  route('rejectPlan', 'POST', '/api/sessions/:sessionId/plans/:planId/reject', (ctx) => {
    const plan = decidable(ctx)
    if (!isPlan(plan)) return plan
    ctx.backend.plans.decide(plan, 'rejected', caller(ctx).id, now(ctx))
    ctx.backend.removeInboxRows((item) => item.planId === plan.id)
    return ok({ planId: plan.id, status: 'rejected', turnId: null })
  }),
]

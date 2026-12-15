// workflows.ts fakes the workflow editor and the workflow run view
// (technical plan §25.10-§25.12, §25.9): the three built-in definitions the
// migrations seed, a custom "build, audit, fix" bound to one repository, an
// unbound draft, the bindings, and one run on the workflow session that
// went round its needs-fix loop and now waits on a person after its second
// audit. A decision does what the engine does: approve opens the pull
// request in a live turn and completes the run, revise re-runs the audit
// with the person's note, reject fails the run. Edits and bindings follow
// the server's structural refusals (built-in, bound, run history) and its
// role rows.
import type { CreateWorkflowDefinitionRequest, PutWorkflowBindingRequest, UpdateWorkflowDefinitionRequest, WorkflowBinding, WorkflowDefinition, WorkflowRun, WorkflowStepDecideRequest, WorkflowStepDefinition, WorkflowStepRun } from '@narvi/contracts/rest-dtos'

import type { DemoBackend } from './backend'
import { body, caller, fail, forbidden, now, ok, route, type DemoRoute, type RouteContext } from './routing'
import type { DemoTurn, ScriptBuilder, StepCostSpec } from './script'
import { SESSION_IDS, WORKFLOW_STARTED_AGO_MS, WORKFLOW_TURNS } from './sessions'

const MINUTE = 60_000

type Lane = WorkflowDefinition['lane']
type StoredDefinition = Omit<WorkflowDefinition, 'editRefusal'>

const BUILT_IN = {
  review: '00000001-0000-4000-8000-000000000001',
  request: '00000002-0000-4000-8000-000000000002',
  plan: '00000003-0000-4000-8000-000000000003',
} as const

export const CUSTOM_DEFINITION_ID = '7d3a1e01-0001-4b2f-9c8d-1e2f3a4b5c01'
const DRAFT_DEFINITION_ID = '7d3a1e02-0002-4b2f-9c8d-1e2f3a4b5c02'

/** The custom definition's steps, by role in the loop. */
export const STEP = {
  implement: '7d3a1e11-1001-4b2f-9c8d-1e2f3a4b5c11',
  audit: '7d3a1e12-1002-4b2f-9c8d-1e2f3a4b5c12',
  fix: '7d3a1e13-1003-4b2f-9c8d-1e2f3a4b5c13',
  openPr: '7d3a1e14-1004-4b2f-9c8d-1e2f3a4b5c14',
} as const

export const WORKFLOW_RUN_ID = '8e4b2f6d-0001-4c3a-8d9e-2f3a4b5c6d01'

/** Offsets of the workflow run's attempts from the workflow session's start (./sessions.ts lays its history on the same clock). */
const ATTEMPT_TIMES = {
  implement: [6_000, 40_000],
  audit1: [50_000, 80_000],
  fix: [25 * MINUTE, 25 * MINUTE + 32_000],
  audit2: [25 * MINUTE + 40_000, 25 * MINUTE + 70_000],
} as const

function agentStep(id: string, order: number, promptTemplate: string, fields: Partial<WorkflowStepDefinition> = {}): WorkflowStepDefinition {
  return { id, order, kind: 'agent', modelId: null, effort: null, promptTemplate, executionScope: 'same_session', conversationContinuity: 'continue', hitlBefore: false, hitlAfter: false, edges: [], ...fields }
}

function seedDefinitions(startMs: number): StoredDefinition[] {
  const iso = (agoMs: number) => new Date(startMs - agoMs).toISOString()
  const seeded = '2026-03-02T09:00:00Z'
  const builtIn = (lane: Lane, id: string, stepId: string): StoredDefinition => ({
    id,
    lane,
    name: lane,
    isBuiltIn: true,
    version: 1,
    steps: [agentStep(stepId, 1, '{{prompt}}')],
    createdAt: seeded,
    updatedAt: seeded,
  })
  return [
    builtIn('review', BUILT_IN.review, '00000011-0000-4000-8000-000000000011'),
    builtIn('request', BUILT_IN.request, '00000021-0000-4000-8000-000000000021'),
    builtIn('plan', BUILT_IN.plan, '00000031-0000-4000-8000-000000000031'),
    {
      id: CUSTOM_DEFINITION_ID,
      lane: 'request',
      name: 'Build, audit, fix',
      isBuiltIn: false,
      version: 3,
      steps: [
        agentStep(STEP.implement, 1, '{{prompt}}', { canvasPosition: { x: 0, y: 160 } }),
        agentStep(STEP.audit, 2, 'Audit the change on this branch against the request. Report ok, needs_fix with every point to fix, or blocked.', {
          modelId: 'anthropic/claude-opus-5',
          effort: 'high',
          conversationContinuity: 'fresh',
          hitlAfter: true,
          requiresOutcome: true,
          edges: [
            { fromStepId: STEP.audit, onStatus: 'needs_fix', toStepId: STEP.fix },
            { fromStepId: STEP.audit, onStatus: 'ok', toStepId: STEP.openPr },
          ],
          canvasPosition: { x: 460, y: 0 },
        }),
        agentStep(STEP.fix, 3, 'Fix every point the audit reported, run the tests, and stop.', { edges: [{ fromStepId: STEP.fix, onStatus: 'ok', toStepId: STEP.audit }], canvasPosition: { x: 460, y: 620 } }),
        agentStep(STEP.openPr, 4, 'Push the branch and open the pull request, with the audit summary in its description.', { canvasPosition: { x: 920, y: 160 } }),
      ],
      createdAt: iso(21 * 24 * 60 * MINUTE),
      updatedAt: iso(6 * 24 * 60 * MINUTE),
    },
    {
      id: DRAFT_DEFINITION_ID,
      lane: 'review',
      name: 'Two-pass review',
      isBuiltIn: false,
      version: 1,
      steps: [
        agentStep('7d3a1e21-1101-4b2f-9c8d-1e2f3a4b5c21', 1, '{{prompt}}', { canvasPosition: { x: 0, y: 0 } }),
        agentStep('7d3a1e22-1102-4b2f-9c8d-1e2f3a4b5c22', 2, 'Challenge every finding of the first pass: keep only those the diff proves.', {
          modelId: 'anthropic/claude-opus-5',
          effort: 'max',
          conversationContinuity: 'fresh',
          canvasPosition: { x: 460, y: 0 },
        }),
      ],
      createdAt: iso(2 * 24 * 60 * MINUTE),
      updatedAt: iso(2 * 24 * 60 * MINUTE),
    },
  ]
}

function seedBindings(): WorkflowBinding[] {
  const seeded = '2026-03-02T09:00:00Z'
  const global = (lane: Lane, id: string): WorkflowBinding => ({ id, lane, repoFullName: null, workflowDefinitionId: BUILT_IN[lane], definitionVersion: 1, createdAt: seeded, updatedAt: seeded })
  return [
    global('review', '00000051-0000-4000-8000-000000000051'),
    global('request', '00000052-0000-4000-8000-000000000052'),
    global('plan', '00000053-0000-4000-8000-000000000053'),
    { id: '7d3a1e31-2001-4b2f-9c8d-1e2f3a4b5c31', lane: 'request', repoFullName: 'acme/payroll-api', workflowDefinitionId: CUSTOM_DEFINITION_ID, definitionVersion: 3, createdAt: '2026-12-09T10:12:00Z', updatedAt: '2026-12-09T10:12:00Z' },
  ]
}

function seedRun(startMs: number): { run: WorkflowRun; stepRuns: WorkflowStepRun[] } {
  const began = startMs - WORKFLOW_STARTED_AGO_MS
  const at = (offsetMs: number) => new Date(began + offsetMs).toISOString()
  const t = ATTEMPT_TIMES
  const tomas = 'b4e2d3c5-2c3d-4e4f-9a51-6b7c8d9e0f02'
  const attempt = (n: number, stepDefinitionId: string, turnId: string, [start, end]: readonly [number, number], fields: Partial<WorkflowStepRun>): WorkflowStepRun => ({
    id: `8e4b20${String(n).padStart(2, '0')}-01${String(n).padStart(2, '0')}-4c3a-8d9e-2f3a4b5c6d01`,
    workflowRunId: WORKFLOW_RUN_ID,
    stepDefinitionId,
    turnId,
    status: 'completed',
    outcomeStatus: 'ok',
    outcomeSummary: null,
    decision: null,
    decidedAt: null,
    decidedBy: null,
    createdAt: at(start),
    finishedAt: at(end),
    modelId: 'anthropic/claude-sonnet-5',
    costUsd: 0.21,
    ...fields,
  })
  return {
    run: { id: WORKFLOW_RUN_ID, sessionId: SESSION_IDS.workflow, lane: 'request', workflowDefinitionId: CUSTOM_DEFINITION_ID, definitionVersion: 3, status: 'running', createdAt: at(0), updatedAt: at(t.audit2[1]), finishedAt: null },
    stepRuns: [
      attempt(1, STEP.implement, WORKFLOW_TURNS.implement, t.implement, { outcomeSummary: 'Added a per-attempt idempotency key to payout retries, with tests for a retried timeout.', costUsd: 0.29 }),
      attempt(2, STEP.audit, WORKFLOW_TURNS.audit1, t.audit1, {
        outcomeStatus: 'needs_fix',
        outcomeSummary: 'The key is per attempt, so a retry after a provider timeout sends a new key and can pay twice. The key must be per payout. The new test retries a refused call, never a timeout.',
        decision: 'approve',
        decidedAt: at(t.fix[0] - 30_000),
        decidedBy: tomas,
        modelId: 'anthropic/claude-opus-5',
        costUsd: 0.47,
      }),
      attempt(3, STEP.fix, WORKFLOW_TURNS.fix, t.fix, { outcomeSummary: 'Keyed by payout id; a timeout retry now reuses the key. Added a test that times out the first call.', costUsd: 0.18 }),
      attempt(4, STEP.audit, WORKFLOW_TURNS.audit2, t.audit2, {
        status: 'awaiting_decision',
        outcomeSummary: 'Keys are per payout and reused on every retry; the timeout case is tested. Nothing left to fix.',
        finishedAt: null,
        modelId: 'anthropic/claude-opus-5',
        costUsd: 0.39,
      }),
    ],
  }
}

/** WorkflowState is the workflow tables the demo holds: definitions, bindings, and runs with their step attempts. */
export class WorkflowState {
  readonly definitions: StoredDefinition[]
  readonly bindings: WorkflowBinding[]
  readonly runs: WorkflowRun[]
  readonly stepRuns: WorkflowStepRun[]

  constructor(startMs: number) {
    this.definitions = seedDefinitions(startMs)
    this.bindings = seedBindings()
    const { run, stepRuns } = seedRun(startMs)
    this.runs = [run]
    this.stepRuns = stepRuns
  }

  /** editRefusal is the server's refusalReasonForMutation, in its order: built-in, bound, run history. */
  editRefusal(d: StoredDefinition): WorkflowDefinition['editRefusal'] {
    if (d.isBuiltIn) return 'built_in'
    if (this.bindings.some((b) => b.workflowDefinitionId === d.id)) return 'bound'
    if (this.runs.some((r) => r.workflowDefinitionId === d.id)) return 'has_runs'
    return null
  }

  wire(d: StoredDefinition): WorkflowDefinition {
    return { ...d, steps: [...d.steps], editRefusal: this.editRefusal(d) }
  }

  run(runId: string): WorkflowRun | null {
    return this.runs.find((r) => r.id === runId) ?? null
  }

  attempts(runId: string): WorkflowStepRun[] {
    return this.stepRuns.filter((s) => s.workflowRunId === runId).sort((a, b) => (a.createdAt < b.createdAt ? -1 : a.createdAt > b.createdAt ? 1 : 0))
  }

  /** awaiting is the attempt of sessionId's runs that waits on a decision, or null. */
  awaiting(sessionId: string): WorkflowStepRun | null {
    const runIds = new Set(this.runs.filter((r) => r.sessionId === sessionId).map((r) => r.id))
    return this.stepRuns.find((s) => runIds.has(s.workflowRunId) && s.status === 'awaiting_decision') ?? null
  }

  /** startAttempt opens a running attempt of step on run, as the turn turnId: the engine's dispatch of a step. */
  startAttempt(backend: DemoBackend, run: WorkflowRun, stepDefinitionId: string, turnId: string, modelId: string | null, iso: string): WorkflowStepRun {
    const attempt: WorkflowStepRun = {
      id: backend.nextId(),
      workflowRunId: run.id,
      stepDefinitionId,
      turnId,
      status: 'running',
      outcomeStatus: null,
      outcomeSummary: null,
      decision: null,
      decidedAt: null,
      decidedBy: null,
      createdAt: iso,
      finishedAt: null,
      modelId,
      costUsd: null,
    }
    this.stepRuns.push(attempt)
    this.touch(run, iso)
    return attempt
  }

  /** finishAttempt records the outcome an attempt's turn posted when it ended: the step's gate opens when it has one after it, else the run moves on (or completes after the last step). */
  finishAttempt(attemptId: string, outcome: NonNullable<WorkflowStepRun['outcomeStatus']>, summary: string, costUsd: number, iso: string): void {
    const attempt = this.stepRuns.find((s) => s.id === attemptId)
    const run = attempt ? this.run(attempt.workflowRunId) : null
    if (!attempt || !run) return
    const step = this.definitions.find((d) => d.id === run.workflowDefinitionId)?.steps.find((s) => s.id === attempt.stepDefinitionId)
    attempt.outcomeStatus = outcome
    attempt.outcomeSummary = summary
    attempt.costUsd = costUsd
    if (step?.hitlAfter) {
      attempt.status = 'awaiting_decision'
    } else {
      attempt.status = 'completed'
      attempt.finishedAt = iso
      if (step?.id === STEP.openPr) {
        run.status = 'completed'
        run.finishedAt = iso
      }
    }
    this.touch(run, iso)
  }

  touch(run: WorkflowRun, iso: string): void {
    run.updatedAt = iso
  }
}

const COST: StepCostSpec = { input: 18_200, output: 1_240, cached: 12_900, usd: 0.0911 }

/** The open-PR step's turn, after a person approves the second audit: the push, the pull request, the run's end. */
function openPullRequestScript(b: ScriptBuilder, turn: DemoTurn, attemptId: string): void {
  b.wait(800).dispatch(turn)
  b.message().stepStart()
  b.say('The audit passed. Pushing the branch and opening the pull request with the audit summary in its description.')
  b.tool('bash', { command: 'git push -u origin narvi/idempotent-payout-retries' }, "branch 'narvi/idempotent-payout-retries' set up to track 'origin/narvi/idempotent-payout-retries'.", { ms: 1_600 })
  b.pullRequest('acme/payroll-api', 1222, 'narvi/idempotent-payout-retries', '6e3c9a1f4b7d20e8c5a2f9d6b3e0a7c41d8f5b29')
  b.say('Opened acme/payroll-api#1222: payout retries reuse one idempotency key per payout, and the timeout case is tested.')
  b.stepFinish(COST)
  b.end('completed')
  b.effect((backend, iso) => backend.workflows.finishAttempt(attemptId, 'ok', 'Opened acme/payroll-api#1222.', 0.09, iso))
}

/** The audit re-run a person's revise asked for, with their note folded in: it passes, and waits on the gate again. */
function reviseAuditScript(b: ScriptBuilder, turn: DemoTurn, attemptId: string, note: string): void {
  b.wait(800).dispatch(turn)
  b.message().stepStart()
  const excerpt = note.length > 80 ? `${note.slice(0, 77)}...` : note
  b.say(`Auditing again, with your note: "${excerpt}"`)
  b.tool('read', { filePath: 'internal/payout/retry.go' }, 'func (r *Retrier) Do(ctx context.Context, p Payout) error {\n\tkey := p.IdempotencyKey()', { ms: 700 })
  b.tool('bash', { command: 'go test ./internal/payout/...' }, 'ok  \tacme/payroll-api/internal/payout\t1.904s', { ms: 3_200 })
  b.say('Still ok: the note is covered by the per-payout key and its tests. (This is the demo: the reply is scripted.)')
  b.stepFinish(COST)
  b.end('completed')
  b.effect((backend, iso) => backend.workflows.finishAttempt(attemptId, 'ok', `Re-audited with the note "${excerpt}": nothing left to fix.`, 0.31, iso))
}

function definitionChecks(steps: unknown): string | null {
  if (!Array.isArray(steps) || steps.length === 0) return 'steps is required and must be non-empty'
  return null
}

export const WORKFLOW_ROUTES: readonly DemoRoute[] = [
  route('listWorkflowDefinitions', 'GET', '/api/workflow-definitions', (ctx) => {
    const refused = forbidden(ctx, 'manage_workflow_definitions')
    if (refused) return refused
    const w = ctx.backend.workflows
    return ok({ definitions: w.definitions.map((d) => w.wire(d)) })
  }),
  route('createWorkflowDefinition', 'POST', '/api/workflow-definitions', (ctx) => {
    const refused = forbidden(ctx, 'manage_workflow_definitions')
    if (refused) return refused
    const w = ctx.backend.workflows
    const req = body<CreateWorkflowDefinitionRequest>(ctx)
    const name = typeof req.name === 'string' ? req.name.trim() : ''
    if (name === '') return fail(400, 'name is required')
    const at = now(ctx)
    let lane: Lane
    let steps: WorkflowStepDefinition[]
    if (req.sourceDefinitionId) {
      const source = w.definitions.find((d) => d.id === req.sourceDefinitionId)
      if (!source) return fail(404, 'source workflow definition not found')
      lane = source.lane
      const ids = new Map(source.steps.map((s) => [s.id, ctx.backend.nextId()]))
      steps = source.steps.map((s) => ({ ...s, id: ids.get(s.id) ?? s.id, edges: s.edges.map((e) => ({ ...e, fromStepId: ids.get(e.fromStepId) ?? e.fromStepId, toStepId: ids.get(e.toStepId) ?? e.toStepId })) }))
    } else {
      if (!req.lane) return fail(400, 'lane is required when sourceDefinitionId is null')
      const problem = definitionChecks(req.steps)
      if (problem) return fail(400, `${problem} when sourceDefinitionId is null`)
      lane = req.lane
      steps = [...(req.steps ?? [])]
    }
    if (w.definitions.some((d) => d.lane === lane && d.name === name)) return fail(409, `a workflow definition named "${name}" already exists for this lane`)
    const [first, ...rest] = steps
    if (!first) return fail(400, 'steps is required and must be non-empty')
    const created = { id: ctx.backend.nextId(), lane, name, isBuiltIn: false, version: 1, steps: [first, ...rest] as WorkflowDefinition['steps'], createdAt: at, updatedAt: at }
    w.definitions.push(created)
    return ok(w.wire(created), 201)
  }),
  route('putWorkflowDefinition', 'PUT', '/api/workflow-definitions/:definitionId', (ctx) => {
    const refused = forbidden(ctx, 'manage_workflow_definitions')
    if (refused) return refused
    const w = ctx.backend.workflows
    const d = w.definitions.find((x) => x.id === ctx.params.definitionId)
    if (!d) return fail(404, 'workflow definition not found')
    const req = body<UpdateWorkflowDefinitionRequest>(ctx)
    const name = typeof req.name === 'string' ? req.name.trim() : ''
    if (name === '') return fail(400, 'name is required')
    const problem = definitionChecks(req.steps)
    if (problem || !req.steps) return fail(400, problem ?? 'steps is required and must be non-empty')
    switch (w.editRefusal(d)) {
      case 'built_in':
        return fail(409, 'workflow definition is built-in: built-in definitions cannot be edited or deleted, even by an admin -- duplicate it (POST /api/workflow-definitions with sourceDefinitionId) and edit the copy instead')
      case 'bound':
        return fail(409, 'workflow definition is bound: it is referenced by at least one workflow binding and cannot be edited or deleted while bound, even by an admin -- duplicate it, edit the copy, then have an admin activate the copy instead')
      case 'has_runs':
        return fail(409, 'workflow definition has run history: it has been used by at least one workflow run and cannot be edited or deleted -- duplicate it and edit the copy instead')
      case null:
        break
    }
    if (w.definitions.some((x) => x.id !== d.id && x.lane === d.lane && x.name === name)) return fail(409, `a workflow definition named "${name}" already exists for this lane`)
    Object.assign(d, { name, steps: req.steps, version: d.version + 1, updatedAt: now(ctx) })
    return ok(w.wire(d))
  }),
  route('listWorkflowBindings', 'GET', '/api/workflow-bindings', (ctx) => {
    const refused = forbidden(ctx, 'manage_workflow_definitions')
    if (refused) return refused
    return ok({ bindings: ctx.backend.workflows.bindings.map((b) => ({ ...b })) })
  }),
  route('putWorkflowBinding', 'PUT', '/api/workflow-bindings', (ctx) => {
    const refused = forbidden(ctx, 'activate_workflow_binding')
    if (refused) return refused
    const w = ctx.backend.workflows
    const req = body<PutWorkflowBindingRequest>(ctx)
    const d = w.definitions.find((x) => x.id === req.workflowDefinitionId)
    if (!d) return fail(404, 'workflow definition not found')
    if (d.lane !== req.lane) return fail(400, "workflowDefinitionId's own lane does not match the requested binding lane")
    const repoFullName = req.repoFullName ?? null
    if (repoFullName !== null && repoFullName.trim() === '') return fail(400, 'repoFullName must be non-empty, or null for the global binding')
    const at = now(ctx)
    const existing = w.bindings.find((b) => b.lane === d.lane && b.repoFullName === repoFullName)
    const binding: WorkflowBinding = existing
      ? Object.assign(existing, { workflowDefinitionId: d.id, definitionVersion: d.version, updatedAt: at })
      : { id: ctx.backend.nextId(), lane: d.lane, repoFullName, workflowDefinitionId: d.id, definitionVersion: d.version, createdAt: at, updatedAt: at }
    if (!existing) w.bindings.push(binding)
    ctx.backend.audit(caller(ctx).id, 'workflow_binding.activated', 'workflow_binding', binding.id, { lane: binding.lane, repoFullName, workflowDefinitionId: d.id, definitionVersion: d.version })
    return ok({ ...binding })
  }),
  route('listSessionWorkflowRuns', 'GET', '/api/sessions/:sessionId/workflow-runs', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, 'session not found')
    const runs = ctx.backend.workflows.runs.filter((r) => r.sessionId === sessionId).sort((a, b) => (a.createdAt < b.createdAt ? 1 : -1))
    return ok({ runs: runs.map((r) => ({ ...r })) })
  }),
  route('getWorkflowRun', 'GET', '/api/workflow-runs/:runId', (ctx) => {
    const run = ctx.backend.workflows.run(ctx.params.runId ?? '')
    if (!run) return fail(404, 'workflow run not found')
    return ok({ run: { ...run }, stepRuns: ctx.backend.workflows.attempts(run.id).map((s) => ({ ...s })) })
  }),
  route('decideWorkflowStep', 'POST', '/api/workflow-runs/:runId/steps/:stepRunId/decide', (ctx) => {
    const w = ctx.backend.workflows
    const req = body<WorkflowStepDecideRequest>(ctx)
    if (req.verdict !== 'approve' && req.verdict !== 'reject' && req.verdict !== 'revise') return fail(400, 'unrecognized verdict')
    const text = typeof req.text === 'string' ? req.text.trim() : ''
    if (req.verdict === 'revise' && text === '') return fail(400, 'revise requires non-empty text')
    const run = w.run(ctx.params.runId ?? '')
    if (!run) return fail(404, 'workflow run not found')
    const attempt = w.stepRuns.find((s) => s.id === ctx.params.stepRunId && s.workflowRunId === run.id)
    if (!attempt) return fail(404, 'workflow step run not found')
    if (forbidden(ctx, 'decide_workflow_step', ctx.backend.ownsOrJoined(run.sessionId))) return fail(403, 'not authorized to decide this workflow step')
    if (attempt.status !== 'awaiting_decision') return fail(409, 'workflow step is not awaiting decision (already decided, or a stale id)')
    const me = caller(ctx)
    const at = now(ctx)
    Object.assign(attempt, { decision: req.verdict, decidedAt: at, decidedBy: me.id, finishedAt: at })
    if (req.verdict === 'reject') {
      attempt.status = 'failed'
      Object.assign(run, { status: 'failed', finishedAt: at })
      w.touch(run, at)
      return ok({ stepRunId: attempt.id, stepRunStatus: 'failed', runStatus: 'failed', turnId: null })
    }
    attempt.status = 'completed'
    const revise = req.verdict === 'revise'
    const stepId = revise ? attempt.stepDefinitionId : STEP.openPr
    const modelId = revise ? 'anthropic/claude-opus-5' : 'anthropic/claude-sonnet-5'
    const turn = ctx.backend.queueTurn(run.sessionId, { modelId, effort: 'high', planMode: false })
    const next = w.startAttempt(ctx.backend, run, stepId, turn.turnId, modelId, at)
    ctx.backend.enqueue(run.sessionId, (b) => (revise ? reviseAuditScript(b, turn, next.id, text) : openPullRequestScript(b, turn, next.id)))
    return ok({ stepRunId: attempt.id, stepRunStatus: 'completed', runStatus: run.status, turnId: turn.turnId })
  }),
  route('getSessionActivity', 'GET', '/api/sessions/:sessionId/status', (ctx: RouteContext) => {
    const activity = ctx.backend.activity(ctx.params.sessionId ?? '')
    return activity === null ? fail(404, 'session not found') : ok(activity)
  }),
]

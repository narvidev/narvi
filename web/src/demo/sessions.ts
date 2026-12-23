// The demo's sessions: who started them, from where, on which repository,
// what already happened in them (a history script laid down in the past
// when the demo starts) and what happens live (scripts the backend plays
// on a timer: one at start, the others in answer to an action). Fictional
// `acme` repositories; every link points at github.example, a reserved
// domain that never resolves.
import type { Session } from '@narvi/contracts/rest-dtos'

import { PERSONAS } from './personas'
import { ScriptBuilder, type DemoTurn, type StepCostSpec } from './script'

export const SESSION_IDS = {
  live: 'e1a7c3f0-5b2d-4c8e-9f10-2a3b4c5d6e11',
  failed: 'f2b8d4a1-6c3e-4d9f-8a21-3b4c5d6e7f22',
  plan: 'a3c9e5b2-7d4f-4e1a-9b32-4c5d6e7f8a33',
  review: 'b4d0f6c3-8e5a-4f2b-8c43-5d6e7f8a9b44',
  done: 'c5e1a7d4-9f6b-4a3c-9d54-6e7f8a9b0c55',
  release: 'd6f2b8e5-0a7c-4b4d-8e65-7f8a9b0c1d66',
  cancelled: 'e7a3c9f6-1b8d-4c5e-9f76-8a9b0c1d2e77',
  mcp: 'f8b4d0a7-2c9e-4d6f-8a87-9b0c1d2e3f88',
  workflow: 'a9c5e1b8-3d0f-4e7a-9b98-0c1d2e3f4a99',
  /** A turn of eight steps, which the Summary folds, whose pull request's code review asks for a person and is in nobody's decision inbox. */
  folded: '4b7e2d91-6a3c-4f8e-9d10-7c2b5e8f1a24',
  /** More turns than GET /api/sessions/:id/turns lists (platform.MaxTurnsListed): its read is truncated, so no turn is named by its number. */
  long: '5c8f3ea2-7b4d-4a9f-8e21-8d3c6f9a2b35',
  /** Decided by the model router in shadow (./router.ts): its chip says what it would have run. */
  routedInShadow: '6d9a4fb3-8c5e-4bad-9f32-9e4d7a0b3c46',
  /** Routed at enforcing, its third turn naming its own model: its chip says the pick did not run that turn. */
  routedOffPick: '7eab50c4-9d6f-4cbe-8a43-af5e8b1c4d57',
} as const

/** The folded session's pull request head, which its stored review was posted against (./review.ts). */
export const FOLDED_HEAD = '6e2b9d4f1a7c30e5b8d2f6a9c4e1b7d03f5a8c62'

/** How many turns the long session ran: one more than the turns read lists. */
export const LONG_SESSION_TURNS = 501

export const PLAN_ID = 'a9e5c199-3d0b-4e8a-8b98-0c1d2e3f4a99'
export const FAILED_TURN_ID = 'b0f6d2a8-4e1c-4f9b-9ca9-1d2e3f4a5b10'
const CANCELLED_TURN_ID = 'c1a7e3b9-5f2d-4a0c-8dba-2e3f4a5b6c21'

/** The turns the workflow session's history ran, one per step attempt of its run (./workflows.ts), so each attempt's turnId names a turn the session lists. */
export const WORKFLOW_TURNS = {
  implement: '9f5c3a01-0001-4d4b-9e0f-3a4b5c6d7e01',
  audit1: '9f5c3a02-0002-4d4b-9e0f-3a4b5c6d7e02',
  fix: '9f5c3a03-0003-4d4b-9e0f-3a4b5c6d7e03',
  audit2: '9f5c3a04-0004-4d4b-9e0f-3a4b5c6d7e04',
} as const

/** How long before the demo starts the workflow session began: its run's attempts are dated from then. */
export const WORKFLOW_STARTED_AGO_MS = 2 * 60 * 60_000

const MINUTE = 60_000
const HOUR = 60 * MINUTE

function repo(name: string): Session['repos'][number] {
  return { name, url: `https://github.example/${name}`, branch: null }
}

const COST_SMALL: StepCostSpec = { input: 9_400, output: 520, cached: 6_100, usd: 0.0384 }
const COST_MEDIUM: StepCostSpec = { input: 21_800, output: 1_460, cached: 15_200, usd: 0.1026 }
const COST_LARGE: StepCostSpec = { input: 34_600, output: 2_910, cached: 24_800, usd: 0.1873 }
const COST_TINY: StepCostSpec = { input: 3_100, output: 140, cached: 2_600, usd: 0.0031 }

/** A turn of a session's history or of its live script: the model and effort it ran with (the catalogue the demo serves names them). */
function turn(modelId: string, effort: string | null, options: { turnId?: string; planMode?: boolean } = {}): DemoTurn {
  return { turnId: options.turnId ?? null, modelId: `anthropic/${modelId}`, effort, planMode: options.planMode ?? false }
}

/** A turn that names no model: what a routed session's turns are, one at a time. */
const UNNAMED_TURN: DemoTurn = { turnId: null, modelId: null, effort: null, planMode: false }

const BOOT = [
  { phase: 'cloning the repository', ms: 1_600 },
  { phase: 'restoring the dependency cache', ms: 1_300 },
  { phase: 'running the repository setup hook', ms: 1_900 },
] as const

export interface DemoSessionSeed {
  session: Omit<Session, 'updatedAt' | 'sandboxStatus'>
  /** How long before the demo starts the history script began. */
  startedAgoMs: number
  history: (b: ScriptBuilder) => void
  /** The id of the newest turn's request, as the subscribe reply names it. */
  correlationId: string | null
}

function base(id: string, title: string | null, repoName: string, createdBy: string, spawnSource: Session['spawnSource'], status: Session['status']): DemoSessionSeed['session'] {
  return {
    id,
    title,
    status,
    failureReason: null,
    archived: false,
    spawnSource,
    createdBy,
    createdAt: '',
    repos: [repo(repoName)],
    buildModelId: null,
    buildEffort: null,
    runtime: 'opencode',
  }
}

/** The live session's first turn: the model and effort it asks for, queued when the demo opens (DemoBackend), as the server holds a turn pending until its sandbox takes it. */
export const LIVE_TURN = { modelId: 'anthropic/claude-sonnet-5', effort: 'high', planMode: false } as const

/** The session that runs live from the moment the demo opens (t, its queued turn): a boot, three steps of tool calls with a sub-agent lane, a pull request. */
export function liveSessionScript(b: ScriptBuilder, t: DemoTurn): void {
  b.wait(1_500).boot(BOOT)
  b.dispatch(t)
  b.message().stepStart()
  b.say("I'll start with the export handler and the middleware it sits behind, then put a per-tenant token bucket in front of it.")
  b.tool('read', { filePath: 'internal/export/handler.go' }, 'package export\n\n// Handler streams one tenant\'s payroll export as CSV.\nfunc (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {', { ms: 700 })
  b.tool('grep', { pattern: 'Limiter|TokenBucket', path: 'internal/' }, 'internal/httpx/limiter.go:14: type Limiter interface {\ninternal/httpx/limiter.go:31: func NewTokenBucket(rate float64, burst int) Limiter {', { ms: 900 })
  b.tool('read', { filePath: 'internal/httpx/limiter.go' }, 'package httpx\n\n// Limiter decides whether one more request may pass now.\ntype Limiter interface {\n\tAllow(key string) bool\n}', { ms: 600 })
  b.stepFinish(COST_MEDIUM)
  b.title('Add per-tenant rate limiting to the export API')
  b.stepStart()
  b.say('There is already a token bucket in internal/httpx, but it is keyed globally. I will key it by tenant, cap the export route at 30 requests a minute per tenant, and answer 429 with a Retry-After header past that.')
  b.tool('edit', { filePath: 'internal/httpx/limiter.go', change: 'key buckets by tenant ID' }, 'Applied 1 edit (+38 -6)', { ms: 1_100 })
  b.tool('edit', { filePath: 'internal/export/routes.go', change: 'wrap the export route' }, 'Applied 1 edit (+9 -1)', { ms: 800 })
  b.tool('task', { description: 'Write table-driven tests for the per-tenant limiter', subagent_type: 'general' }, 'Added 6 cases to internal/httpx/limiter_test.go; all pass.', {
    ms: 6_500,
    subTask: { label: 'Write table-driven tests for the per-tenant limiter', agentType: 'general', outcome: 'completed' },
  })
  b.tool('bash', { command: 'go test ./internal/httpx/... ./internal/export/...' }, 'ok  \tacme/payroll-api/internal/httpx\t0.412s\nok  \tacme/payroll-api/internal/export\t1.087s', { ms: 4_200 })
  b.stepFinish(COST_LARGE)
  b.stepStart()
  b.say('Tests pass. Pushing the branch and opening a pull request.', { everyMs: 300 })
  b.tool('bash', { command: 'git push -u origin narvi/per-tenant-export-limit' }, "branch 'narvi/per-tenant-export-limit' set up to track 'origin/narvi/per-tenant-export-limit'.", { ms: 1_800 })
  b.pullRequest('acme/payroll-api', 1217, 'narvi/per-tenant-export-limit', '3f9c2a71d4e8b05c6a2f9e13d7b4c8a05e1f2d36')
  b.say('Opened acme/payroll-api#1217: the export route now allows 30 requests a minute per tenant and answers 429 with Retry-After past that. The new tests cover a burst, the refill, and two tenants that share nothing.')
  b.stepFinish(COST_SMALL)
  b.end('completed')
}

/** The failed session's resume (t, the turn Resume sent): a fresh sandbox (the next generation) boots, and the turn finishes the work the deadline cut short. */
export function resumeFailedScript(b: ScriptBuilder, t: DemoTurn): void {
  b.nextGeneration()
  b.session({ status: 'active', failureReason: null })
  b.wait(600).boot([
    { phase: 'cloning the repository', ms: 1_400 },
    { phase: 'checking out narvi/new-pdf-renderer', ms: 900 },
    { phase: 'running the repository setup hook', ms: 1_600 },
  ])
  b.dispatch(t)
  b.message().stepStart()
  b.say('Picking up where the previous turn stopped. The full-year backfill render ran past the turn deadline, so this time I will compare the two renderers on a sample of 200 invoices.')
  b.tool('bash', { command: 'python scripts/render_backfill.py --sample 200 --compare' }, 'rendered 200 invoices with both renderers\npage counts match on 200/200, totals match on 200/200', { ms: 5_200 })
  b.tool('edit', { filePath: 'jobs/invoice_pdf.py', change: 'switch to the new renderer' }, 'Applied 1 edit (+14 -22)', { ms: 900 })
  b.tool('bash', { command: 'python -m pytest tests/invoice -q' }, '14 passed in 5.8s', { ms: 3_600 })
  b.stepFinish(COST_LARGE)
  b.stepStart()
  b.pullRequest('acme/billing-worker', 342, 'narvi/new-pdf-renderer', '8b1e4d7a2c9f60e3b5d8a1c4f7e2b9d06a3c5e18')
  b.say('Opened acme/billing-worker#342. The invoice job renders with the new renderer; the 200-invoice comparison and the invoice tests are green.')
  b.stepFinish(COST_SMALL)
  b.end('completed')
}

/** The build that starts once the plan is approved (t, the turn the approval dispatches). */
export function approvedPlanBuildScript(b: ScriptBuilder, t: DemoTurn): void {
  b.wait(800).dispatch(t)
  b.message().stepStart()
  b.say('Building the approved plan: secrets move from the repository scope to a scope per automation, with a one-time copy for the automations that exist today.')
  b.tool('edit', { filePath: 'internal/secrets/scope.go', change: 'add the automation scope' }, 'Applied 1 edit (+46 -3)', { ms: 1_200 })
  b.tool('edit', { filePath: 'migrations/000213_automation_secret_scope.up.sql', change: 'new migration' }, 'Created file (+28)', { ms: 900 })
  b.tool('bash', { command: 'go test ./internal/secrets/...' }, 'ok  \tacme/payroll-api/internal/secrets\t2.341s', { ms: 4_000 })
  b.stepFinish(COST_LARGE)
  b.stepStart()
  b.pullRequest('acme/payroll-api', 1219, 'narvi/per-automation-secrets', '5d2a8f1c7e4b09d3a6c1f8e5b2d7a40c9e6f3b81')
  b.say('Opened acme/payroll-api#1219 with the new scope, the migration and its tests.')
  b.stepFinish(COST_SMALL)
  b.end('completed')
}

/** What a turn about to run finds: no sandbox yet (a new session), one that is gone (stopped or failed), or a warm one. */
export type SandboxState = 'none' | 'gone' | 'warm'

/** bootFor boots the sandbox a turn needs: the session's first, or a fresh generation after the last one went. */
function bootFor(b: ScriptBuilder, sandbox: SandboxState): void {
  if (sandbox === 'warm') {
    b.wait(700)
    return
  }
  if (sandbox === 'gone') b.nextGeneration()
  b.wait(500).boot(BOOT)
}

/** planSteps is the plan a scripted plan-mode turn proposes for prompt: its text, and the steps the plan screen numbers. */
export function planSteps(prompt: string): { content: string; steps: { title: string; description: string; fileRefs: string[] }[] } {
  const excerpt = prompt.length > 80 ? `${prompt.slice(0, 77)}...` : prompt
  const steps = [
    { title: 'Read the code this touches', description: `Find every caller and test around "${excerpt}".`, fileRefs: [] },
    { title: 'Make the change behind a flag', description: 'The change lands dark, so it can ship before it is turned on.', fileRefs: [] },
    { title: 'Add tests', description: 'Table-driven, one case per behaviour the change adds.', fileRefs: [] },
    { title: 'Open a pull request', description: 'With the flag and how to turn it on in its description.', fileRefs: [] },
  ]
  const content = `Plan for "${excerpt}": ${steps.map((s, i) => `${i + 1}. ${s.title.toLowerCase()}`).join('; ')}. (This is the demo: the plan is scripted, and no repository changes.)`
  return { content, steps }
}

/** A follow-up turn (t) sent from the composer: the sandbox it needs boots first. A plan-mode turn writes a plan (planSteps), which the backend records as the session's next plan version when the turn ends. */
export function followUpScript(b: ScriptBuilder, prompt: string, t: DemoTurn, sandbox: SandboxState): void {
  bootFor(b, sandbox)
  b.dispatch(t)
  const excerpt = prompt.length > 80 ? `${prompt.slice(0, 77)}...` : prompt
  b.message().stepStart()
  if (t.planMode) {
    b.say(planSteps(prompt).content)
    b.stepFinish(COST_SMALL)
    b.end('completed')
    return
  }
  b.say(`Looking into "${excerpt}".`, { everyMs: 300 })
  b.tool('read', { filePath: 'README.md' }, '# acme service\n\nRun `make test` before opening a pull request.', { ms: 700 })
  b.tool('bash', { command: 'make test' }, 'ok   all packages passed', { ms: 3_000 })
  b.stepFinish(COST_MEDIUM)
  b.stepStart()
  b.say('Done. This is the demo: the reply is scripted, and no repository changes.')
  b.stepFinish(COST_SMALL)
  b.end('completed')
}

/** A re-run of the session's review (t, the turn Re-run review queued): it reads the pull request again and posts its verdict, which the backend records when the turn ends. */
export function reviewRerunScript(b: ScriptBuilder, t: DemoTurn, sandbox: SandboxState): void {
  if (sandbox === 'warm') b.wait(700)
  else {
    if (sandbox === 'gone') b.nextGeneration()
    b.wait(500).boot([{ phase: 'checking out the pull request head', ms: 1_200 }])
  }
  b.dispatch(t)
  b.message().stepStart()
  b.say('Re-running the review on the pull request\'s current head: the diff, the open findings, and the tests.')
  b.tool('bash', { command: 'npm test -- webhooks' }, 'Tests: 11 passed, 11 total', { ms: 3_800 })
  b.say('Posted the verdict again: the findings still open are unchanged. (This is the demo: the review is scripted.)')
  b.stepFinish(COST_MEDIUM)
  b.end('completed')
}

/** The folded session's one turn: eight steps, a failed test run among them, and the pull request at the end (the Summary keeps the first step, the last two, the failure and the pull request). */
function foldedSessionHistory(b: ScriptBuilder): void {
  b.boot(BOOT)
  b.dispatch(turn('claude-sonnet-5', 'medium'))
  b.message().stepStart()
  b.say('Reading how the payroll export calls the provider, and what it does when a call times out.')
  b.tool('read', { filePath: 'internal/export/provider.go' }, 'func (c *Client) Export(ctx context.Context, run Run) error {', { ms: 600 })
  b.stepFinish(COST_SMALL)
  b.stepStart()
  b.say('A timed-out call is reported as failed and never tried again, so one slow answer fails the whole run.')
  b.tool('grep', { pattern: 'context.DeadlineExceeded', path: 'internal/export/' }, '2 matches in 1 file', { ms: 400 })
  b.stepFinish(COST_SMALL)
  b.stepStart()
  b.say('Retrying once on a timeout, with the idempotency key of the first call, so the provider never runs an export twice.')
  b.tool('edit', { filePath: 'internal/export/provider.go', change: 'retry once on a timeout' }, 'Applied 1 edit (+24 -3)', { ms: 900 })
  b.stepFinish(COST_MEDIUM)
  b.stepStart()
  b.say('Running the export tests.')
  b.tool('bash', { command: 'go test ./internal/export/...' }, '--- FAIL: TestExportRetry (0.31s)\n    retry_test.go:42: want 2 calls, got 3\nFAIL', { ms: 3_100, isError: true })
  b.stepFinish(COST_SMALL)
  b.stepStart()
  b.say('The retry counted the first call twice: the attempt counter starts at one now.')
  b.tool('edit', { filePath: 'internal/export/provider.go', change: 'count attempts from one' }, 'Applied 1 edit (+1 -1)', { ms: 600 })
  b.stepFinish(COST_SMALL)
  b.stepStart()
  b.say('Running the export tests again.')
  b.tool('bash', { command: 'go test ./internal/export/...' }, 'ok  \tacme/payroll-api/internal/export\t1.204s', { ms: 2_800 })
  b.stepFinish(COST_SMALL)
  b.stepStart()
  b.say('Running the whole suite once, since the client is shared with the payout service.')
  b.tool('bash', { command: 'go test ./...' }, 'ok  \tacme/payroll-api/...\t41.880s', { ms: 6_000 })
  b.stepFinish(COST_MEDIUM)
  b.stepStart()
  b.tool('bash', { command: 'git push -u origin narvi/export-retry-on-timeout' }, "branch 'narvi/export-retry-on-timeout' set up to track 'origin/narvi/export-retry-on-timeout'.", { ms: 1_500 })
  b.pullRequest('acme/payroll-api', 1221, 'narvi/export-retry-on-timeout', FOLDED_HEAD)
  b.say('Opened acme/payroll-api#1221: a timed-out export call is tried once more with the same idempotency key, and the tests cover a timeout followed by a success and two timeouts in a row.')
  b.stepFinish(COST_SMALL)
  b.end('completed')
  b.wait(10 * MINUTE).sandbox('stopped')
}

/** The long session's history: LONG_SESSION_TURNS short turns, one a minute, on one warm sandbox. */
function longSessionHistory(b: ScriptBuilder): void {
  b.boot(BOOT)
  for (let i = 1; i <= LONG_SESSION_TURNS; i += 1) {
    b.dispatch(turn('claude-haiku-4-5', 'low'))
    b.message().stepStart()
    b.say(i === LONG_SESSION_TURNS ? 'Sweep done: the export retry test failed once in 40 runs.' : `Sweep ${i} done: no flaky test.`, { wordsPerFrame: 20 })
    b.stepFinish(COST_TINY)
    b.end('completed')
    b.wait(MINUTE)
  }
  b.wait(10 * MINUTE).sandbox('stopped')
}

export const SESSION_SEEDS: readonly DemoSessionSeed[] = [
  {
    // Starts live (liveSessionScript): nothing has happened yet.
    session: base(SESSION_IDS.live, null, 'acme/payroll-api', PERSONAS.member.id, 'web', 'active'),
    startedAgoMs: 20_000,
    history: () => {},
    correlationId: '0cf82cfcff5cfb88e056839c7a3bf184',
  },
  {
    session: { ...base(SESSION_IDS.failed, 'Migrate invoice PDFs to the new renderer', 'acme/billing-worker', PERSONAS.maintainer.id, 'linear', 'active') },
    startedAgoMs: 52 * MINUTE,
    correlationId: '8d48808981e6b136613e7b08aa4c8b3b',
    history: (b) => {
      b.boot(BOOT)
      b.dispatch(turn('claude-opus-5', 'high', { turnId: FAILED_TURN_ID }))
      b.message().stepStart()
      b.say('Switching the invoice job to the new PDF renderer. First, the current template pipeline and its tests.')
      b.tool('read', { filePath: 'jobs/invoice_pdf.py' }, 'def render_invoice(invoice):\n    html = TEMPLATE.render(invoice=invoice)\n    return legacy_renderer.to_pdf(html)', { ms: 800 })
      b.tool('bash', { command: 'python -m pytest tests/invoice -q' }, '14 passed in 6.2s', { ms: 7_000 })
      b.stepFinish(COST_MEDIUM)
      b.stepStart()
      b.say('Rendering the whole year with both renderers to compare page counts before switching.')
      b.hangingTool('bash', { command: 'python scripts/render_backfill.py --since 2026-01-01 --compare' })
      b.wait(9 * MINUTE).sandbox('suspect')
      b.wait(21 * MINUTE).endedByControlPlane(FAILED_TURN_ID, 'timeout')
      b.sandbox('failed')
      b.session({ status: 'failed', failureReason: 'timeout' })
    },
  },
  {
    session: { ...base(SESSION_IDS.plan, 'Move secrets to per-automation scope', 'acme/payroll-api', PERSONAS.member.id, 'web', 'active'), buildModelId: 'anthropic/claude-sonnet-5', buildEffort: 'medium' },
    startedAgoMs: 3 * HOUR,
    correlationId: 'acdbaeca1767fd412d458a2f95be19a3',
    history: (b) => {
      b.boot(BOOT)
      b.dispatch(turn('claude-opus-5', 'max', { planMode: true }))
      b.message().stepStart()
      b.tool('read', { filePath: 'internal/secrets/store.go' }, 'type Scope string\n\nconst (\n\tScopeRepo Scope = "repo"\n\tScopeGlobal Scope = "global"\n)', { ms: 700 })
      b.tool('grep', { pattern: 'ScopeRepo', path: 'internal/' }, '14 matches in 6 files', { ms: 600 })
      b.say(
        'Plan v2, after your note on v1: 1. add an automation scope next to repo and global, resolved before both; 2. copy each automation\'s secrets once, in a migration that can run twice; 3. read automation secrets from the new scope only, behind a flag; 4. tests for the resolution order and the copy; 5. remove the flag once a week of runs is clean. Nothing is deleted from the repository scope.',
      )
      b.stepFinish(COST_MEDIUM)
      b.end('completed')
    },
  },
  {
    session: base(SESSION_IDS.review, 'Review acme/storefront-web#1187', 'acme/storefront-web', PERSONAS.maintainer.id, 'github', 'completed'),
    startedAgoMs: 26 * HOUR,
    correlationId: 'fbaa96eb9cfe3dfed9318c3e50a4e5fb',
    history: (b) => {
      b.boot([{ phase: 'checking out the pull request head', ms: 1_200 }])
      b.dispatch(turn('claude-opus-5', 'high'))
      b.message().stepStart()
      b.say('Reviewing the webhook signature change: the verification code, its tests, and every caller.')
      b.tool('read', { filePath: 'src/webhooks/verify.ts' }, 'export function verify(sig: string, body: string, secret: string) {\n  return sig === hmac(body, secret)\n}', { ms: 600 })
      b.tool('grep', { pattern: 'verify\\(', path: 'src/' }, '3 matches in 2 files', { ms: 500 })
      b.tool('bash', { command: 'npm test -- webhooks' }, 'Tests: 11 passed, 11 total', { ms: 4_800 })
      b.say('Two findings, posted on the pull request: the signature comparison is not constant-time, and the timestamp tolerance accepts a replay up to 24 hours old.')
      b.stepFinish(COST_LARGE)
      b.end('completed')
      b.wait(10 * MINUTE).sandbox('stopped')
    },
  },
  {
    // On pi, an administrator's choice (technical plan §45.3): the session that shows the second runtime.
    session: { ...base(SESSION_IDS.done, 'Bump pgx to v5.6 across services', 'acme/payroll-api', PERSONAS.admin.id, 'slack', 'completed'), runtime: 'pi' },
    startedAgoMs: 5 * HOUR,
    correlationId: '0a4a5bd7845a6d82625049c86504087e',
    history: (b) => {
      b.boot(BOOT)
      b.dispatch(turn('claude-haiku-4-5', null))
      b.message().stepStart()
      b.say('Bumping pgx to v5.6 in the three services that use it, then running each suite.')
      b.tool('edit', { filePath: 'go.mod', change: 'github.com/jackc/pgx/v5 v5.6.0' }, 'Applied 1 edit (+1 -1)', { ms: 500 })
      b.tool('bash', { command: 'go mod tidy && go test ./...' }, 'ok  \tacme/payroll-api/...\t38.204s', { ms: 9_000 })
      b.stepFinish(COST_MEDIUM)
      b.stepStart()
      b.pullRequest('acme/payroll-api', 1198, 'narvi/bump-pgx-5-6', 'c4e7a1d9b2f5083e6a9c2d5f8b1e4a7d0c3f6e92')
      b.say('Opened acme/payroll-api#1198. Every suite passes on pgx v5.6.')
      b.stepFinish(COST_SMALL)
      b.end('completed')
      b.wait(10 * MINUTE).sandbox('stopped')
    },
  },
  {
    session: base(SESSION_IDS.release, 'Release review: release/2026.12.15', 'acme/payroll-api', PERSONAS.admin.id, 'github', 'completed'),
    startedAgoMs: 7 * HOUR,
    correlationId: '2c85e7beec4c384b0af48d4b9b14556e',
    history: (b) => {
      b.boot([{ phase: 'checking out release/2026.12.15', ms: 1_000 }])
      b.dispatch(turn('claude-sonnet-5', 'medium'))
      b.message().stepStart()
      b.say('Checking release/2026.12.15 against the nine pull requests it carries.')
      b.tool('bash', { command: 'git log --merges release/2026.12.01..release/2026.12.15' }, '9 merge commits', { ms: 900 })
      b.say('One pull request was merged with a red check by an administrator override; the composition review of the nine together is waiting on a decision.')
      b.stepFinish(COST_MEDIUM)
      b.end('completed')
      b.wait(10 * MINUTE).sandbox('stopped')
    },
  },
  {
    session: base(SESSION_IDS.cancelled, 'Try a lighter storefront hero', 'acme/storefront-web', PERSONAS.member.id, 'web', 'cancelled'),
    startedAgoMs: 9 * HOUR,
    correlationId: 'e3231af9130e162c1243770040bf87d0',
    history: (b) => {
      b.boot(BOOT)
      b.dispatch(turn('claude-sonnet-5', 'low', { turnId: CANCELLED_TURN_ID }))
      b.message().stepStart()
      b.say('Trying a lighter hero: a single image, no carousel.')
      b.tool('read', { filePath: 'src/home/Hero.tsx' }, 'export function Hero() {\n  return <Carousel slides={SLIDES} />\n}', { ms: 700 })
      b.wait(40_000).endedByControlPlane(CANCELLED_TURN_ID, 'stopped')
      b.sandbox('stopped')
      b.session({ status: 'cancelled' })
    },
  },
  {
    session: base(SESSION_IDS.mcp, 'Add end-to-end coverage for plan mode', 'acme/web-console', PERSONAS.maintainer.id, 'mcp', 'completed'),
    startedAgoMs: 30 * HOUR,
    correlationId: '49a0a07482fca6dcc52764e5cc523759',
    history: (b) => {
      b.boot(BOOT)
      b.dispatch(turn('claude-sonnet-5', 'high'))
      b.message().stepStart()
      b.say('Adding an end-to-end test that turns plan mode on, approves the plan, and checks the build starts.')
      b.tool('edit', { filePath: 'e2e/plan-mode.spec.ts', change: 'new test' }, 'Created file (+64)', { ms: 900 })
      b.tool('bash', { command: 'npm run e2e -- plan-mode' }, '1 passed (14.2s)', { ms: 15_000 })
      b.stepFinish(COST_MEDIUM)
      b.stepStart()
      b.pullRequest('acme/web-console', 486, 'narvi/e2e-plan-mode', 'e9b3f6a2d5c8014b7e0a3d6f9c2b5e8a1d4f7c30')
      b.say('Opened acme/web-console#486.')
      b.stepFinish(COST_SMALL)
      b.end('completed')
      b.wait(10 * MINUTE).sandbox('stopped')
    },
  },
  {
    // Runs the custom workflow bound to acme/payroll-api (./workflows.ts): implement, audit (needs fix), fix, audit again, then its gate waits on a person.
    session: base(SESSION_IDS.workflow, 'Make payout retries idempotent', 'acme/payroll-api', PERSONAS.maintainer.id, 'linear', 'active'),
    startedAgoMs: WORKFLOW_STARTED_AGO_MS,
    correlationId: '5b8e2f0c7a4d19e63c0b8f5a2d7e4c19',
    history: (b) => {
      b.boot(BOOT)
      b.dispatch(turn('claude-sonnet-5', 'high', { turnId: WORKFLOW_TURNS.implement }))
      b.message().stepStart()
      b.say('The workflow\'s implement step: payout retries need an idempotency key so a retried call never pays twice.')
      b.tool('read', { filePath: 'internal/payout/retry.go' }, 'func (r *Retrier) Do(ctx context.Context, p Payout) error {\n\tfor attempt := 0; attempt < r.max; attempt++ {', { ms: 700 })
      b.tool('edit', { filePath: 'internal/payout/retry.go', change: 'send an Idempotency-Key header' }, 'Applied 1 edit (+21 -4)', { ms: 1_100 })
      b.tool('bash', { command: 'go test ./internal/payout/...' }, 'ok  \tacme/payroll-api/internal/payout\t1.512s', { ms: 3_400 })
      b.stepFinish(COST_LARGE)
      b.end('completed')
      b.wait(8_000).dispatch(turn('claude-opus-5', 'high', { turnId: WORKFLOW_TURNS.audit1 }))
      b.message().stepStart()
      b.say('The audit step, in a fresh conversation: reading the change against the request.')
      b.tool('read', { filePath: 'internal/payout/retry.go' }, 'key := fmt.Sprintf("%s-%d", p.ID, attempt)', { ms: 800 })
      b.say('needs_fix: the key is per attempt, so a retry after a provider timeout sends a new key and can pay twice. It must be per payout.')
      b.stepFinish(COST_MEDIUM)
      b.end('completed')
      b.wait(23 * MINUTE).dispatch(turn('claude-sonnet-5', 'high', { turnId: WORKFLOW_TURNS.fix }))
      b.message().stepStart()
      b.say('The fix step: keying by payout id, and testing a timed-out first call.')
      b.tool('edit', { filePath: 'internal/payout/retry.go', change: 'one key per payout' }, 'Applied 1 edit (+3 -3)', { ms: 900 })
      b.tool('bash', { command: 'go test ./internal/payout/...' }, 'ok  \tacme/payroll-api/internal/payout\t1.904s', { ms: 3_200 })
      b.stepFinish(COST_MEDIUM)
      b.end('completed')
      b.wait(6_000).dispatch(turn('claude-opus-5', 'high', { turnId: WORKFLOW_TURNS.audit2 }))
      b.message().stepStart()
      b.say('The audit step again: keys are per payout and reused on every retry; the timeout case is tested. ok. The workflow waits on a person before the pull request opens.')
      b.stepFinish(COST_MEDIUM)
      b.end('completed')
    },
  },
  {
    session: base(SESSION_IDS.folded, 'Retry the payroll export on a provider timeout', 'acme/payroll-api', PERSONAS.member.id, 'web', 'completed'),
    startedAgoMs: 2 * HOUR,
    correlationId: '7d1f4b8e2a6c093f5e8b1d4a7c2f6e90',
    history: foldedSessionHistory,
  },
  {
    session: base(SESSION_IDS.long, 'Nightly flaky-test sweep', 'acme/payroll-api', PERSONAS.admin.id, 'slack', 'completed'),
    startedAgoMs: (LONG_SESSION_TURNS + 30) * MINUTE,
    correlationId: '9e3a6c1f4b8d257a0c3e6f9b2d5a8c14',
    history: longSessionHistory,
  },
  {
    session: { ...base(SESSION_IDS.routedInShadow, 'Rename the retry flag in the CLI help', 'acme/payroll-api', PERSONAS.member.id, 'web', 'completed'), runtime: 'pi' },
    startedAgoMs: 6 * HOUR,
    correlationId: 'b1f4d7a0c3e6925b8e1d4a7f0c3b6e91',
    history: (b) => {
      b.boot(BOOT)
      b.dispatch(UNNAMED_TURN)
      b.message().stepStart()
      b.say('The flag is named in the help text and in one test. Renaming both.')
      b.tool('edit', { filePath: 'cmd/payroll/flags.go', change: '--retry-count becomes --max-retries' }, 'Applied 1 edit (+2 -2)', { ms: 600 })
      b.stepFinish(COST_SMALL)
      b.end('completed')
      b.wait(4 * MINUTE).dispatch(UNNAMED_TURN)
      b.message().stepStart()
      b.say('Kept the old name as a hidden alias, so a script that still passes it works.')
      b.stepFinish(COST_TINY)
      b.end('completed')
      b.wait(10 * MINUTE).sandbox('stopped')
    },
  },
  {
    session: { ...base(SESSION_IDS.routedOffPick, 'Split the ledger rounding helper', 'acme/payroll-api', PERSONAS.maintainer.id, 'web', 'completed'), runtime: 'pi' },
    startedAgoMs: 3 * HOUR,
    correlationId: 'c2a5e8b1d4f7036c9f2e5b8a1d4c7fa2',
    history: (b) => {
      b.boot(BOOT)
      b.dispatch(UNNAMED_TURN)
      b.message().stepStart()
      b.say('The helper rounds and formats in one function. Splitting it in two, with the callers moved over.')
      b.tool('edit', { filePath: 'internal/ledger/round.go', change: 'split rounding from formatting' }, 'Applied 1 edit (+34 -19)', { ms: 900 })
      b.stepFinish(COST_MEDIUM)
      b.end('completed')
      b.wait(6 * MINUTE).dispatch(UNNAMED_TURN)
      b.message().stepStart()
      b.say('Added table-driven tests for halves, negatives and zero-decimal currencies.')
      b.stepFinish(COST_SMALL)
      b.end('completed')
      b.wait(9 * MINUTE).dispatch(turn('claude-opus-5', 'high'))
      b.message().stepStart()
      b.say('Read every caller again: none rounds twice any more, and the totals of the last three months are unchanged.')
      b.stepFinish(COST_LARGE)
      b.end('completed')
      b.wait(10 * MINUTE).sandbox('stopped')
    },
  },
]

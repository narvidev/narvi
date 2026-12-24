// router.ts fakes the model router (technical plan §50) as far as the
// Session view reads it: the trigger and the versions (GET
// /api/model-router), what it decided for two sessions, and an
// administrator's label on one. The demo's trigger went from shadow to
// enforcing four hours before the demo opens, so one session was decided in
// shadow and the other runs its pick. The demo rates nothing: a session
// started in it is never considered, and reads as one started while the
// trigger was off. A version's name is not computed from its content here.
import type { LabelModelRouterSessionRequest, ModelRouter, SessionRoutingDecision, TurnRouterRecord } from '@narvi/contracts/rest-dtos'

import { ROUTER_LEVELS } from '../session/routerFormat'
import { SECOND_ADMIN } from './models'
import { PERSONAS } from './personas'
import { body, caller, fail, forbidden, ok, route, type DemoRoute } from './routing'
import type { DemoTurn } from './script'
import { SESSION_IDS } from './sessions'

const HOUR = 3_600_000
const DAY = 24 * HOUR

const VERSION = 'rp-a8ff3034d395'
const VERSION_ID = '7e3f1b0a-4c2d-4e5f-8a6b-9c0d1e2f3a46'

/** What a turn naming no model runs on pi without the router. */
const PI_DEFAULT_MODEL = 'anthropic/claude-sonnet-5'

const INSTRUCTION = `Rate how hard the requested work is, not how many tool calls it might take.
XS: a question, or a trivial edit in one place.
S: a small, well-located change in one or two files.
M: a feature or a fix over a few files, with tests.
L: work across packages, a migration, concurrency, authentication or security, or a cause not yet known.
XL: an ambiguous goal, or a redesign that needs a plan.`

/** demoRouter is the trigger and the versions as they stand when the demo opens. */
export function demoRouter(startedAtMs: number): ModelRouter {
  const at = (agoMs: number) => new Date(startedAtMs - agoMs).toISOString()
  return {
    mode: 'enforcing',
    modeChange: { changedAt: at(4 * HOUR), changedByUserId: SECOND_ADMIN.id, changedByDisplayName: SECOND_ADMIN.displayName, reason: 'levels agree with our labels often enough' },
    activeVersionId: VERSION_ID,
    versions: [
      {
        id: VERSION_ID,
        version: VERSION,
        note: 'factors from the first 19 labels',
        createdAt: at(12 * DAY),
        createdByUserId: PERSONAS.admin.id,
        createdByDisplayName: PERSONAS.admin.displayName,
        active: true,
        parameters: {
          rater: { model: 'anthropic/claude-haiku-4-5', instruction: INSTRUCTION, maxInputChars: 8_000 },
          calibration: { XS: 1.43, S: 0.49, M: 1.14, L: 1.03, XL: 1 },
          thresholds: { XS: 0.3, S: 0.3, M: 0.25, L: 0.2 },
          noRatingLevel: 'L',
          levels: {
            XS: { model: 'anthropic/claude-haiku-4-5', effort: 'low', effortMin: 'low', effortMax: 'medium', fallback: 'anthropic/claude-sonnet-5' },
            S: { model: 'anthropic/claude-haiku-4-5', effort: 'high', effortMin: 'medium', effortMax: 'high', fallback: 'anthropic/claude-sonnet-5' },
            M: { model: 'anthropic/claude-sonnet-5', effort: 'medium', effortMin: 'medium', effortMax: 'high', fallback: null },
            L: { model: 'anthropic/claude-opus-5', effort: 'high', effortMin: 'medium', effortMax: 'xhigh', fallback: 'anthropic/claude-sonnet-5' },
            XL: { model: 'anthropic/claude-opus-5', effort: 'xhigh', effortMin: 'high', effortMax: 'max', fallback: 'anthropic/claude-sonnet-5' },
          },
        },
      },
    ],
  }
}

/** demoDecisions is what the router decided, by session: the only sessions of the demo it considered. */
export function demoDecisions(): Map<string, SessionRoutingDecision> {
  return new Map<string, SessionRoutingDecision>([
    [
      SESSION_IDS.routedInShadow,
      { mode: 'shadow', reason: 'rated', level: 'S', pickModel: 'anthropic/claude-haiku-4-5', pickEffort: 'high', source: 'level', parametersVersion: VERSION, calibrated: { XS: 0.1, S: 0.78, M: 0.08, L: 0.02, XL: 0.02 }, late: false, rated: true, label: null },
    ],
    [
      SESSION_IDS.routedOffPick,
      { mode: 'enforcing', reason: 'rated', level: 'M', pickModel: 'anthropic/claude-sonnet-5', pickEffort: 'medium', source: 'level', parametersVersion: VERSION, calibrated: { XS: 0.01, S: 0.2, M: 0.68, L: 0.09, XL: 0.02 }, late: false, rated: true, label: 'M' },
    ],
  ])
}

/** turnRecord is what the server records of a turn of a routed session at its dispatch (sessionactor's writeRouterTurn), under the trigger as it stood then: shadow until it was turned to enforcing. */
export function turnRecord(router: ModelRouter, decision: SessionRoutingDecision, turn: DemoTurn, dispatchedAt: string): TurnRouterRecord {
  const mode = router.modeChange !== null && dispatchedAt >= router.modeChange.changedAt ? router.mode : 'shadow'
  const enforcing = mode === 'enforcing'
  const named = turn.modelId !== null || turn.effort !== null
  const applied = !named && enforcing && decision.mode === 'enforcing'
  return {
    mode: enforcing ? 'enforcing' : 'shadow',
    applied,
    reason: named ? 'explicit_choice' : enforcing && !applied ? 'decided_in_shadow' : 'session_pick',
    pickModel: named ? null : decision.pickModel,
    pickEffort: named ? null : decision.pickEffort,
    parametersVersion: decision.parametersVersion,
    ranModel: applied ? decision.pickModel : (turn.modelId ?? PI_DEFAULT_MODEL),
  }
}

export const ROUTER_ROUTES: readonly DemoRoute[] = [
  route('getModelRouter', 'GET', '/api/model-router', (ctx) => ok(ctx.backend.router)),
  route('labelModelRouterSession', 'PUT', '/api/model-router/sessions/:sessionId/label', (ctx) => {
    const refused = forbidden(ctx, 'manage_model_router')
    if (refused) return refused
    const { level } = body<LabelModelRouterSessionRequest>(ctx)
    if (level === undefined || !ROUTER_LEVELS.includes(level)) return fail(400, 'level must be XS, S, M, L or XL')
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, 'no such session')
    const decision = ctx.backend.routing.get(sessionId)
    if (decision === undefined || !decision.rated) return fail(409, 'the model router has no stated distribution for this session to label')
    const labelled = { ...decision, label: level }
    if (decision.label !== level) {
      ctx.backend.routing.set(sessionId, labelled)
      ctx.backend.audit(caller(ctx).id, 'model_router.session_labelled', 'session', sessionId, { from: decision.label, to: level })
    }
    return ok(labelled)
  }),
]

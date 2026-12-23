// A routed session's decision and its turns, as GET /api/sessions/:id and
// GET /api/sessions/:id/turns answer them (technical plan §50.6).
import type { ModelRouter, SessionRoutingDecision, SessionTurn, TurnRouterRecord } from '@narvi/contracts/rest-dtos'

export const VERSION = 'rp-fcab40c7bcc6'
export const PICK = { model: 'anthropic/claude-sonnet-5', effort: 'medium' } as const

/** Decided at enforcing, level M, on the level's own model. */
export function routing(overrides: Partial<SessionRoutingDecision> = {}): SessionRoutingDecision {
  return {
    mode: 'enforcing',
    reason: 'rated',
    level: 'M',
    pickModel: PICK.model,
    pickEffort: PICK.effort,
    source: 'level',
    parametersVersion: VERSION,
    calibrated: { XS: 0.01, S: 0.2, M: 0.68, L: 0.09, XL: 0.02 },
    late: false,
    rated: true,
    label: null,
    ...overrides,
  }
}

function record(overrides: Partial<TurnRouterRecord> = {}): TurnRouterRecord {
  return { mode: 'enforcing', applied: true, reason: 'session_pick', pickModel: PICK.model, pickEffort: PICK.effort, parametersVersion: VERSION, ranModel: PICK.model, ...overrides }
}

let next = 0
function sent(modelId: string | null, effort: string | null, router: TurnRouterRecord | undefined): SessionTurn {
  next += 1
  return {
    id: `turn-${next}`,
    status: 'completed',
    createdAt: '2026-12-23T09:00:00Z',
    dispatchedAt: '2026-12-23T09:00:05Z',
    dispatchedMessageId: `prm-${next}`,
    modelId,
    effort,
    planMode: false,
    runtimeName: 'pi',
    runtimeVersion: '1.8.0',
    ...(router === undefined ? {} : { router }),
  }
}

/** The turns a routed session can hold, each as the server records it. */
export const turnThat = {
  ranThePick: () => sent(PICK.model, PICK.effort, record()),
  /** The pick is the default: applied, and written on the turn as no model. */
  ranTheDefaultPick: () => sent(null, null, record()),
  namedItsModel: () => sent('anthropic/claude-opus-5', 'high', record({ applied: false, reason: 'explicit_choice', pickModel: null, pickEffort: null, ranModel: 'anthropic/claude-opus-5' })),
  namedItsEffort: () => sent(null, 'high', record({ applied: false, reason: 'explicit_choice', pickModel: null, pickEffort: null, ranModel: 'anthropic/claude-haiku-4-5' })),
  /** The trigger went back to shadow before it was sent. */
  ranInShadow: () => sent(null, null, record({ mode: 'shadow', applied: false, ranModel: 'anthropic/claude-haiku-4-5' })),
  /** The trigger was turned to enforcing again after the session was decided. */
  decidedBeforeTheTrigger: () => sent(null, null, record({ applied: false, reason: 'decided_in_shadow', ranModel: 'anthropic/claude-haiku-4-5' })),
  metAPersonsKey: () => sent(null, null, record({ applied: false, reason: 'personal_credential', ranModel: 'anthropic/claude-haiku-4-5' })),
  /** The trigger was off when it was sent: nothing is recorded. */
  ranWithTheRouterOff: () => sent(null, null, undefined),
  /** Off too, but it named the very model the router had picked. */
  namedThePickWithTheRouterOff: () => sent(PICK.model, PICK.effort, undefined),
  gaveAReasonNobodyKnows: () => sent(null, null, record({ applied: false, reason: 'some_future_reason' as TurnRouterRecord['reason'], ranModel: null })),
  isQueued: (): SessionTurn => ({ ...sent(null, null, undefined), status: 'pending', dispatchedAt: null, dispatchedMessageId: null, runtimeName: null, runtimeVersion: null }),
}

export function modelRouter(version = VERSION): ModelRouter {
  const pick = { model: PICK.model, effort: PICK.effort, effortMin: 'low', effortMax: 'high', fallback: null }
  return {
    mode: 'enforcing',
    modeChange: null,
    activeVersionId: 'v1',
    versions: [
      {
        id: 'v1',
        version,
        note: null,
        createdAt: '2026-12-01T09:00:00Z',
        createdByUserId: null,
        createdByDisplayName: null,
        active: true,
        parameters: { rater: { model: 'anthropic/claude-haiku-4-5', instruction: 'Rate.', maxInputChars: 8000 }, calibration: null, thresholds: { XS: 0.3, S: 0.3, M: 0.255, L: 0.2 }, noRatingLevel: 'L', levels: { M: pick } },
      },
    ],
  }
}

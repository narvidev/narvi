// router.ts fakes the model router (technical plan §50): the trigger and the
// versions with their writes, what a version may name, the readout, what the
// router decided for two sessions, and an administrator's label on one. The
// demo's trigger went from shadow to enforcing four hours before the demo
// opens, so one session was decided in shadow and the other runs its pick.
//
// What is scripted, not computed: the demo rates nothing, so a session
// started in it is never considered, and reads as one started while the
// trigger was off; the readout's counts are one fixed set, whatever window
// is asked, for the version active when the demo opens, and none for any
// other; a replay moves the same sessions the same way for any version with
// the same rater and factors, and takes them all at its no-rating level when
// it has none, as the server does; and a version's name is a hash of its content, though not
// the server's.
import type { CreateModelRouterVersionRequest, LabelModelRouterSessionRequest, ModelCatalogSettingsModel, ModelRouter, ModelRouterChoice, ModelRouterParameters, ModelRouterReadout, ModelRouterReadoutPickCount, ModelRouterVersion, SessionRoutingDecision, SetModelRouterModeRequest, TurnRouterRecord } from '@narvi/contracts/rest-dtos'

import { ROUTER_LEVELS } from '../session/routerFormat'
import { SECOND_ADMIN } from './models'
import { PERSONAS } from './personas'
import { body, caller, fail, forbidden, now, ok, reasonRefusal, route, type DemoRoute, type Reply } from './routing'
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

const PARAMETERS: ModelRouterParameters = {
  rater: { model: 'anthropic/claude-haiku-4-5', instruction: INSTRUCTION, maxInputChars: 8_000 },
  calibration: { XS: 1.43, S: 0.49, M: 1.14, L: 1.03, XL: 1 },
  thresholds: { XS: 0.3, S: 0.3, M: 0.25, L: 0.2 },
  noRatingLevel: 'L',
  levels: {
    XS: { model: 'anthropic/claude-haiku-4-5', effort: 'low', effortMin: 'low', effortMax: 'medium', fallback: 'anthropic/claude-sonnet-5' },
    S: { model: 'anthropic/claude-haiku-4-5', effort: 'high', effortMin: 'medium', effortMax: 'high', fallback: 'anthropic/claude-sonnet-5' },
    M: { model: 'anthropic/claude-sonnet-5', effort: 'medium', effortMin: 'medium', effortMax: 'high', fallback: 'openai/gpt-5.5' },
    L: { model: 'anthropic/claude-opus-5', effort: 'high', effortMin: 'medium', effortMax: 'xhigh', fallback: 'anthropic/claude-sonnet-5' },
    XL: { model: 'anthropic/claude-opus-5', effort: 'xhigh', effortMin: 'high', effortMax: 'max', fallback: 'anthropic/claude-sonnet-5' },
  },
}

/** demoRouter is the trigger and the versions as they stand when the demo opens: the active one, one whose rater was asked something else, and the first, with no factors. */
export function demoRouter(startedAtMs: number): ModelRouter {
  const at = (agoMs: number) => new Date(startedAtMs - agoMs).toISOString()
  const by = (member: { id: string; displayName: string }) => ({ createdByUserId: member.id, createdByDisplayName: member.displayName })
  return {
    mode: 'enforcing',
    modeChange: { changedAt: at(4 * HOUR), changedByUserId: SECOND_ADMIN.id, changedByDisplayName: SECOND_ADMIN.displayName, reason: 'levels agree with our labels often enough' },
    activeVersionId: VERSION_ID,
    versions: [
      {
        id: '8f4a2c1b-5d3e-4f6a-9b7c-0d1e2f3a4b57',
        version: 'rp-655209c4d2a0',
        note: 'a shorter instruction, to see if it rates the same',
        createdAt: at(3 * DAY),
        ...by(SECOND_ADMIN),
        active: false,
        parameters: { ...PARAMETERS, rater: { ...PARAMETERS.rater, instruction: 'Rate how hard the requested work is, from XS, a question, to XL, a redesign that needs a plan.' } },
      },
      { id: VERSION_ID, version: VERSION, note: 'factors from the first 19 labels', createdAt: at(12 * DAY), ...by(PERSONAS.admin), active: true, parameters: PARAMETERS },
      {
        id: '905b3d2c-6e4f-4a7b-8c8d-1e2f3a4b5c68',
        version: 'rp-44310c22071a',
        note: 'first set, no factors: every session goes to L',
        createdAt: at(18 * DAY),
        ...by(PERSONAS.admin),
        active: false,
        parameters: { ...PARAMETERS, calibration: null },
      },
    ],
  }
}

/** What pi serves for the models the demo's catalogue lists, and one of another provider: the generated half of what a version may name. */
const GENERATED: readonly ModelRouterChoice[] = [
  { model: 'anthropic/claude-haiku-4-5', name: 'Claude Haiku 4.5', addedInSettings: false, efforts: ['off', 'low', 'medium', 'high'], defaultEffort: 'medium' },
  { model: 'anthropic/claude-opus-5', name: 'Claude Opus 5', addedInSettings: false, efforts: ['off', 'low', 'medium', 'high', 'xhigh', 'max'], defaultEffort: 'medium' },
  { model: 'anthropic/claude-sonnet-5', name: 'Claude Sonnet 5', addedInSettings: false, efforts: ['off', 'low', 'medium', 'high', 'xhigh', 'max'], defaultEffort: 'medium' },
  { model: 'openai/gpt-5.5', name: 'GPT-5.5', addedInSettings: false, efforts: ['off', 'low', 'medium', 'high', 'xhigh'], defaultEffort: 'medium' },
  { model: 'openrouter/anthropic/claude-sonnet-5', name: 'Claude Sonnet 5 (OpenRouter)', addedInSettings: false, efforts: ['off', 'low', 'medium', 'high'], defaultEffort: 'medium' },
]
const RATER_PROVIDERS = ['anthropic']
const EFFORTS = ['off', 'minimal', 'low', 'medium', 'high', 'xhigh', 'max']

/** choicesOf is every model a version may name now: the generated ones, and the models added in Settings and active. */
function choicesOf(added: readonly ModelCatalogSettingsModel[]): ModelRouterChoice[] {
  const active = added.map((m) => ({ model: `${m.provider}/${m.id}`, name: m.name, addedInSettings: true, efforts: [...m.variants], defaultEffort: m.defaultEffort }))
  return [...GENERATED, ...active].sort((a, b) => (a.model < b.model ? -1 : 1))
}

/** refusedParameters is the first field the server's own check refuses (modelrouter.ValidateParameters), in its order and its words, or null. */
function refusedParameters(p: ModelRouterParameters, choices: readonly ModelRouterChoice[]): string | null {
  const named = (field: string, model: string) => {
    if (!/^[^/\s]+\/\S+$/.test(model)) return `${field}: must be "provider/model"`
    return choices.some((c) => c.model === model) ? null : `${field}: ${model} is neither in pi's generated catalogue nor added in Settings`
  }
  const provider = p.rater.model.split('/')[0] ?? ''
  if (!p.rater.model.includes('/')) return 'parameters.rater.model: must be "provider/model"'
  if (!RATER_PROVIDERS.includes(provider)) return `parameters.rater.model: the control plane's model port does not run provider "${provider}": it runs ${RATER_PROVIDERS.join(', ')}`
  if (p.rater.instruction.trim() === '') return 'parameters.rater.instruction: is required'
  if ([...p.rater.instruction].length > 8_000) return 'parameters.rater.instruction: must be at most 8000 characters'
  if (p.rater.maxInputChars < 1 || p.rater.maxInputChars > 32_000) return 'parameters.rater.maxInputChars: must be from 1 to 32000'
  if (p.calibration !== null) {
    for (const l of ROUTER_LEVELS) if (p.calibration[l] <= 0 || p.calibration[l] > 100) return `parameters.calibration.${l}: must be above 0 and at most 100`
  }
  for (const l of ['XS', 'S', 'M', 'L'] as const) if (p.thresholds[l] <= 0 || p.thresholds[l] >= 1) return `parameters.thresholds.${l}: must be above 0 and below 1`
  for (const l of ROUTER_LEVELS) {
    const pick = p.levels[l]
    if (pick === undefined) continue
    const field = `parameters.levels.${l}`
    const refused = named(`${field}.model`, pick.model)
    if (refused !== null) return refused
    const serves = choices.find((c) => c.model === pick.model)?.efforts ?? []
    for (const at of ['effort', 'effortMin', 'effortMax'] as const) if (!serves.includes(pick[at])) return `${field}.${at}: "${pick[at]}" is not an effort ${pick.model} serves: it serves ${serves.join(', ')}`
    const start = EFFORTS.indexOf(pick.effort)
    if (EFFORTS.indexOf(pick.effortMin) > start) return `${field}.effortMin: must not be above the effort, in pi's order: ${EFFORTS.join(', ')}`
    if (EFFORTS.indexOf(pick.effortMax) < start) return `${field}.effortMax: must not be below the effort, in pi's order: ${EFFORTS.join(', ')}`
    if (pick.fallback === pick.model) return `${field}.fallback: must be another model than the level's`
    const fallback = pick.fallback === null ? null : named(`${field}.fallback`, pick.fallback)
    if (fallback !== null) return fallback
  }
  return null
}

/** contentOf is a version's content in one form, whatever order its keys came in. */
function contentOf(p: ModelRouterParameters): string {
  const sorted = (v: unknown): unknown => (typeof v === 'object' && v !== null ? Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : 1)).map(([k, x]) => [k, sorted(x)])) : v)
  return JSON.stringify(sorted(p))
}

/** nameOf names a version by its content: "rp-" and twelve hexadecimal characters. */
function nameOf(content: string): string {
  let hash = 0xcbf29ce484222325n
  for (const c of content) hash = BigInt.asUintN(64, (hash ^ BigInt(c.codePointAt(0) ?? 0)) * 0x100000001b3n)
  return `rp-${hash.toString(16).padStart(16, '0').slice(0, 12)}`
}

const pick = (model: string, effort: string, count: number, source: ModelRouterReadoutPickCount['source'] = 'level'): ModelRouterReadoutPickCount => ({ model: `anthropic/${model}`, effort, source, count })
const cell = (level: SessionLevel, label: SessionLevel, count: number) => ({ level, label, count })
type SessionLevel = NonNullable<SessionRoutingDecision['level']>

/** replayUnder is the 231 routed sessions decided again: moved toward S by new factors, or all at the no-rating level when the version has none. */
function replayUnder(p: ModelRouterParameters): { levels: Record<SessionLevel, number>; picks: ModelRouterReadoutPickCount[]; levelDiffers: number; pickDiffers: number } {
  if (p.calibration !== null) {
    return {
      levels: { XS: 10, S: 75, M: 74, L: 58, XL: 14 },
      picks: [pick('claude-haiku-4-5', 'high', 75), pick('claude-sonnet-5', 'medium', 74), pick('claude-opus-5', 'high', 58), pick('claude-opus-5', 'xhigh', 14), pick('claude-haiku-4-5', 'low', 10)],
      levelDiffers: 45,
      pickDiffers: 48,
    }
  }
  const levels = { XS: 0, S: 0, M: 0, L: 0, XL: 0, [p.noRatingLevel]: 231 }
  const taken = p.levels[p.noRatingLevel]
  // As decided, 53 sessions sat at L and 50 of them ran its own model.
  return { levels, picks: [{ model: taken?.model ?? PI_DEFAULT_MODEL, effort: taken?.effort ?? null, source: taken === undefined ? 'default' : 'level', count: 231 }], levelDiffers: p.noRatingLevel === 'L' ? 178 : 231, pickDiffers: p.noRatingLevel === 'L' ? 181 : 231 }
}

/** readoutOf is the readout of version: the scripted counts for the one active when the demo opens, none for another. */
function readoutOf(version: ModelRouterVersion, compare: ModelRouterVersion | null, since: string): ModelRouterReadout {
  const read = version.id === VERSION_ID
  const none = { XS: 0, S: 0, M: 0, L: 0, XL: 0 }
  const sameRater = compare !== null && contentOf({ ...compare.parameters, calibration: null, thresholds: version.parameters.thresholds, levels: {}, noRatingLevel: 'L' }) === contentOf({ ...version.parameters, calibration: null, levels: {}, noRatingLevel: 'L' })
  return {
    version: { id: version.id, version: version.version },
    since,
    windowDays: 30,
    truncated: false,
    sessions: read
      ? {
          total: 417,
          undecided: 1,
          byReason: [
            { reason: 'review', count: 96 },
            { reason: 'child_session', count: 34 },
            { reason: 'explicit_choice', count: 47 },
            { reason: 'personal_credential', count: 8 },
            { reason: 'rated', count: 208 },
            { reason: 'rating_late', count: 17 },
            { reason: 'rating_failed', count: 4 },
            { reason: 'rating_invalid', count: 2 },
          ],
        }
      : { total: 0, undecided: 0, byReason: [] },
    ratedByLevel: read ? { XS: 22, S: 35, M: 107, L: 30, XL: 14 } : none,
    ratings: read ? { answered: 225, failed: 6, answeredLate: 15, costUsd: 0.0412, unpricedCalls: 0, latencyMedianMs: 640, latencyP95Ms: 1910 } : { answered: 0, failed: 0, answeredLate: 0, costUsd: 0, unpricedCalls: 0, latencyMedianMs: null, latencyP95Ms: null },
    picks: read
      ? [pick('claude-sonnet-5', 'medium', 107), pick('claude-opus-5', 'high', 50), pick('claude-haiku-4-5', 'high', 35), pick('claude-haiku-4-5', 'low', 22), pick('claude-opus-5', 'xhigh', 14), pick('claude-sonnet-5', 'high', 3, 'fallback')]
      : [],
    turns: read ? { withPick: 1012, ranPick: 489 } : { withPick: 0, ranPick: 0 },
    labels: read
      ? {
          count: 64,
          byLevel: [cell('XS', 'XS', 4), cell('XS', 'S', 2), cell('S', 'S', 8), cell('S', 'M', 1), cell('M', 'S', 13), cell('M', 'M', 14), cell('M', 'L', 3), cell('L', 'XS', 1), cell('L', 'S', 1), cell('L', 'M', 1), cell('L', 'L', 13), cell('XL', 'XL', 3)],
        }
      : { count: 0, byLevel: [] },
    suggestion: read ? { raterModel: version.parameters.rater.model, labels: 83, labelsByLevel: { XS: 9, S: 26, M: 25, L: 20, XL: 3 }, factors: { XS: 0.9, S: 1.09, M: 0.84, L: 1.24, XL: 0.97 }, truncated: false } : { raterModel: version.parameters.rater.model, labels: 0, labelsByLevel: none, factors: null, truncated: false },
    compare:
      compare === null
        ? null
        : {
            version: { id: compare.id, version: compare.version },
            comparable: sameRater,
            notComparable: sameRater ? null : compare.parameters.rater.model !== version.parameters.rater.model ? 'rater_model' : compare.parameters.rater.instruction !== version.parameters.rater.instruction ? 'instruction' : 'input_cap',
            sessions: sameRater && read ? 231 : 0,
            ...(!sameRater || !read ? { levels: none, picks: [], levelDiffers: 0, pickDiffers: 0 } : replayUnder(compare.parameters)),
          },
    estimatedPickCost: { status: 'not_measured', usd: null },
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
  route('getModelRouterChoices', 'GET', '/api/model-router/choices', (ctx) => ok({ models: choicesOf(ctx.backend.settingsModels()), raterProviders: [...RATER_PROVIDERS], defaultInstruction: INSTRUCTION })),
  route('setModelRouterMode', 'PUT', '/api/model-router/mode', (ctx): Reply<ModelRouter> => {
    const refused = forbidden(ctx, 'manage_model_router')
    if (refused) return refused
    const { mode, reason } = body<SetModelRouterModeRequest>(ctx)
    if (mode !== 'off' && mode !== 'shadow' && mode !== 'enforcing') return fail(400, 'mode must be off, shadow or enforcing')
    const bad = reasonRefusal(reason)
    if (bad) return bad
    const { router } = ctx.backend
    if (router.mode === mode) return fail(409, `the model router is already ${mode}`)
    const me = caller(ctx)
    const why = String(reason).trim()
    ctx.backend.audit(me.id, 'model_router.mode_changed', 'platform', 'model_router', { from: router.mode, to: mode, reason: why })
    ctx.backend.router = { ...router, mode, modeChange: { changedAt: now(ctx), changedByUserId: me.id, changedByDisplayName: me.displayName, reason: why } }
    return ok(ctx.backend.router)
  }),
  route('createModelRouterVersion', 'POST', '/api/model-router/parameters', (ctx): Reply<ModelRouterVersion> => {
    const refused = forbidden(ctx, 'manage_model_router')
    if (refused) return refused
    const { parameters, note } = body<CreateModelRouterVersionRequest>(ctx)
    if (parameters === undefined) return fail(400, 'malformed request body: field parameters in CreateModelRouterVersionRequest: required')
    const trimmed = (note ?? '').trim()
    if ([...trimmed].length > 500) return fail(422, 'note: must be at most 500 characters')
    const problem = refusedParameters(parameters, choicesOf(ctx.backend.settingsModels()))
    if (problem !== null) return fail(422, problem)
    const content = contentOf(parameters)
    const { router } = ctx.backend
    const same = router.versions.find((v) => contentOf(v.parameters) === content)
    if (same !== undefined) return fail(409, `these parameters are already saved as version ${same.version}`)
    const me = caller(ctx)
    const version: ModelRouterVersion = { id: ctx.backend.nextId(), version: nameOf(content), note: trimmed === '' ? null : trimmed, createdAt: now(ctx), createdByUserId: me.id, createdByDisplayName: me.displayName, active: false, parameters }
    ctx.backend.audit(me.id, 'model_router.parameters_created', 'platform', 'model_router', { versionId: version.id, version: version.version, note: version.note })
    ctx.backend.router = { ...router, versions: [version, ...router.versions] }
    return ok(version, 201)
  }),
  route('activateModelRouterVersion', 'POST', '/api/model-router/parameters/:versionId/activate', (ctx): Reply<ModelRouter> => {
    const refused = forbidden(ctx, 'manage_model_router')
    if (refused) return refused
    const { router } = ctx.backend
    const version = router.versions.find((v) => v.id === ctx.params.versionId)
    if (version === undefined) return fail(404, 'no such model router version')
    const problem = refusedParameters(version.parameters, choicesOf(ctx.backend.settingsModels()))
    if (problem !== null) return fail(422, `this version can no longer be activated: ${problem}`)
    if (version.id === router.activeVersionId) return fail(409, 'this version is already the active one')
    const before = router.versions.find((v) => v.id === router.activeVersionId)
    ctx.backend.audit(caller(ctx).id, 'model_router.parameters_activated', 'platform', 'model_router', { versionId: version.id, version: version.version, previousVersionId: before?.id ?? null, previousVersion: before?.version ?? null })
    ctx.backend.router = { ...router, activeVersionId: version.id, versions: router.versions.map((v) => ({ ...v, active: v.id === version.id })) }
    return ok(ctx.backend.router)
  }),
  route('getModelRouterReadout', 'GET', '/api/model-router/readout', (ctx): Reply<ModelRouterReadout> => {
    const { router, scheduler } = ctx.backend
    const byId = (id: string | null) => router.versions.find((v) => v.id === id)
    const version = byId(ctx.query.get('parameters') ?? router.activeVersionId)
    const compareId = ctx.query.get('compare')
    const compare = compareId === null ? null : byId(compareId)
    if (version === undefined || compare === undefined) return fail(404, 'no such model router version')
    const start = scheduler.now() - 30 * DAY
    const asked = Date.parse(ctx.query.get('since') ?? '')
    return ok(readoutOf(version, compare, new Date(Number.isNaN(asked) ? start : Math.max(asked, start)).toISOString()))
  }),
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

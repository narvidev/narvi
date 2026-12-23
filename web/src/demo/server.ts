// server.ts answers the SPA's REST calls from the demo backend: the routes
// of sign-in, the decision inbox, sessions, models and automations here,
// and every other screen's from its own file, all built with ./routing.ts,
// which types each reply as its endpoints.ts function's own resolved type,
// so a field renamed in /contracts breaks the demo's typecheck rather than
// drifting. A request no route answers gets 501 with the error body the
// server writes ({"error": ...}), which every screen already renders as a
// failed request: an unfaked call is never a silent empty success.
// ./notFakedYet.ts lists those endpoints, each with its reason, and
// __tests__/endpointCoverage.test.ts holds the two lists to every function
// endpoints.ts exports.
import type { Automation, ConfirmAddedModelPricesRequest, CreateAddedModelRequest, CreateAutomationRequest, CreateSessionRequest, CreateTurnRequest, MergePullRequestRequest, MintUploadRequest, ModelCatalog, Member, SetAddedModelDefaultRequest, SetAutomationModelRequest, UpdateAddedModelRequest } from '@narvi/contracts/rest-dtos'

import type { DemoBackend } from './backend'
import { ACCESS_ROUTES } from './access'
import { ANALYTICS_ROUTES } from './analytics'
import { checkDraft, pricesOutsideBand, statusOf, type StoredModel } from './models'
import { PLAN_ROUTES } from './plans'
import { PLATFORM_ROUTES } from './platform'
import { REPO_ROUTES } from './repos'
import { REVIEW_ROUTES } from './review'
import { ROUTER_ROUTES } from './router'
import { SECRETS_ROUTES } from './secrets'
import { WORKFLOW_ROUTES } from './workflows'
import { body, caller, fail, failWith, forbidden, noContent, NOT_FAKED_STATUS, ok, route, type DemoRequest, type DemoRoute, type Reply, type RouteContext } from './routing'

export { NOT_FAKED_STATUS, type DemoRequest, type EndpointName, type Reply } from './routing'

const SESSION_NOT_FOUND = 'session not found'

const MODEL_CATALOG: Omit<ModelCatalog, 'settingsModels'> = {
  providers: [
    {
      id: 'anthropic',
      models: [
        { id: 'claude-sonnet-5', name: 'Claude Sonnet 5', contextWindow: 200_000, toolCall: true, reasoning: true, variants: ['low', 'medium', 'high'], cost: { input: 3, output: 15, cacheRead: 0.3, cacheWrite: 3.75 } },
        { id: 'claude-opus-5', name: 'Claude Opus 5', contextWindow: 200_000, toolCall: true, reasoning: true, variants: ['low', 'medium', 'high', 'max'], cost: { input: 15, output: 75, cacheRead: 1.5, cacheWrite: 18.75 } },
        { id: 'claude-haiku-4-5', name: 'Claude Haiku 4.5', contextWindow: 200_000, toolCall: true, reasoning: false, variants: [], cost: { input: 1, output: 5, cacheRead: 0.1, cacheWrite: 1.25 } },
      ],
    },
  ],
}

/** The runtimes this demo deployment offers, opencode its default (GET /api/agent-runtimes). */
const RUNTIMES = ['opencode', 'pi'] as const

const AUTOMATION_NOT_FOUND = 'automation not found'
const ADDED_MODEL_NOT_FOUND = 'added model not found'
const REVISION_CONFLICT = 'this model changed since you read it: read it again'

/**
 * modelRefusal is the 422 an automation's model gets on runtime, worded as
 * httpapi's automationModelRefusal words it, or null when the runtime can
 * run it: OpenCode's catalogue is open; pi's is, in this demo, the
 * catalogue above, beside the models added in Settings that are active.
 */
function modelRefusal(backend: DemoBackend, runtime: string, modelId: string | null): string | null {
  if (modelId === null || runtime !== 'pi') return null
  const refuse = (why: string) => `modelId: the automation's runtime \`${runtime}\` cannot run the model \`${modelId}\`: ${why}`
  const [provider, ...rest] = modelId.split('/')
  if (MODEL_CATALOG.providers.some((p) => p.id === provider && p.models.some((m) => m.id === rest.join('/')))) return null
  const added = backend.addedModelByName(modelId)
  if (added === null) return refuse('its catalogue does not list it')
  const { inactiveReason } = statusOf(added)
  return inactiveReason === null ? null : refuse(`it was added in Settings and is not active: ${inactiveReason}`)
}

/** addedModelWrite runs one administrator's write to an added model: 403 for any other role, 404 for an unknown id, then write's own answer. */
function addedModelWrite(ctx: RouteContext, write: (m: StoredModel, me: Member) => Reply<ReturnType<DemoBackend['writeModel']>>): Reply<ReturnType<DemoBackend['writeModel']>> {
  const refused = forbidden(ctx, 'manage_added_models', false)
  if (refused) return refused
  const m = ctx.backend.addedModels.get(ctx.params.addedModelId ?? '')
  if (!m) return fail(404, ADDED_MODEL_NOT_FOUND)
  return write(m, caller(ctx))
}

/** revisionRefusal is a write's revision check: 409 when it is not the row's, or the model is retired. */
function revisionRefusal(m: StoredModel, revision: unknown): Reply<never> | null {
  if (typeof revision !== 'number') return fail(422, 'revision: is required')
  if (revision !== m.revision) return fail(409, REVISION_CONFLICT)
  if (m.retiredAt !== null) return fail(409, 'this model is retired: restore it first')
  return null
}

const MAX_UPLOAD_BYTES = 25 * 1024 * 1024

const CORE_ROUTES: readonly DemoRoute[] = [
  // -- sign-in ---------------------------------------------------------
  route('getMe', 'GET', '/api/me', (ctx) => ok(caller(ctx))),
  route(
    'logout',
    'POST',
    '/auth/logout',
    (ctx) => {
      ctx.backend.me = null
      return noContent()
    },
    true,
  ),
  route('getAuthCapabilities', 'GET', '/auth/capabilities', () => ok({ oidcConfigured: true }), true),

  // -- the decision inbox ------------------------------------------------
  route('listDecisionInbox', 'GET', '/api/decision-inbox', (ctx) => ok(ctx.backend.listInbox(caller(ctx)))),
  route('mergePullRequest', 'POST', '/api/decision-inbox/merge', (ctx) => {
    // The server's own role pre-check (decisioninbox.go): a member passes it
    // for a pull request addressed to them, which every listed one is here.
    const refused = forbidden(ctx, 'merge_pr', true)
    if (refused) return refused
    const { repoFullName, prNumber, dismissedFindings } = body<MergePullRequestRequest>(ctx)
    const row = ctx.backend.readForMerge((item) => item.repoFullName === repoFullName && item.prNumber === prNumber)
    if (row === null) return fail(404, 'pull request not found in your decision inbox')
    // The server's refusal when the merge criteria refuse (decisioninbox.go):
    // every criterion that refused in the text, and the whole list, the
    // waived entries included, beside it.
    // A dismissed finding the click names no longer refuses it (§26.1): the
    // criterion stands while one is not named.
    const named = new Set(dismissedFindings ?? [])
    const allNamed = (row.dismissedFindings ?? []).every((d) => named.has(d.identityHash))
    const unmet = (row.unmetCriteria ?? []).filter((entry) => !(allNamed && entry.criterion === 'dismissed_findings'))
    const refusing = unmet.filter((entry) => !entry.waived)
    if (refusing.length > 0) {
      return failWith(409, `this pull request does not meet the merge criteria: ${refusing.map((entry) => entry.reason).join('; ')}`, { unmetCriteria: unmet })
    }
    if (row.kind !== 'ready_to_merge' && row.acceptanceMergeable !== true && row.mergeableIfRequiredChecksPass !== true && row.dismissedMergeable !== true) {
      return fail(409, 'this pull request is not ready to merge')
    }
    ctx.backend.removeInboxRows((item) => item === row)
    return ok({ merged: true, mergeCommitSha: ctx.backend.nextId().replace(/-/g, '').padEnd(40, '0'), message: 'Pull Request successfully merged' })
  }),
  route('resumeAutomation', 'POST', '/api/automations/:automationId/resume', (ctx) => {
    const refused = forbidden(ctx, 'manage_automations', false)
    if (refused) return refused
    const id = ctx.params.automationId ?? ''
    const automation = ctx.backend.automations.get(id)
    if (!automation) return fail(404, 'automation not found')
    if (automation.status !== 'paused') return fail(409, 'automation is not paused')
    const resumed = { ...automation, status: 'active' as const, consecutiveFailures: 0, updatedAt: new Date(ctx.backend.scheduler.now()).toISOString() }
    ctx.backend.automations.set(id, resumed)
    ctx.backend.removeInboxRows((item) => item.automationId === id)
    return ok(resumed)
  }),

  // -- sessions ----------------------------------------------------------
  route('listSessions', 'GET', '/api/sessions', (ctx) => {
    const filter = ctx.query.get('filter') ?? 'mine'
    if (filter !== 'mine' && filter !== 'all') return fail(400, 'filter must be "mine" or "all"')
    return ok({ sessions: ctx.backend.listSessions(filter) })
  }),
  route('createSession', 'POST', '/api/sessions', (ctx) => {
    const refused = forbidden(ctx, 'create_session')
    if (refused) return refused
    const req = body<CreateSessionRequest>(ctx)
    const spawnSource = req.spawnSource ?? 'web'
    if (!Array.isArray(req.repos) || req.repos.length === 0) return fail(400, 'repos is required and must be non-empty')
    const [first, ...rest] = req.repos
    if (!first || typeof first.name !== 'string' || typeof first.url !== 'string') return fail(400, 'each repo needs a name and a url')
    const runtime = req.runtime ?? 'opencode'
    if (runtime !== 'opencode' && caller(ctx).role !== 'admin') return fail(403, `only an administrator may name the runtime \`${runtime}\``)
    if (!(RUNTIMES as readonly string[]).includes(runtime)) return fail(422, `runtime \`${runtime}\` is not offered by this deployment`)
    const repo = ctx.backend.repos.entitlements.get(first.name)
    if (repo?.revoked) return fail(403, `repository entitlement revoked by an administrator: ${first.name}`)
    const session = ctx.backend.createSession(
      { spawnSource, title: req.title ?? null, prompt: typeof req.prompt === 'string' && req.prompt.trim() !== '' ? req.prompt.trim() : null, repos: [first, ...rest], modelId: req.modelId ?? null, effort: req.effort ?? null, planMode: req.planMode === true, runtime },
      caller(ctx).id,
    )
    return ok(session, 201)
  }),
  route('getSession', 'GET', '/api/sessions/:sessionId', (ctx) => {
    const session = ctx.backend.session(ctx.params.sessionId ?? '')
    if (session === null) return fail(404, SESSION_NOT_FOUND)
    // GET /api/sessions/:id never carries the sandbox status: the session view reads it from the WebSocket (Session.sandboxStatus's own doc comment).
    // It names the creator, as the members table reads them now, and null for a session no person started (technical plan §13.3).
    const member = session.createdBy === null ? null : ctx.backend.access.member(session.createdBy)
    // Its routing decision is always there, null when the router never considered it (technical plan §50.6).
    return ok({ ...session, sandboxStatus: null, creator: member === null ? null : { userId: member.id, displayName: member.displayName }, routing: ctx.backend.routing.get(session.id) ?? null })
  }),
  // Gated as the session read is: any signed-in member, 404 for an unknown session.
  route('getSessionResult', 'GET', '/api/sessions/:sessionId/result', (ctx) => {
    const result = ctx.backend.result(ctx.params.sessionId ?? '')
    return result === null ? fail(404, SESSION_NOT_FOUND) : ok(result)
  }),
  // 404 before 403, as the server answers. A member stops a session they started, never a pull request's review session, which takes an administrator or a maintainer (isPRReviewSession, httpapi/stop.go).
  route('stopSession', 'POST', '/api/sessions/:sessionId/stop', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, SESSION_NOT_FOUND)
    const refused = forbidden(ctx, 'stop_session', ctx.backend.ownsOrJoined(sessionId) && ctx.backend.reviewedPullRequest(sessionId) === null)
    if (refused) return refused
    const answer = ctx.backend.stop(sessionId)
    return answer === null ? fail(404, SESSION_NOT_FOUND) : ok(answer, 202)
  }),
  route('listSessionEvents', 'GET', '/api/sessions/:sessionId/events', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, SESSION_NOT_FOUND)
    const limit = ctx.query.get('limit')
    return ok(ctx.backend.eventsPage(sessionId, ctx.query.get('cursor'), limit === null ? null : Number(limit)))
  }),
  route('mintWsToken', 'POST', '/api/sessions/:sessionId/ws-token', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    return ctx.backend.session(sessionId) === null ? fail(404, SESSION_NOT_FOUND) : ok(ctx.backend.mintWsToken(sessionId))
  }),
  route('createTurn', 'POST', '/api/sessions/:sessionId/turns', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, SESSION_NOT_FOUND)
    const refused = forbidden(ctx, 'prompt_session', ctx.backend.ownsOrJoined(sessionId))
    if (refused) return refused
    const { prompt, planMode, modelId, effort } = body<CreateTurnRequest>(ctx)
    if (typeof prompt !== 'string' || prompt.trim() === '') return fail(400, 'prompt is required')
    const id = ctx.backend.startTurn(sessionId, prompt.trim(), planMode === true, typeof modelId === 'string' ? modelId : null, typeof effort === 'string' ? effort : null)
    return ok({ id, status: 'pending' }, 201)
  }),
  // Gated as the session read is (technical plan §45.3): any signed-in member, 404 for an unknown session.
  route('listSessionTurns', 'GET', '/api/sessions/:sessionId/turns', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    return ctx.backend.session(sessionId) === null ? fail(404, SESSION_NOT_FOUND) : ok(ctx.backend.turns(sessionId))
  }),
  route('listArtifacts', 'GET', '/api/sessions/:sessionId/artifacts', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    return ctx.backend.session(sessionId) === null ? fail(404, SESSION_NOT_FOUND) : ok({ artifacts: ctx.backend.artifacts(sessionId) })
  }),
  route('getModelCatalog', 'GET', '/api/models', (ctx) => ok({ ...MODEL_CATALOG, settingsModels: ctx.backend.settingsModels() })),

  // -- models added in Settings (technical plan §45.3) ----------------------
  route('listAddedModels', 'GET', '/api/models/added', (ctx) => ok(ctx.backend.listAddedModels())),
  route('createAddedModel', 'POST', '/api/models/added', (ctx) => {
    const refused = forbidden(ctx, 'manage_added_models', false)
    if (refused) return refused
    const req = body<CreateAddedModelRequest>(ctx)
    const problem = checkDraft(req, { forEdit: false })
    if (problem !== null) return fail(422, problem)
    if (MODEL_CATALOG.providers.some((p) => p.id === req.provider && p.models.some((m) => m.id === req.modelId))) return fail(409, "the generated catalogue already lists this model: it serves as generated, and is never added")
    if (ctx.backend.addedModelByName(`${req.provider}/${req.modelId}`) !== null) return fail(409, 'this model is already added: edit it, or restore it if it is retired')
    const me = caller(ctx)
    const now = new Date(ctx.backend.scheduler.now()).toISOString()
    const m: StoredModel = {
      id: ctx.backend.nextId(),
      runtime: 'pi',
      provider: req.provider as StoredModel['provider'],
      modelId: req.modelId ?? '',
      name: req.name === undefined || req.name === '' ? null : req.name,
      declaredEfforts: (req.declaredEfforts ?? []) as StoredModel['declaredEfforts'],
      defaultEffort: req.defaultEffort as StoredModel['defaultEffort'],
      contextWindow: req.contextWindow ?? 0,
      prices: req.prices ?? { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
      probeRepoUrl: req.probeRepoUrl ?? '',
      revision: 1,
      pricesSetByUserId: me.id,
      priceConfirmedByUserId: null,
      retiredAt: null,
      createdByUserId: me.id,
      createdAt: now,
      updatedAt: now,
    }
    return ok(ctx.backend.writeModel(m, 'added'), 201)
  }),
  route('updateAddedModel', 'PUT', '/api/models/added/:addedModelId', (ctx) =>
    addedModelWrite(ctx, (m, me) => {
      const req = body<UpdateAddedModelRequest>(ctx)
      const stale = revisionRefusal(m, req.revision)
      if (stale) return stale
      const problem = checkDraft({ ...req, provider: m.provider, modelId: m.modelId }, { forEdit: true })
      if (problem !== null) return fail(422, problem)
      const prices = req.prices ?? m.prices
      const priceChanged = (['input', 'output', 'cacheRead', 'cacheWrite'] as const).some((k) => prices[k] !== m.prices[k])
      return ok(
        ctx.backend.writeModel(
          {
            ...m,
            name: req.name === undefined || req.name === '' ? null : req.name,
            declaredEfforts: (req.declaredEfforts ?? m.declaredEfforts) as StoredModel['declaredEfforts'],
            defaultEffort: (req.defaultEffort ?? m.defaultEffort) as StoredModel['defaultEffort'],
            contextWindow: req.contextWindow ?? m.contextWindow,
            prices,
            probeRepoUrl: req.probeRepoUrl ?? m.probeRepoUrl,
            revision: m.revision + 1,
            pricesSetByUserId: priceChanged ? me.id : m.pricesSetByUserId,
            priceConfirmedByUserId: priceChanged ? null : m.priceConfirmedByUserId,
            lastProbe: undefined,
          },
          'edited',
        ),
      )
    }),
  ),
  route('confirmAddedModelPrices', 'POST', '/api/models/added/:addedModelId/confirm-prices', (ctx) =>
    addedModelWrite(ctx, (m, me) => {
      const stale = revisionRefusal(m, body<ConfirmAddedModelPricesRequest>(ctx).revision)
      if (stale) return stale
      if (m.priceConfirmedByUserId !== null) return fail(409, 'these prices are already confirmed')
      if (m.pricesSetByUserId === me.id) return fail(403, 'you set these prices: another administrator must confirm them')
      if (pricesOutsideBand(m.provider, m.prices).length === 0) return fail(422, 'every price is in band: there is nothing to confirm')
      return ok(ctx.backend.writeModel({ ...m, priceConfirmedByUserId: me.id }, 'edited'))
    }),
  ),
  route('setAddedModelDefault', 'POST', '/api/models/added/:addedModelId/default', (ctx) =>
    addedModelWrite(ctx, (m) => {
      const req = body<SetAddedModelDefaultRequest>(ctx)
      const stale = revisionRefusal(m, req.revision)
      if (stale) return stale
      if (typeof req.defaultEffort !== 'string' || !(m.declaredEfforts as string[]).includes(req.defaultEffort)) return fail(422, 'defaultEffort: must be one of the declared efforts')
      return ok(ctx.backend.writeModel({ ...m, defaultEffort: req.defaultEffort as StoredModel['defaultEffort'], revision: m.revision + 1, lastProbe: undefined }, 'edited'))
    }),
  ),
  route('probeAddedModel', 'POST', '/api/models/added/:addedModelId/probe', (ctx) =>
    addedModelWrite(ctx, (m) => {
      const reason = statusOf(m).inactiveReason
      if (reason === 'retired') return fail(409, 'this model is retired: restore it first')
      if (reason === 'awaiting_confirmation') return fail(409, 'another administrator must confirm these prices before the model is probed')
      if (reason === 'probe_running' || (reason === 'probe_pending' && m.lastProbe?.status === 'queued')) return ok(ctx.backend.writeModel(m, null), 202)
      return ok(ctx.backend.writeModel(m, 'requested'), 202)
    }),
  ),
  route('retireAddedModel', 'POST', '/api/models/added/:addedModelId/retire', (ctx) =>
    addedModelWrite(ctx, (m) => {
      if (m.retiredAt !== null) return fail(409, 'this model is already retired')
      const lastProbe = m.lastProbe && (m.lastProbe.status === 'queued' || m.lastProbe.status === 'running') ? undefined : m.lastProbe
      return ok(ctx.backend.writeModel({ ...m, retiredAt: new Date(ctx.backend.scheduler.now()).toISOString(), lastProbe }, null))
    }),
  ),
  route('restoreAddedModel', 'POST', '/api/models/added/:addedModelId/restore', (ctx) =>
    addedModelWrite(ctx, (m) => {
      if (m.retiredAt === null) return fail(409, 'this model is not retired')
      return ok(ctx.backend.writeModel({ ...m, retiredAt: null, revision: m.revision + 1, lastProbe: undefined }, 'edited'))
    }),
  ),

  // -- automations ---------------------------------------------------------
  route('listAutomations', 'GET', '/api/automations', (ctx) => {
    const createdBy = ctx.query.get('createdBy')
    const status = ctx.query.get('status')
    const me = caller(ctx)
    const automations = [...ctx.backend.automations.values()].filter((a) => (createdBy === null || a.createdBy === (createdBy === 'me' ? me.id : createdBy)) && (status === null || a.status === status))
    return ok({ automations })
  }),
  route('listAutomationInvocations', 'GET', '/api/automations/:automationId/invocations', (ctx) => {
    const id = ctx.params.automationId ?? ''
    return ctx.backend.automations.has(id) ? ok({ invocations: ctx.backend.invocations(id) }) : fail(404, AUTOMATION_NOT_FOUND)
  }),
  route('getAutomation', 'GET', '/api/automations/:automationId', (ctx) => {
    const automation = ctx.backend.automations.get(ctx.params.automationId ?? '')
    return automation ? ok({ ...automation }) : fail(404, AUTOMATION_NOT_FOUND)
  }),
  route('pauseAutomation', 'POST', '/api/automations/:automationId/pause', (ctx) => {
    const refused = forbidden(ctx, 'manage_automations')
    if (refused) return refused
    const id = ctx.params.automationId ?? ''
    const automation = ctx.backend.automations.get(id)
    if (!automation) return fail(404, AUTOMATION_NOT_FOUND)
    if (automation.status !== 'active') return fail(409, 'automation is not active')
    const paused = { ...automation, status: 'paused' as const, updatedAt: new Date(ctx.backend.scheduler.now()).toISOString() }
    ctx.backend.automations.set(id, paused)
    return ok(paused)
  }),
  route('getAgentRuntimes', 'GET', '/api/agent-runtimes', (ctx) => ok({ defaultRuntime: 'opencode', runtimes: caller(ctx).role === 'admin' ? [...RUNTIMES] : ['opencode'] })),
  route('createAutomation', 'POST', '/api/automations', (ctx) => {
    const refused = forbidden(ctx, 'manage_automations', false)
    if (refused) return refused
    const req = body<CreateAutomationRequest>(ctx)
    if (typeof req.name !== 'string' || req.name.trim() === '' || !Array.isArray(req.repos) || req.repos.length === 0) return fail(400, 'name and repos are required')
    const runtime = req.runtime ?? 'opencode'
    if (runtime !== 'opencode' && caller(ctx).role !== 'admin') return fail(403, `only an administrator may name the runtime \`${runtime}\``)
    if (!(RUNTIMES as readonly string[]).includes(runtime)) return fail(422, `runtime \`${runtime}\` is not offered by this deployment`)
    const problem = modelRefusal(ctx.backend, runtime, req.modelId ?? null)
    if (problem !== null) return fail(422, problem)
    const now = new Date(ctx.backend.scheduler.now()).toISOString()
    const automation: Automation = {
      id: ctx.backend.nextId(),
      name: req.name,
      prompt: req.prompt ?? null,
      repos: req.repos,
      status: 'active',
      consecutiveFailures: 0,
      createdBy: caller(ctx).id,
      createdAt: now,
      updatedAt: now,
      triggerType: req.triggerType ?? 'manual',
      triggerConfig: {},
      sandboxPathScope: null,
      sandboxMockConfigured: false,
      sandboxContractsPath: null,
      envVars: [],
      lastRunAt: null,
      lastRunStatus: null,
      artifactSummary: null,
      creatorUnauthorizedSince: null,
      sessionSpendCapUsd: null,
      runtime,
      modelId: req.modelId ?? null,
      heldModelId: null,
      heldReason: null,
      runHealth: null,
    }
    ctx.backend.automations.set(automation.id, automation)
    ctx.backend.refreshHolds()
    return ok({ automation: ctx.backend.automations.get(automation.id) ?? automation, webhookToken: null }, 201)
  }),
  route('setAutomationModel', 'PUT', '/api/automations/:automationId/model', (ctx) => {
    const refused = forbidden(ctx, 'manage_automations', false)
    if (refused) return refused
    const id = ctx.params.automationId ?? ''
    const automation = ctx.backend.automations.get(id)
    if (!automation) return fail(404, AUTOMATION_NOT_FOUND)
    const { modelId } = body<SetAutomationModelRequest>(ctx)
    if (modelId === undefined) return fail(400, 'modelId is required: null returns to the runtime default')
    const problem = modelRefusal(ctx.backend, automation.runtime, modelId)
    if (problem !== null) return fail(422, problem)
    ctx.backend.automations.set(id, { ...automation, modelId, updatedAt: new Date(ctx.backend.scheduler.now()).toISOString() })
    ctx.backend.refreshHolds()
    return ok(ctx.backend.automations.get(id) ?? automation)
  }),
  route('mintUpload', 'POST', '/api/sessions/:sessionId/uploads', (ctx) => {
    const sessionId = ctx.params.sessionId ?? ''
    if (ctx.backend.session(sessionId) === null) return fail(404, SESSION_NOT_FOUND)
    const refused = forbidden(ctx, 'upload_to_session', ctx.backend.ownsOrJoined(sessionId))
    if (refused) return refused
    const { filename, contentType, sizeBytes } = body<MintUploadRequest>(ctx)
    if (typeof filename !== 'string' || typeof contentType !== 'string' || typeof sizeBytes !== 'number') return fail(400, 'filename, contentType and sizeBytes are required')
    if (sizeBytes > MAX_UPLOAD_BYTES) return fail(413, 'file is larger than the 25 MiB upload limit')
    const uploadId = ctx.backend.nextId()
    ctx.backend.uploads.set(uploadId, { sessionId, filename, contentType, sizeBytes, stored: false })
    const expiresAt = new Date(ctx.backend.scheduler.now() + 10 * 60_000).toISOString()
    return ok({ uploadId, putUrl: `${DEMO_STORAGE_PREFIX}${uploadId}`, headers: { 'Content-Type': contentType }, expiresAt }, 201)
  }),
  route('confirmUpload', 'POST', '/api/sessions/:sessionId/uploads/:uploadId/complete', (ctx) => {
    const upload = ctx.backend.uploads.get(ctx.params.uploadId ?? '')
    if (!upload || upload.sessionId !== ctx.params.sessionId) return fail(404, 'upload not found')
    return ok(upload.stored ? { status: 'ready', failureReason: null } : { status: 'failed', failureReason: 'verification_failed' })
  }),
]

/** Every route the demo answers: the core ones above, then each other screen's, from its own file. */
export const DEMO_ROUTES: readonly DemoRoute[] = [...CORE_ROUTES, ...REVIEW_ROUTES, ...PLAN_ROUTES, ...WORKFLOW_ROUTES, ...PLATFORM_ROUTES, ...ACCESS_ROUTES, ...SECRETS_ROUTES, ...REPO_ROUTES, ...ANALYTICS_ROUTES, ...ROUTER_ROUTES]

/** Where the demo's presigned upload URLs point: the bytes are accepted and dropped, never stored. */
export const DEMO_STORAGE_PREFIX = '/demo-storage/'

/** dispatch answers one request: a route's reply, 401 for a signed-out call to a route that needs a session, a storage PUT, or the not-faked 501. */
export function dispatch(backend: DemoBackend, request: DemoRequest): Reply<unknown> {
  if (request.method === 'PUT' && request.path.startsWith(DEMO_STORAGE_PREFIX)) {
    const upload = backend.uploads.get(request.path.slice(DEMO_STORAGE_PREFIX.length))
    if (!upload) return fail(404, 'upload not found')
    backend.uploads.set(request.path.slice(DEMO_STORAGE_PREFIX.length), { ...upload, stored: true })
    return noContent()
  }
  for (const r of DEMO_ROUTES) {
    if (r.method !== request.method) continue
    const match = r.pattern.exec(request.path)
    if (!match) continue
    if (!r.isPublic && backend.me === null) return fail(401, 'unauthorized')
    const params: Record<string, string> = {}
    for (const [key, value] of Object.entries(match.groups ?? {})) params[key] = decodeURIComponent(value)
    return r.handle({ backend, me: backend.me, params, query: request.query, body: request.body })
  }
  return fail(NOT_FAKED_STATUS, `not faked in this demo yet: ${request.method} ${request.path}`)
}

// server.ts answers the SPA's REST calls from the demo backend. Each route
// names the endpoints.ts function whose request it answers, and its reply
// is typed as that function's own resolved type, so a field renamed in
// /contracts (and therefore in endpoints.ts's generated types) breaks this
// file's typecheck rather than drifting. A request no route answers gets
// 501 with the error body the server writes ({"error": ...}), which every
// screen already renders as a failed request: an unfaked call is never a
// silent empty success. ./notFakedYet.ts lists those endpoints, each with
// its reason, and __tests__/endpointCoverage.test.ts holds the two lists
// to every function endpoints.ts exports.
import type * as endpoints from '../api/endpoints'
import type { CreateTurnRequest, MergePullRequestRequest, MintUploadRequest, ModelCatalog, Member } from '@narvi/contracts/rest-dtos'

import { demoAuthorize, FORBIDDEN_MESSAGE, type DemoAction } from './authz'
import type { DemoBackend } from './backend'

type EndpointModule = typeof endpoints

/** EndpointName is every function endpoints.ts exports: the calls the SPA can make. */
export type EndpointName = {
  [K in keyof EndpointModule]: EndpointModule[K] extends (...args: never[]) => Promise<unknown> ? K : never
}[keyof EndpointModule]

type ResponseOf<E extends EndpointName> = Awaited<ReturnType<EndpointModule[E]>>

export type Reply<T> = { kind: 'json'; status: number; body: T } | { kind: 'empty' } | { kind: 'error'; status: number; message: string }

function ok<T>(body: T, status = 200): Reply<T> {
  return { kind: 'json', status, body }
}
function noContent(): Reply<undefined> {
  return { kind: 'empty' }
}
function fail(status: number, message: string): Reply<never> {
  return { kind: 'error', status, message }
}

/** The reply to a request no route answers: what a route the server does not implement amounts to here. */
export const NOT_FAKED_STATUS = 501

export interface DemoRequest {
  method: string
  path: string
  query: URLSearchParams
  body: unknown
}

interface RouteContext {
  backend: DemoBackend
  /** The signed-in caller; null only on a public route. */
  me: Member | null
  params: Record<string, string>
  query: URLSearchParams
  body: unknown
}

interface DemoRoute {
  endpoint: EndpointName
  method: string
  pattern: RegExp
  isPublic: boolean
  handle: (ctx: RouteContext) => Reply<unknown>
}

function compile(path: string): RegExp {
  const source = path.replace(/[.*+?^${}()|[\]\\]/g, '\\$&').replace(/:([A-Za-z]+)/g, '(?<$1>[^/]+)')
  return new RegExp(`^${source}$`)
}

function route<E extends EndpointName>(endpoint: E, method: string, path: string, handle: (ctx: RouteContext) => Reply<ResponseOf<E>>, isPublic = false): DemoRoute {
  return { endpoint, method, pattern: compile(path), isPublic, handle }
}

/** caller is the signed-in member a non-public route runs for (dispatch answers 401 before a route runs without one). */
function caller(ctx: RouteContext): Member {
  if (ctx.me === null) throw new Error('demo server: a non-public route ran signed out')
  return ctx.me
}

function forbidden(ctx: RouteContext, action: DemoAction, ownedOrJoined: boolean): Reply<never> | null {
  return demoAuthorize(caller(ctx).role, action, ownedOrJoined) ? null : fail(403, FORBIDDEN_MESSAGE)
}

/** body reads a JSON request body as T: the boundary where the server, too, decodes untyped JSON into its request type. */
function body<T>(ctx: RouteContext): Partial<T> {
  return typeof ctx.body === 'object' && ctx.body !== null ? (ctx.body as Partial<T>) : {}
}

const SESSION_NOT_FOUND = 'session not found'

const MODEL_CATALOG: ModelCatalog = {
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
  // A model an administrator added in Settings, active at this pin (pi only).
  settingsModels: [
    { runtime: 'pi', provider: 'anthropic', id: 'claude-next-1', name: 'Claude Next', contextWindow: 200_000, variants: ['low', 'medium', 'high'], defaultEffort: 'medium', cost: { input: 2.5, output: 10, cacheRead: 0.25, cacheWrite: 3 } },
  ],
}

const MAX_UPLOAD_BYTES = 25 * 1024 * 1024

export const DEMO_ROUTES: readonly DemoRoute[] = [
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
    const { repoFullName, prNumber } = body<MergePullRequestRequest>(ctx)
    const row = ctx.backend.findInboxRow((item) => item.repoFullName === repoFullName && item.prNumber === prNumber)
    if (row === null) return fail(404, 'pull request not found in your decision inbox')
    if (row.kind !== 'ready_to_merge' && row.acceptanceMergeable !== true && row.mergeableIfRequiredChecksPass !== true) {
      return fail(409, 'this pull request is not ready to merge')
    }
    ctx.backend.removeInboxRows((item) => item === row)
    return ok({ merged: true, mergeCommitSha: ctx.backend.nextId().replace(/-/g, '').padEnd(40, '0'), message: 'Pull Request successfully merged' })
  }),
  route('approvePlan', 'POST', '/api/sessions/:sessionId/plans/:planId/approve', (ctx) => {
    const { sessionId = '', planId = '' } = ctx.params
    if (ctx.backend.session(sessionId) === null) return fail(404, SESSION_NOT_FOUND)
    const refused = forbidden(ctx, 'approve_plan', ctx.backend.ownsOrJoined(sessionId))
    if (refused) return refused
    const row = ctx.backend.findInboxRow((item) => item.planId === planId && item.sessionId === sessionId)
    if (row === null) return fail(409, 'plan is not awaiting approval (already decided, or a stale id)')
    if (ctx.backend.busy(sessionId)) return fail(409, 'a turn is already pending, dispatched, or processing for this session')
    ctx.backend.removeInboxRows((item) => item === row)
    return ok({ planId, status: 'approved', turnId: ctx.backend.startApprovedBuild(sessionId) })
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
  route('getSession', 'GET', '/api/sessions/:sessionId', (ctx) => {
    const session = ctx.backend.session(ctx.params.sessionId ?? '')
    // GET /api/sessions/:id never carries the sandbox status: the session view reads it from the WebSocket (Session.sandboxStatus's own doc comment).
    return session === null ? fail(404, SESSION_NOT_FOUND) : ok({ ...session, sandboxStatus: null })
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
  route('getModelCatalog', 'GET', '/api/models', () => ok(MODEL_CATALOG)),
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

// routing.ts is what every file of demo routes shares: the route type, the
// reply shapes, and the helpers that read a request the way the server's
// handlers do. Each route names the endpoints.ts function whose request it
// answers, and its reply is typed as that function's own resolved type, so
// a field renamed in /contracts (and therefore in endpoints.ts's generated
// types) breaks the demo's typecheck rather than drifting.
import type * as endpoints from '../api/endpoints'
import type { Member } from '@narvi/contracts/rest-dtos'

import { demoAuthorize, FORBIDDEN_MESSAGE, type DemoAction } from './authz'
import type { DemoBackend } from './backend'

type EndpointModule = typeof endpoints

/** EndpointName is every function endpoints.ts exports: the calls the SPA can make. */
export type EndpointName = {
  [K in keyof EndpointModule]: EndpointModule[K] extends (...args: never[]) => Promise<unknown> ? K : never
}[keyof EndpointModule]

export type ResponseOf<E extends EndpointName> = Awaited<ReturnType<EndpointModule[E]>>

export type Reply<T> = { kind: 'json'; status: number; body: T } | { kind: 'empty' } | { kind: 'error'; status: number; message: string; fields?: Record<string, unknown> }

export function ok<T>(body: T, status = 200): Reply<T> {
  return { kind: 'json', status, body }
}
export function noContent(): Reply<undefined> {
  return { kind: 'empty' }
}
export function fail(status: number, message: string): Reply<never> {
  return { kind: 'error', status, message }
}
/** failWith is fail for an error body that carries more beside its error text, as the Merge refusal's unmetCriteria (httpapi's decisioninbox.go). */
export function failWith(status: number, message: string, fields: Record<string, unknown>): Reply<never> {
  return { kind: 'error', status, message, fields }
}

/** The reply to a request no route answers: what a route the server does not implement amounts to here. */
export const NOT_FAKED_STATUS = 501

export interface DemoRequest {
  method: string
  path: string
  query: URLSearchParams
  body: unknown
}

export interface RouteContext {
  backend: DemoBackend
  /** The signed-in caller; null only on a public route. */
  me: Member | null
  params: Record<string, string>
  query: URLSearchParams
  body: unknown
}

export interface DemoRoute {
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

export function route<E extends EndpointName>(endpoint: E, method: string, path: string, handle: (ctx: RouteContext) => Reply<ResponseOf<E>>, isPublic = false): DemoRoute {
  return { endpoint, method, pattern: compile(path), isPublic, handle }
}

/** caller is the signed-in member a non-public route runs for (dispatch answers 401 before a route runs without one). */
export function caller(ctx: RouteContext): Member {
  if (ctx.me === null) throw new Error('demo server: a non-public route ran signed out')
  return ctx.me
}

/** forbidden is httpapi's authorize helper: null when the caller's role may act, else the 403 the server writes. */
export function forbidden(ctx: RouteContext, action: DemoAction, ownedOrJoined = false): Reply<never> | null {
  return demoAuthorize(caller(ctx).role, action, ownedOrJoined) ? null : fail(403, FORBIDDEN_MESSAGE)
}

/** body reads a JSON request body as T: the boundary where the server, too, decodes untyped JSON into its request type. */
export function body<T>(ctx: RouteContext): Partial<T> {
  return typeof ctx.body === 'object' && ctx.body !== null ? (ctx.body as Partial<T>) : {}
}

/** now is the demo clock's present, as the server writes a timestamp. */
export function now(ctx: RouteContext): string {
  return new Date(ctx.backend.scheduler.now()).toISOString()
}

/** reasonRefusal is the 400 a required reason gets outside 1 to 500 characters after trimming (autonomy freeze, platform switch, repository revocation), or null. */
export function reasonRefusal(reason: unknown): Reply<never> | null {
  const trimmed = typeof reason === 'string' ? reason.trim() : ''
  if (trimmed === '') return fail(400, 'reason is required')
  if ([...trimmed].length > 500) return fail(400, 'reason must be at most 500 characters')
  return null
}

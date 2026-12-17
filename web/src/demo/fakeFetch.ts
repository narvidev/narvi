// fakeFetch.ts is the demo's stand-in for the network: every REST call
// the SPA makes goes through http.ts's request<T>, which calls the global
// fetch, so replacing that one function puts the demo server behind every
// screen without forking any of them. Same-origin requests outside the
// API (the dev server's own modules and assets) pass through to the real
// fetch; a request to any other origin is refused, so nothing the demo
// does can leave the machine.
import type { DemoBackend } from './backend'
import { DEMO_STORAGE_PREFIX, dispatch, type Reply } from './server'
import type { DemoScheduler } from './scheduler'

const HANDLED_PREFIXES = ['/api/', '/auth/', DEMO_STORAGE_PREFIX]

export interface DemoFetchOptions {
  /** The page's origin; requests are resolved against it, and any other origin is refused. */
  origin: string
  /** The real fetch, for same-origin requests the demo does not answer. */
  passThrough: typeof fetch
  scheduler: DemoScheduler
  /** How long each answer takes, so loading states show as they do against a server. */
  latencyMs: number
}

function urlOf(input: RequestInfo | URL): string {
  if (typeof input === 'string') return input
  if (input instanceof URL) return input.href
  return input.url
}

function readBody(raw: BodyInit | null | undefined): unknown {
  if (typeof raw !== 'string') return raw ?? undefined
  try {
    return JSON.parse(raw)
  } catch {
    return raw
  }
}

function toResponse(reply: Reply<unknown>): Response {
  switch (reply.kind) {
    case 'empty':
      return new Response(null, { status: 204 })
    case 'json':
      return new Response(JSON.stringify(reply.body), { status: reply.status, headers: { 'Content-Type': 'application/json' } })
    case 'error':
      return new Response(JSON.stringify({ error: reply.message, ...reply.fields }), { status: reply.status, headers: { 'Content-Type': 'application/json' } })
  }
}

export function makeDemoFetch(backend: DemoBackend, options: DemoFetchOptions): typeof fetch {
  return async (input, init) => {
    const url = new URL(urlOf(input), options.origin)
    if (url.origin !== new URL(options.origin).origin) {
      throw new TypeError(`demo: refused a request to ${url.origin}; the demo never leaves this browser`)
    }
    if (!HANDLED_PREFIXES.some((prefix) => url.pathname.startsWith(prefix))) {
      return options.passThrough(input, init)
    }
    const method = (init?.method ?? (input instanceof Request ? input.method : 'GET')).toUpperCase()
    const reply = dispatch(backend, { method, path: url.pathname, query: url.searchParams, body: readBody(init?.body) })
    if (options.latencyMs > 0) {
      await new Promise<void>((resolve) => options.scheduler.later(options.latencyMs, resolve))
    }
    if (init?.signal?.aborted) {
      throw new DOMException('The operation was aborted.', 'AbortError')
    }
    return toResponse(reply)
  }
}

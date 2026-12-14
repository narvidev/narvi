// fakeWebSocket.ts is the demo's client WebSocket (GET
// /sessions/{id}/ws?type=client, §6.2), answering the protocol
// ws/transport.ts speaks: a subscribe, the single typed `subscribed` reply,
// fetch_history pages, and every event the backend stores, broadcast as
// its raw payload. The app's session view builds its SessionStream without
// a wsFactory (session/useSessionStream.ts), so the transport constructs
// the global WebSocket; installDemoWebSocket wraps that constructor and
// hands back a DemoClientSocket for the client session URL alone. Every
// other socket (Vite's hot-reload channel) is the real one.
import type { FetchHistoryRequest, SubscribeRequest } from '@narvi/contracts/client-ws'

import type { DemoBackend } from './backend'
import type { DemoScheduler } from './scheduler'

const CLIENT_SESSION_PATH = /^\/sessions\/([^/]+)\/ws$/

/** The server's close code for a token it refuses (wshub/doc.go): the transport mints another and reconnects. */
const TOKEN_REFUSED = 4002

/** How long the demo takes to open a socket and to answer a frame. */
const OPEN_MS = 40
const REPLY_MS = 30

function isSubscribeRequest(frame: unknown): frame is SubscribeRequest {
  return typeof frame === 'object' && frame !== null && typeof (frame as SubscribeRequest).token === 'string' && typeof (frame as SubscribeRequest).clientId === 'string'
}

function isFetchHistoryRequest(frame: unknown): frame is FetchHistoryRequest & { type: 'fetch_history' } {
  return typeof frame === 'object' && frame !== null && (frame as { type?: unknown }).type === 'fetch_history'
}

export class DemoClientSocket extends EventTarget {
  static readonly CONNECTING = 0
  static readonly OPEN = 1
  static readonly CLOSING = 2
  static readonly CLOSED = 3

  readonly url: string
  readyState: number = DemoClientSocket.CONNECTING
  private readonly backend: DemoBackend
  private readonly scheduler: DemoScheduler
  private readonly sessionId: string
  private unsubscribe: (() => void) | null = null

  constructor(backend: DemoBackend, scheduler: DemoScheduler, url: string, sessionId: string) {
    super()
    this.backend = backend
    this.scheduler = scheduler
    this.url = url
    this.sessionId = sessionId
    scheduler.later(OPEN_MS, () => {
      if (this.readyState !== DemoClientSocket.CONNECTING) return
      this.readyState = DemoClientSocket.OPEN
      this.dispatchEvent(new Event('open'))
    })
  }

  send(data: string): void {
    if (this.readyState !== DemoClientSocket.OPEN) return
    let frame: unknown
    try {
      frame = JSON.parse(data)
    } catch {
      return
    }
    if (this.unsubscribe === null) {
      if (!isSubscribeRequest(frame)) return
      const subscription = this.backend.subscribe(this.sessionId, frame.token, (payload) => this.deliver(payload))
      if (subscription === null) {
        this.close(TOKEN_REFUSED, 'token refused')
        return
      }
      this.unsubscribe = subscription.unsubscribe
      this.scheduler.later(REPLY_MS, () => this.deliver(subscription.payload))
      return
    }
    if (isFetchHistoryRequest(frame)) {
      this.scheduler.later(REPLY_MS, () => this.deliver(this.backend.fetchHistory(this.sessionId, frame.cursor ?? null, frame.limit ?? null)))
    }
  }

  close(_code?: number, _reason?: string): void {
    if (this.readyState === DemoClientSocket.CLOSED) return
    this.readyState = DemoClientSocket.CLOSED
    this.unsubscribe?.()
    this.unsubscribe = null
    this.scheduler.later(0, () => this.dispatchEvent(new Event('close')))
  }

  private deliver(frame: unknown): void {
    if (this.readyState !== DemoClientSocket.OPEN) return
    this.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(frame) }))
  }
}

/** clientSessionId returns the session a client WebSocket URL names, or null for any other socket. */
export function clientSessionId(url: string, origin: string): string | null {
  const parsed = new URL(url, origin)
  const match = CLIENT_SESSION_PATH.exec(parsed.pathname)
  if (!match?.[1] || parsed.searchParams.get('type') !== 'client') return null
  return decodeURIComponent(match[1])
}

/** demoWebSocketConstructor wraps Real so constructing it for a client session URL returns a DemoClientSocket; any other URL constructs Real itself. */
export function demoWebSocketConstructor(Real: typeof WebSocket, backend: DemoBackend, scheduler: DemoScheduler, origin: string): typeof WebSocket {
  return new Proxy(Real, {
    construct(target, args: unknown[]) {
      const url = String(args[0])
      const sessionId = clientSessionId(url, origin)
      if (sessionId === null) return Reflect.construct(target, args) as object
      return new DemoClientSocket(backend, scheduler, url, sessionId)
    },
  })
}

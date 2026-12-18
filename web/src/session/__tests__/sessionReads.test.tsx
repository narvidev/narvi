// sessionReads.test.tsx -- when the Session view reads the status and the
// result again (§12.2 item 1, §43.20): after the delay each answer suggests,
// at each turn's end and after each action, and never in a storm when the
// socket reconnects or after the view unmounts; when no event has come for
// 60 s on an open turn; and Stop session, asked first, sent only once
// confirmed. renderToStaticMarkup runs no effect, so these hooks mount with
// react-dom's client renderer, whose effects run, under fake timers.
//
// The suite runs in plain Node (vitest.config.ts: no DOM). Each probe
// renders nothing, so the renderer only needs a container to mount into:
// the few properties react-dom reads of one, its document and window,
// stand in for a browser's. The endpoints are the one module replaced.
// TanStack Query decides once, as it loads, whether it runs on a server (no
// window), where it never polls: a window is set before it loads, so the
// reads poll as they do in a browser.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.hoisted(() => {
  const g = globalThis as { window?: object }
  g.window ??= { addEventListener() {}, removeEventListener() {} }
})

import { act, useEffect } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { notifyManager, QueryClient, QueryClientProvider } from '@tanstack/react-query'

import type * as Endpoints from '../../api/endpoints'
import { approvePlan, createTurn, getSessionActivity, getSessionResult, stopSession } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { usePanelActions, useStopSession, type PanelActionsState, type StopSessionState } from '../useSessionActions'
import { NO_RECENT_EVENT_MS } from '../statePanelModel'
import { AGE_TICK_MS, useQuietTurn, useSessionReads, type SessionReads } from '../useSessionReads'
import { activity, outcome } from './fixtures/statePanel'

vi.mock('../../api/endpoints', async (importOriginal) => {
  const actual = await importOriginal<typeof Endpoints>()
  return { ...actual, getSessionActivity: vi.fn(), getSessionResult: vi.fn(), stopSession: vi.fn(), approvePlan: vi.fn(), createTurn: vi.fn() }
})

const SESSION = 's1'

function headlessContainer(): { container: Element; view: object } {
  const listeners = { addEventListener() {}, removeEventListener() {} }
  const view = { HTMLIFrameElement: class {}, document: null as unknown, event: undefined, ...listeners }
  const document = { nodeType: 9, nodeName: '#document', defaultView: view, activeElement: null, body: null, ...listeners }
  view.document = document
  const container = { nodeType: 1, nodeName: 'DIV', tagName: 'DIV', namespaceURI: 'http://www.w3.org/1999/xhtml', ownerDocument: document, textContent: '', ...listeners }
  return { container: container as unknown as Element, view }
}

const host = globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean; window?: object }
let root: Root
let client: QueryClient

beforeEach(() => {
  vi.useFakeTimers()
  // TanStack Query tells its observers on a timer of its own, taken as it
  // loaded: it goes through the fake timers, so a test decides when.
  notifyManager.setScheduler((cb) => setTimeout(cb, 0))
  const { container, view } = headlessContainer()
  host.IS_REACT_ACT_ENVIRONMENT = true
  host.window = view
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  root = createRoot(container)
  vi.mocked(getSessionActivity).mockReset()
  vi.mocked(getSessionResult).mockReset()
  vi.mocked(stopSession).mockReset()
  vi.mocked(approvePlan).mockReset()
  vi.mocked(createTurn).mockReset()
  vi.mocked(getSessionResult).mockResolvedValue(outcome({ suggestedDelaySeconds: 300 }))
})

afterEach(async () => {
  await act(async () => root.unmount())
  client.clear()
  delete host.window
  delete host.IS_REACT_ACT_ENVIRONMENT
  vi.useRealTimers()
})

async function advance(ms: number): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms)
  })
}

async function show(node: React.ReactNode): Promise<void> {
  await act(async () => {
    root.render(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
  })
  await advance(0)
}

// What each probe's hook answered at its latest render, kept by an effect.
type Seen = { reads?: SessionReads; quiet?: { stale: boolean; nowMs: number }; stop?: StopSessionState; actions?: PanelActionsState }
const seen: Seen = {}
function useSeen<K extends keyof Seen>(key: K, value: Seen[K]): void {
  useEffect(() => {
    seen[key] = value
  })
}
function ReadsProbe({ endedTurns, historyLoaded }: { endedTurns: number; historyLoaded: boolean }) {
  useSeen('reads', useSessionReads(SESSION, endedTurns, historyLoaded))
  return null
}
function latest<K extends keyof typeof seen>(key: K): NonNullable<(typeof seen)[K]> {
  const value = seen[key]
  if (value === undefined) throw new Error(`no ${key} rendered yet`)
  return value as NonNullable<(typeof seen)[K]>
}

describe('useSessionReads -- the status and the result, read again when they can have changed', () => {
  const statusReads = () => vi.mocked(getSessionActivity).mock.calls.length
  const resultReads = () => vi.mocked(getSessionResult).mock.calls.length

  // MUTATION TEST: make readAgainInterval return false and re-run -- the
  // status is read once and never again.
  it('reads the status again after its suggestedDelaySeconds, and the result after its own', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ activity: 'running', settled: false, suggestedDelaySeconds: 5 }))
    vi.mocked(getSessionResult).mockResolvedValue(outcome({ activity: 'running', suggestedDelaySeconds: 30 }))
    await show(<ReadsProbe endedTurns={0} historyLoaded />)
    expect(statusReads()).toBe(1)
    expect(resultReads()).toBe(1)
    await advance(4_999)
    expect(statusReads()).toBe(1)
    await advance(1)
    expect(statusReads()).toBe(2)
    await advance(30_000 - 5_000)
    expect(resultReads()).toBe(2)
  })

  // MUTATION TEST: remove the rereadSessionState call in useSessionReads
  // and re-run -- the turn's end reads nothing.
  it("reads both again at a turn's end, once, and not for the turns the history arrives with", async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ suggestedDelaySeconds: 300 }))
    await show(<ReadsProbe endedTurns={0} historyLoaded={false} />)
    expect(statusReads()).toBe(1)
    // The history arrives with three ended turns: the baseline, no read.
    await show(<ReadsProbe endedTurns={3} historyLoaded />)
    expect(statusReads()).toBe(1)
    // A live turn ends.
    await show(<ReadsProbe endedTurns={4} historyLoaded />)
    expect(statusReads()).toBe(2)
    expect(resultReads()).toBe(2)
    // Rendering again with the same count reads nothing more.
    await show(<ReadsProbe endedTurns={4} historyLoaded />)
    expect(statusReads()).toBe(2)
  })

  it('reads nothing more when the socket reconnects and replays what the view already holds', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ suggestedDelaySeconds: 300 }))
    await show(<ReadsProbe endedTurns={3} historyLoaded />)
    for (let i = 0; i < 20; i += 1) await show(<ReadsProbe endedTurns={3} historyLoaded />)
    expect(statusReads()).toBe(1)
    expect(resultReads()).toBe(1)
  })

  it('says a failed first status read as failed, and reads it again on Read again', async () => {
    vi.mocked(getSessionActivity).mockRejectedValueOnce(new ApiError(500, 'internal error', null)).mockResolvedValue(activity({ suggestedDelaySeconds: 300 }))
    await show(<ReadsProbe endedTurns={0} historyLoaded />)
    await advance(0)
    expect(latest('reads').status.state).toBe('failed')
    // No read again on its own while the latest failed: the panel offers Read again.
    await advance(10 * 60_000)
    expect(statusReads()).toBe(1)
    await act(async () => latest('reads').readAgain())
    await advance(0)
    expect(statusReads()).toBe(2)
    expect(latest('reads').status.state).toBe('answered')
  })

  // MUTATION TEST: map the status to its data whenever data is there,
  // before isError, and re-run -- the older answer shows after a failed read.
  it('says a failed status read as failed, never the answer before it', async () => {
    vi.mocked(getSessionActivity).mockResolvedValueOnce(activity({ activity: 'finished', suggestedDelaySeconds: 2 })).mockRejectedValue(new ApiError(500, 'internal error', null))
    await show(<ReadsProbe endedTurns={0} historyLoaded />)
    expect(latest('reads').status.state).toBe('answered')
    let told: string | null = null
    client.getQueryCache().find({ queryKey: ['session', SESSION, 'activity'] })?.observers[0]?.subscribe((r) => (told = r.status))
    await advance(2_000)
    await advance(0)
    expect(statusReads()).toBe(2)
    expect(told).toBe('error')
    // The observer has told the view; its next render reads the failure,
    // whatever answer came before.
    await show(<ReadsProbe endedTurns={0} historyLoaded />)
    expect(latest('reads').status.state).toBe('failed')
    await advance(10 * 60_000)
    expect(statusReads()).toBe(2)
  })

  it('learns the database clock from the status answer', async () => {
    vi.setSystemTime(Date.parse('2026-12-18T14:40:00Z'))
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ observedAt: '2026-12-18T14:40:07Z' }))
    await show(<ReadsProbe endedTurns={0} historyLoaded />)
    expect(latest('reads').clockOffsetMs).toBe(7_000)
  })

  it('leaves no read running once the view unmounts', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ activity: 'running', settled: false, suggestedDelaySeconds: 2 }))
    vi.mocked(getSessionResult).mockResolvedValue(outcome({ suggestedDelaySeconds: 30 }))
    await show(<ReadsProbe endedTurns={0} historyLoaded />)
    await advance(2_000)
    const before = statusReads()
    await act(async () => root.unmount())
    await advance(10 * 60_000)
    expect(statusReads()).toBe(before)
    root = createRoot(headlessContainer().container)
  })
})

function QuietProbe({ open, sinceMs }: { open: boolean; sinceMs: number | null }) {
  useSeen('quiet', useQuietTurn(open, sinceMs, 0))
  return null
}

describe('useQuietTurn -- no event for 60 s while a turn is open', () => {
  // MUTATION TEST: replace NO_RECENT_EVENT_MS with 0 in useQuietTurn's
  // threshold and re-run -- the turn reads quiet at once.
  it('turns quiet exactly 60 s after the last event, not before', async () => {
    vi.setSystemTime(Date.parse('2026-12-18T14:40:00Z'))
    await show(<QuietProbe open sinceMs={Date.now()} />)
    expect(latest('quiet').stale).toBe(false)
    await advance(NO_RECENT_EVENT_MS - 1)
    expect(latest('quiet').stale).toBe(false)
    await advance(1)
    expect(latest('quiet').stale).toBe(true)
  })

  it('counts from the event, not from the mount: a turn quiet for long reads quiet at once', async () => {
    vi.setSystemTime(Date.parse('2026-12-18T14:40:00Z'))
    await show(<QuietProbe open sinceMs={Date.now() - 4 * 60_000} />)
    expect(latest('quiet').stale).toBe(true)
  })

  it('a new event starts the 60 s again', async () => {
    vi.setSystemTime(Date.parse('2026-12-18T14:40:00Z'))
    const first = Date.now()
    await show(<QuietProbe open sinceMs={first} />)
    await advance(50_000)
    await show(<QuietProbe open sinceMs={first + 50_000} />)
    await advance(50_000)
    expect(latest('quiet').stale).toBe(false)
    await advance(10_000)
    expect(latest('quiet').stale).toBe(true)
  })

  it('is never quiet with no turn open', async () => {
    await show(<QuietProbe open={false} sinceMs={Date.now()} />)
    await advance(5 * 60_000)
    expect(latest('quiet').stale).toBe(false)
  })

  it('says the ages again while a turn is open, and stops every timer when the turn closes or the view unmounts', async () => {
    vi.setSystemTime(Date.parse('2026-12-18T14:40:00Z'))
    await show(<QuietProbe open sinceMs={Date.now()} />)
    const at = latest('quiet').nowMs
    await advance(AGE_TICK_MS)
    expect(latest('quiet').nowMs).toBe(at + AGE_TICK_MS)
    await show(<QuietProbe open={false} sinceMs={Date.now()} />)
    expect(vi.getTimerCount()).toBe(0)
    await show(<QuietProbe open sinceMs={Date.now()} />)
    expect(vi.getTimerCount()).toBeGreaterThan(0)
    await act(async () => root.unmount())
    expect(vi.getTimerCount()).toBe(0)
    root = createRoot(headlessContainer().container)
  })
})

function StopProbe() {
  useSeen('stop', useStopSession(SESSION))
  return null
}

describe('useStopSession -- asked first, sent only once confirmed', () => {
  // MUTATION TEST: send the stop from ask() and re-run -- a cancelled
  // confirmation stops the session.
  it('a cancelled confirmation sends nothing', async () => {
    vi.mocked(stopSession).mockResolvedValue({ sessionId: SESSION, requestedAt: '2026-12-18T14:40:00Z', reachedSessionIds: [SESSION], openTurns: 1 })
    await show(<StopProbe />)
    await act(async () => latest('stop').ask('panel'))
    expect(latest('stop').confirming).toBe('panel')
    expect(stopSession).not.toHaveBeenCalled()
    await act(async () => latest('stop').cancel())
    expect(latest('stop').confirming).toBeNull()
    expect(stopSession).not.toHaveBeenCalled()
  })

  it('a confirmed stop is sent once, closes the confirmation and says what it reached, and reads the status again', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ suggestedDelaySeconds: 300 }))
    vi.mocked(stopSession).mockResolvedValue({ sessionId: SESSION, requestedAt: '2026-12-18T14:40:00Z', reachedSessionIds: [SESSION, 'child-1'], openTurns: 2 })
    function Both() {
      useSessionReads(SESSION, 0, true)
      useSeen('stop', useStopSession(SESSION))
      return null
    }
    await show(<Both />)
    const readsBefore = vi.mocked(getSessionActivity).mock.calls.length
    await act(async () => latest('stop').ask('rail'))
    await act(async () => latest('stop').confirm())
    await advance(0)
    expect(stopSession).toHaveBeenCalledTimes(1)
    expect(stopSession).toHaveBeenCalledWith(SESSION, expect.anything())
    expect(latest('stop').confirming).toBeNull()
    expect(latest('stop').reached).toBe(2)
    expect(latest('stop').askedAt).toBe('rail')
    expect(vi.mocked(getSessionActivity).mock.calls.length).toBe(readsBefore + 1)
  })

  it('a stop the server refuses (403) says so with its text', async () => {
    vi.mocked(stopSession).mockRejectedValue(new ApiError(403, 'not authorized to perform this action', { error: 'not authorized to perform this action' }))
    await show(<StopProbe />)
    await act(async () => latest('stop').ask('panel'))
    await act(async () => latest('stop').confirm())
    await advance(0)
    expect(latest('stop').refusal).toBe('Refused: not authorized to perform this action')
  })
})

function ActionsProbe() {
  useSessionReads(SESSION, 0, true)
  useSeen('actions', usePanelActions(SESSION))
  return null
}

describe("usePanelActions -- the server's refusal in its own words, and a read after each action", () => {
  it('a 409 on Approve & build shows its text', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ suggestedDelaySeconds: 300 }))
    vi.mocked(approvePlan).mockRejectedValue(new ApiError(409, 'a turn is already pending, dispatched, or processing for this session', null))
    await show(<ActionsProbe />)
    await act(async () => latest('actions').approve('p2'))
    await advance(0)
    expect(approvePlan).toHaveBeenCalledWith(SESSION, 'p2', expect.anything())
    expect(latest('actions').refusal).toBe('Refused: a turn is already pending, dispatched, or processing for this session')
  })

  it('a 403 on Resume shows its text', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ suggestedDelaySeconds: 300 }))
    vi.mocked(createTurn).mockRejectedValue(new ApiError(403, 'not authorized to perform this action', null))
    await show(<ActionsProbe />)
    await act(async () => latest('actions').resume())
    await advance(0)
    expect(latest('actions').refusal).toBe('Refused: not authorized to perform this action')
  })

  // MUTATION TEST: drop afterAction from Approve & build's onSettled and
  // re-run -- the approval reads nothing again.
  it('reads the status and the result again after Approve & build', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ suggestedDelaySeconds: 300 }))
    vi.mocked(approvePlan).mockResolvedValue({} as Awaited<ReturnType<typeof approvePlan>>)
    await show(<ActionsProbe />)
    const status = vi.mocked(getSessionActivity).mock.calls.length
    const result = vi.mocked(getSessionResult).mock.calls.length
    await act(async () => latest('actions').approve('p2'))
    await advance(0)
    expect(vi.mocked(getSessionActivity).mock.calls.length).toBe(status + 1)
    expect(vi.mocked(getSessionResult).mock.calls.length).toBe(result + 1)
  })

  // MUTATION TEST: drop afterAction from Resume's onSettled and re-run --
  // Resume reads nothing again.
  it('reads the status and the result again after Resume', async () => {
    vi.mocked(getSessionActivity).mockResolvedValue(activity({ suggestedDelaySeconds: 300 }))
    vi.mocked(createTurn).mockResolvedValue({ id: 't5', status: 'pending' } as Awaited<ReturnType<typeof createTurn>>)
    await show(<ActionsProbe />)
    const status = vi.mocked(getSessionActivity).mock.calls.length
    const result = vi.mocked(getSessionResult).mock.calls.length
    await act(async () => latest('actions').resume())
    await advance(0)
    expect(vi.mocked(getSessionActivity).mock.calls.length).toBe(status + 1)
    expect(vi.mocked(getSessionResult).mock.calls.length).toBe(result + 1)
    expect(latest('actions').refusal).toBeNull()
  })
})

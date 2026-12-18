// useSessionReads.ts -- the Session view's two reads of where the session
// stands (§12.2 item 1; technical plan §43.20): GET
// /api/sessions/{sessionID}/status (SessionActivity) and GET
// /api/sessions/{sessionID}/result (SessionOutcome). Each is read when the
// view opens, again after the delay its own answer suggests
// (suggestedDelaySeconds), again at each turn's end (rereadSessionState) and
// after each action that creates a turn or changes the session's state
// (startSessionAction, then settleSessionAction, wherever the action is
// sent: the panel, the rail, the composer, the failed turn's card, the plan,
// the runs and the review views, the decision inbox). From an action's send
// until a read made after it has answered, a read's earlier answer is never
// presented as the session's state: the view says it is reading. A turn's
// end is a turn of the timeline gaining its outcome once the history has
// been read to its end: the history's own replay, and a socket that
// reconnects and replays what the view already holds, end no turn the view
// had not counted, so neither starts a read. Nothing polls once the view
// unmounts: the interval is the query's own, stopped with its observer.
import { useEffect, useRef, useState } from 'react'
import { useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'

import type { SessionActivity, SessionOutcome } from '@narvi/contracts/rest-dtos'

import { getSessionActivity, getSessionResult } from '../api/endpoints'
import { sessionQueryKeys } from '../api/queryKeys'
import { NO_RECENT_EVENT_MS } from './statePanelModel'

/** How often the panel's ages ("5 s ago", "4 min") are said again while a turn is open. */
export const AGE_TICK_MS = 15_000

/**
 * REQUEST_TIMEOUT_MS: a read of the session's state, or an action on it,
 * with no answer after this long is given up and said as such: a read as
 * failed, the panel offering Read again; an action as unanswered, its mark
 * released and the session read again.
 */
export const REQUEST_TIMEOUT_MS = 15_000

/** RequestTimeoutError is a request given up after REQUEST_TIMEOUT_MS without an answer. */
export class RequestTimeoutError extends Error {
  constructor() {
    super(`no answer within ${REQUEST_TIMEOUT_MS / 1000} s`)
    this.name = 'RequestTimeoutError'
  }
}

/**
 * withinTimeout runs call with a signal that aborts after REQUEST_TIMEOUT_MS
 * (or with outer), and settles with RequestTimeoutError at that moment
 * whether or not the request honours its signal.
 */
export function withinTimeout<T>(call: (signal: AbortSignal) => Promise<T>, outer?: AbortSignal): Promise<T> {
  const controller = new AbortController()
  const abortOuter = () => controller.abort(outer?.reason)
  outer?.addEventListener('abort', abortOuter)
  return new Promise<T>((resolve, reject) => {
    const timer = setTimeout(() => {
      const timeout = new RequestTimeoutError()
      controller.abort(timeout)
      reject(timeout)
    }, REQUEST_TIMEOUT_MS)
    const done = () => {
      clearTimeout(timer)
      outer?.removeEventListener('abort', abortOuter)
    }
    call(controller.signal).then(
      (value) => {
        done()
        resolve(value)
      },
      (error: unknown) => {
        done()
        reject(error)
      },
    )
  })
}

/** retryUnlessTimeout keeps the client's own retry rule, but never retries a read given up after REQUEST_TIMEOUT_MS: the timeout is when it fails. */
function retryUnlessTimeout(queryClient: QueryClient): (failureCount: number, error: Error) => boolean {
  const base = queryClient.getDefaultOptions().queries?.retry ?? 3
  return (failureCount, error) => {
    if (error instanceof RequestTimeoutError) return false
    if (typeof base === 'function') return Boolean(base(failureCount, error))
    if (typeof base === 'boolean') return base
    return failureCount < base
  }
}

/** readAgainInterval is a read's next read: after the delay its last answer suggested, and none while it has no answer or its latest read failed (the panel then offers Read again). */
export function readAgainInterval(state: { status: string; data?: { suggestedDelaySeconds: number } }): number | false {
  if (state.status === 'error' || state.data === undefined) return false
  return Math.max(1, state.data.suggestedDelaySeconds) * 1000
}

/** rereadSessionState reads the status and the result again, an in-flight read given up for a new one: at a turn's end, and once an action settles. */
export function rereadSessionState(queryClient: QueryClient, sessionId: string): void {
  void queryClient.invalidateQueries({ queryKey: sessionQueryKeys.activity(sessionId), exact: true })
  void queryClient.invalidateQueries({ queryKey: sessionQueryKeys.result(sessionId), exact: true })
}

/**
 * SessionActionMark is the session's latest action from this browser, kept
 * in the query cache so every reader of the session sees it: how many of
 * its actions are still in flight, and how many answers each read had
 * received when the latest one settled. An answer counted at or before that
 * mark predates the action's effect.
 */
export interface SessionActionMark {
  inFlight: number
  statusAnswers: number
  resultAnswers: number
}

function answersOf(queryClient: QueryClient, sessionId: string): { statusAnswers: number; resultAnswers: number } {
  return {
    statusAnswers: queryClient.getQueryState(sessionQueryKeys.activity(sessionId))?.dataUpdateCount ?? 0,
    resultAnswers: queryClient.getQueryState(sessionQueryKeys.result(sessionId))?.dataUpdateCount ?? 0,
  }
}

/** startSessionAction marks an action sent on sessionId: until it settles and a read after it answers, the reads present no earlier answer as the session's state. */
export function startSessionAction(queryClient: QueryClient, sessionId: string): void {
  const mark = queryClient.getQueryData<SessionActionMark>(sessionQueryKeys.action(sessionId))
  queryClient.setQueryData<SessionActionMark>(sessionQueryKeys.action(sessionId), { ...answersOf(queryClient, sessionId), inFlight: (mark?.inFlight ?? 0) + 1 })
}

/** settleSessionAction marks the action settled, whatever the server answered, and reads the status and the result again. */
export function settleSessionAction(queryClient: QueryClient, sessionId: string): void {
  const mark = queryClient.getQueryData<SessionActionMark>(sessionQueryKeys.action(sessionId))
  queryClient.setQueryData<SessionActionMark>(sessionQueryKeys.action(sessionId), { ...answersOf(queryClient, sessionId), inFlight: Math.max(0, (mark?.inFlight ?? 1) - 1) })
  rereadSessionState(queryClient, sessionId)
}

/** sessionActionCallbacks are the useMutation callbacks every action on a session takes, for the mutations that have no others of their own. */
export function sessionActionCallbacks(queryClient: QueryClient, sessionId: string): { onMutate: () => void; onSettled: () => void } {
  return { onMutate: () => startSessionAction(queryClient, sessionId), onSettled: () => settleSessionAction(queryClient, sessionId) }
}

export type StatusRead = { state: 'pending' } | { state: 'failed'; failedAt: number } | { state: 'answered'; activity: SessionActivity }
export type ResultRead = { state: 'pending' } | { state: 'failed' } | { state: 'answered'; outcome: SessionOutcome }

export interface SessionReads {
  status: StatusRead
  result: ResultRead
  /** The database's clock minus this browser's, as the latest status answer told it (observedAt); 0 before one. */
  clockOffsetMs: number
  /** True from an action's send until a read after it answers (startSessionAction). */
  awaitingAction: boolean
  /** Reads both again: the panel's Read again. */
  readAgain: () => void
}

/** The view's reads of one session: the status and the result queries, each given up after REQUEST_TIMEOUT_MS, and the session's action mark, never fetched. */
function readOptions(queryClient: QueryClient, sessionId: string) {
  return {
    status: {
      queryKey: sessionQueryKeys.activity(sessionId),
      queryFn: ({ signal }: { signal: AbortSignal }) => withinTimeout((s) => getSessionActivity(sessionId, s), signal),
      retry: retryUnlessTimeout(queryClient),
    },
    result: {
      queryKey: sessionQueryKeys.result(sessionId),
      queryFn: ({ signal }: { signal: AbortSignal }) => withinTimeout((s) => getSessionResult(sessionId, s), signal),
      retry: retryUnlessTimeout(queryClient),
    },
  }
}

function useActionMark(sessionId: string): SessionActionMark | null {
  // Never fetched: written by startSessionAction and settleSessionAction.
  const markQuery = useQuery<SessionActionMark | null>({ queryKey: sessionQueryKeys.action(sessionId), queryFn: () => null, enabled: false, staleTime: Infinity })
  return markQuery.data ?? null
}

interface ReadState<T> {
  isError: boolean
  errorUpdatedAt: number
  data: T | undefined
  dataUpdatedAt: number
}

/**
 * presentRead is a read as the view presents it: a failed latest read is
 * said as such, never the answer before it; and an answer that predates an
 * action is not the session's state, until a read after the action
 * answers. How many answers the read has had is the cache's count, read
 * again whenever an answer lands (its dataUpdatedAt moves with every one).
 */
function presentRead<T>(queryClient: QueryClient, key: readonly unknown[], read: ReadState<T>, markedAnswers: number | null, inFlight: boolean): { failed: boolean; data: T | undefined; beforeAction: boolean } {
  const answers = read.dataUpdatedAt === 0 ? 0 : (queryClient.getQueryState(key)?.dataUpdateCount ?? 0)
  const beforeAction = markedAnswers !== null && (inFlight || answers <= markedAnswers)
  return { failed: read.isError, data: read.data === undefined || beforeAction ? undefined : read.data, beforeAction }
}

function statusReadOf(failedAt: number, read: { failed: boolean; data: SessionActivity | undefined }): StatusRead {
  if (read.failed) return { state: 'failed', failedAt }
  return read.data === undefined ? { state: 'pending' } : { state: 'answered', activity: read.data }
}

/**
 * useSessionReads reads the status and the result of sessionId. endedTurns
 * counts the timeline's turns that have ended; historyLoaded is true once
 * the history has been read to its end. Only an increase of endedTurns seen
 * after that reads again: the count the history arrives with is the
 * baseline.
 */
export function useSessionReads(sessionId: string, endedTurns: number, historyLoaded: boolean): SessionReads {
  const queryClient = useQueryClient()
  const options = readOptions(queryClient, sessionId)
  const statusQuery = useQuery({ ...options.status, refetchInterval: (query) => readAgainInterval(query.state) })
  const resultQuery = useQuery({ ...options.result, refetchInterval: (query) => readAgainInterval(query.state) })
  const mark = useActionMark(sessionId)

  const counted = useRef<{ sessionId: string; endedTurns: number } | null>(null)
  useEffect(() => {
    if (!historyLoaded) return
    const seen = counted.current
    counted.current = { sessionId, endedTurns }
    if (seen === null || seen.sessionId !== sessionId) return
    if (endedTurns > seen.endedTurns) rereadSessionState(queryClient, sessionId)
  }, [endedTurns, historyLoaded, queryClient, sessionId])

  const inFlight = mark !== null && mark.inFlight > 0
  const statusRead = presentRead(queryClient, options.status.queryKey, statusQuery, mark?.statusAnswers ?? null, inFlight)
  const resultRead = presentRead(queryClient, options.result.queryKey, resultQuery, mark?.resultAnswers ?? null, inFlight)
  const status = statusReadOf(statusQuery.errorUpdatedAt, statusRead)
  const result: ResultRead = resultRead.failed ? { state: 'failed' } : resultRead.data === undefined ? { state: 'pending' } : { state: 'answered', outcome: resultRead.data }
  const observed = statusQuery.data === undefined ? Number.NaN : Date.parse(statusQuery.data.observedAt) - statusQuery.dataUpdatedAt
  const clockOffsetMs = Number.isFinite(observed) ? observed : 0

  return {
    status,
    result,
    clockOffsetMs,
    awaitingAction: statusRead.beforeAction,
    readAgain: () => {
      void statusQuery.refetch()
      void resultQuery.refetch()
    },
  }
}

/**
 * useCachedStatusRead is the status read of sessionId as the view presents
 * it, from the cache alone, never fetching: what the sessions list's open
 * row shows, from the session view's own reads, the list staying mounted
 * while the view moves from one session to the next.
 */
export function useCachedStatusRead(sessionId: string): StatusRead {
  const queryClient = useQueryClient()
  const options = readOptions(queryClient, sessionId)
  const statusQuery = useQuery({ ...options.status, enabled: false })
  const mark = useActionMark(sessionId)
  const read = presentRead(queryClient, options.status.queryKey, statusQuery, mark?.statusAnswers ?? null, mark !== null && mark.inFlight > 0)
  return statusReadOf(statusQuery.errorUpdatedAt, read)
}

/**
 * useQuietTurn says whether no event has come for NO_RECENT_EVENT_MS while a
 * turn is open (decisions 67 and 68), and what time it is on the database's
 * clock for the panel's ages. sinceMs is when the quiet began, on that
 * clock: the later of the log's last event and the open turn's start. One
 * timeout fires at the threshold, and one interval says the ages again
 * while a turn is open; both stop when the turn closes or the view
 * unmounts.
 */
export function useQuietTurn(open: boolean, sinceMs: number | null, clockOffsetMs: number): { stale: boolean; nowMs: number } {
  const [nowMs, setNowMs] = useState(() => Date.now() + clockOffsetMs)
  useEffect(() => {
    if (!open) return
    const tick = () => setNowMs(Date.now() + clockOffsetMs)
    tick()
    const due = sinceMs === null ? null : sinceMs + NO_RECENT_EVENT_MS - (Date.now() + clockOffsetMs)
    const threshold = due !== null && due > 0 ? setTimeout(tick, due) : null
    const ages = setInterval(tick, AGE_TICK_MS)
    return () => {
      if (threshold !== null) clearTimeout(threshold)
      clearInterval(ages)
    }
  }, [open, sinceMs, clockOffsetMs])
  const stale = open && sinceMs !== null && nowMs - sinceMs >= NO_RECENT_EVENT_MS
  return { stale, nowMs }
}

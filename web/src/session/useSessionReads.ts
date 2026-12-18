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
  /** True from an action's send until a read made after it has answered (startSessionAction). */
  awaitingAction: boolean
  /** Reads both again: the panel's Read again. */
  readAgain: () => void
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
  const statusQuery = useQuery({
    queryKey: sessionQueryKeys.activity(sessionId),
    queryFn: ({ signal }) => getSessionActivity(sessionId, signal),
    refetchInterval: (query) => readAgainInterval(query.state),
  })
  const resultQuery = useQuery({
    queryKey: sessionQueryKeys.result(sessionId),
    queryFn: ({ signal }) => getSessionResult(sessionId, signal),
    refetchInterval: (query) => readAgainInterval(query.state),
  })
  // Never fetched: written by startSessionAction and settleSessionAction.
  const markQuery = useQuery<SessionActionMark | null>({
    queryKey: sessionQueryKeys.action(sessionId),
    queryFn: () => null,
    enabled: false,
    staleTime: Infinity,
  })
  const mark = markQuery.data ?? null

  const counted = useRef<{ sessionId: string; endedTurns: number } | null>(null)
  useEffect(() => {
    if (!historyLoaded) return
    const seen = counted.current
    counted.current = { sessionId, endedTurns }
    if (seen === null || seen.sessionId !== sessionId) return
    if (endedTurns > seen.endedTurns) rereadSessionState(queryClient, sessionId)
  }, [endedTurns, historyLoaded, queryClient, sessionId])

  // The latest read decides: a failed read is said as such, never the
  // answer before it; and an answer that predates an action is not the
  // session's state, until a read after the action answers.
  // How many answers each read has had: the cache's count, read again
  // whenever an answer lands (its dataUpdatedAt moves with every answer).
  const answered = (key: readonly unknown[], updatedAt: number) => (updatedAt === 0 ? 0 : (queryClient.getQueryState(key)?.dataUpdateCount ?? 0))
  const statusAnswers = answered(sessionQueryKeys.activity(sessionId), statusQuery.dataUpdatedAt)
  const resultAnswers = answered(sessionQueryKeys.result(sessionId), resultQuery.dataUpdatedAt)
  const statusBeforeAction = mark !== null && (mark.inFlight > 0 || statusAnswers <= mark.statusAnswers)
  const resultBeforeAction = mark !== null && (mark.inFlight > 0 || resultAnswers <= mark.resultAnswers)
  const status: StatusRead = statusQuery.isError
    ? { state: 'failed', failedAt: statusQuery.errorUpdatedAt }
    : statusQuery.data === undefined || statusBeforeAction
      ? { state: 'pending' }
      : { state: 'answered', activity: statusQuery.data }
  const result: ResultRead = resultQuery.isError ? { state: 'failed' } : resultQuery.data === undefined || resultBeforeAction ? { state: 'pending' } : { state: 'answered', outcome: resultQuery.data }
  const observed = statusQuery.data === undefined ? Number.NaN : Date.parse(statusQuery.data.observedAt) - statusQuery.dataUpdatedAt
  const clockOffsetMs = Number.isFinite(observed) ? observed : 0

  return {
    status,
    result,
    clockOffsetMs,
    awaitingAction: statusBeforeAction,
    readAgain: () => {
      void statusQuery.refetch()
      void resultQuery.refetch()
    },
  }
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

// useSessionActions.ts -- the Session view's actions that write (§12.2
// item 1, §3.3): Stop session (mockups decision 68), asked first and sent only
// once the reader confirms; Approve & build and Resume (decision 67), Resume
// the panel's and the failed turn's card's alike; and Send, the composer's
// reply. Each is a route's own and refused by the server whatever the view
// offered: a refusal, a 403 or a 409, is said with the server's text. Each
// marks the session's reads from its send until a read after it answers
// (startSessionAction, settleSessionAction). Each hook's state belongs to
// the session it was asked on: a view that moves to another session shows
// none of it there, a confirmation, an answer or a request in flight.
import { useRef, useState } from 'react'
import { useMutation, useQueryClient, type QueryClient } from '@tanstack/react-query'

import type { CreateTurnRequest } from '@narvi/contracts/rest-dtos'

import { approvePlan, createTurn, retriggerReview, stopSession } from '../api/endpoints'
import { ApiError } from '../api/http'
import { planQueryKeys, sessionListQueryKeys, sessionQueryKeys } from '../api/queryKeys'
import { RESUME_PROMPT } from './resume'
import { RequestTimeoutError, settleSessionAction, startSessionAction, withinTimeout } from './useSessionReads'

/** The statuses that are a refusal: the role's (403) and the session's state (409, a turn already open, a plan awaiting approval, the session guard). */
const REFUSALS = new Set([403, 409])

/**
 * errorText is how a failed action reads: a refusal, a 403 or a 409, as
 * "Refused:" and the server's own text; an action given up after
 * REQUEST_TIMEOUT_MS as its own words, once ("No answer within 15 s"); any
 * other error with its own text.
 */
export function errorText(error: unknown): string {
  if (error instanceof RequestTimeoutError) return `${error.message.charAt(0).toUpperCase()}${error.message.slice(1)}. The session's state is read again.`
  if (error instanceof ApiError) return REFUSALS.has(error.status) ? `Refused: ${error.message}` : error.message
  return `Not sent: ${error instanceof Error ? error.message : String(error)}`
}

function afterAction(queryClient: QueryClient, sessionId: string): void {
  settleSessionAction(queryClient, sessionId)
  void queryClient.invalidateQueries({ queryKey: sessionQueryKeys.detail(sessionId), exact: true })
  void queryClient.invalidateQueries({ queryKey: planQueryKeys.list(sessionId), exact: true })
  void queryClient.invalidateQueries({ queryKey: sessionListQueryKeys.list('mine') })
  void queryClient.invalidateQueries({ queryKey: sessionListQueryKeys.list('all') })
}

/** Where Stop session was asked: the panel's or the rail's, each showing its own confirmation. */
export type StopPlace = 'panel' | 'rail'

export interface StopSessionState {
  /** Where the confirmation is open; null when none is. */
  confirming: StopPlace | null
  pending: boolean
  /** The server's refusal or error, as errorText says it; null when none. */
  refusal: string | null
  /** How many sessions the accepted request reached; null before one is accepted. */
  reached: number | null
  /** Where the latest request was asked, which says its answer. */
  askedAt: StopPlace | null
  ask: (place: StopPlace) => void
  cancel: () => void
  confirm: () => void
}

/**
 * useStopSession runs Stop session: asked first, the request sent only once
 * the reader confirms, never on the first click, once however often the
 * confirmation is clicked while it is in flight, and a cancelled
 * confirmation sends nothing.
 */
export function useStopSession(sessionId: string): StopSessionState {
  const queryClient = useQueryClient()
  const [asked, setAsked] = useState<{ sessionId: string; place: StopPlace; open: boolean } | null>(null)
  const sending = useRef<string | null>(null)
  const mutation = useMutation({
    mutationFn: (id: string) => withinTimeout((signal) => stopSession(id, signal)),
    onMutate: (id) => startSessionAction(queryClient, id),
    onSuccess: (_answer, id) => setAsked((a) => (a !== null && a.sessionId === id ? { ...a, open: false } : a)),
    onSettled: (_answer, _error, id) => {
      sending.current = null
      afterAction(queryClient, id)
    },
  })
  const here = asked !== null && asked.sessionId === sessionId ? asked : null
  const mine = mutation.variables === sessionId
  return {
    confirming: here !== null && here.open ? here.place : null,
    pending: mine && mutation.isPending,
    refusal: mine && mutation.isError ? errorText(mutation.error) : null,
    reached: mine && mutation.data !== undefined ? mutation.data.reachedSessionIds.length : null,
    askedAt: here?.place ?? null,
    ask: (place) => {
      if (mine) mutation.reset()
      setAsked({ sessionId, place, open: true })
    },
    cancel: () => setAsked((a) => (a !== null && a.sessionId === sessionId ? { ...a, open: false } : a)),
    confirm: () => {
      if (sending.current !== null) return
      sending.current = sessionId
      mutation.mutate(sessionId)
    },
  }
}

export interface ResumeState {
  pending: boolean
  /** The server's refusal or error, as errorText says it; null when none. */
  refusal: string | null
  resume: () => void
}

/** useResume sends Resume, RESUME_PROMPT through POST /api/sessions/{sessionID}/turns: the panel's and the failed turn's card's alike. */
export function useResume(sessionId: string): ResumeState & { reset: () => void } {
  const queryClient = useQueryClient()
  const mutation = useMutation({
    mutationFn: (id: string) => withinTimeout((signal) => createTurn(id, { prompt: RESUME_PROMPT, modelId: null, effort: null, planMode: false }, signal)),
    onMutate: (id) => startSessionAction(queryClient, id),
    onSettled: (_answer, _error, id) => afterAction(queryClient, id),
  })
  const mine = mutation.variables === sessionId
  return {
    pending: mine && mutation.isPending,
    refusal: mine && mutation.isError ? errorText(mutation.error) : null,
    resume: () => mutation.mutate(sessionId),
    reset: () => mutation.reset(),
  }
}

export interface PanelActionsState {
  pending: boolean
  refusal: string | null
  approve: (planId: string) => void
  resume: () => void
}

/** usePanelActions runs the panel's actions that write: Approve & build and Resume, each read back after it settles. */
export function usePanelActions(sessionId: string): PanelActionsState {
  const queryClient = useQueryClient()
  const approve = useMutation({
    mutationFn: (v: { sessionId: string; planId: string }) => withinTimeout((signal) => approvePlan(v.sessionId, v.planId, signal)),
    onMutate: (v) => startSessionAction(queryClient, v.sessionId),
    onSettled: (_answer, _error, v) => afterAction(queryClient, v.sessionId),
  })
  const resume = useResume(sessionId)
  const approveMine = approve.variables?.sessionId === sessionId
  const failed = approveMine && approve.isError ? errorText(approve.error) : resume.refusal
  return {
    pending: (approveMine && approve.isPending) || resume.pending,
    refusal: failed,
    approve: (planId) => {
      resume.reset()
      approve.mutate({ sessionId, planId })
    },
    resume: () => {
      approve.reset()
      resume.resume()
    },
  }
}

export interface SendTurnState {
  pending: boolean
  /** The server's refusal or error, as errorText says it; null when none. */
  refusal: string | null
  send: (body: CreateTurnRequest, onSent: () => void) => void
}

/** useSendTurn sends the composer's reply, a new turn, marked and read back as every other action is. */
export function useSendTurn(sessionId: string): SendTurnState {
  const queryClient = useQueryClient()
  const mutation = useMutation({
    mutationFn: (v: { sessionId: string; body: CreateTurnRequest }) => withinTimeout((signal) => createTurn(v.sessionId, v.body, signal)),
    onMutate: (v) => startSessionAction(queryClient, v.sessionId),
    onSettled: (_answer, _error, v) => {
      afterAction(queryClient, v.sessionId)
      void queryClient.invalidateQueries({ queryKey: sessionQueryKeys.events(v.sessionId) })
    },
  })
  const mine = mutation.variables?.sessionId === sessionId
  return {
    pending: mine && mutation.isPending,
    refusal: mine && mutation.isError ? errorText(mutation.error) : null,
    send: (body, onSent) => mutation.mutate({ sessionId, body }, { onSuccess: onSent }),
  }
}

/** useRetriggerReview re-runs a pull request's review (POST /api/sessions/{sessionID}/review/retrigger), a new turn, marked and read back as every other action is. */
export function useRetriggerReview(sessionId: string) {
  const queryClient = useQueryClient()
  return useMutation({
    mutationFn: () => withinTimeout((signal) => retriggerReview(sessionId, signal)),
    onMutate: () => startSessionAction(queryClient, sessionId),
    onSettled: () => settleSessionAction(queryClient, sessionId),
  })
}

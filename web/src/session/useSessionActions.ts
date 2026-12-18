// useSessionActions.ts -- the Session view's actions that write (§12.2
// item 1, §3.3): Stop session (mockups decision 68), asked first and sent only
// once the reader confirms; Approve & build and Resume (decision 67). Each
// is a route's own and refused by the server whatever the view offered: a
// refusal, a 403 or a 409, is said with the server's text. After each one
// the status and the result are read again (rereadSessionState).
import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'

import { approvePlan, createTurn, stopSession } from '../api/endpoints'
import { ApiError } from '../api/http'
import { planQueryKeys, sessionListQueryKeys, sessionQueryKeys } from '../api/queryKeys'
import { RESUME_PROMPT } from './Timeline'
import { rereadSessionState } from './useSessionReads'

/** refusalText is how a refused action reads: the server's own text, as its error body says it. */
export function refusalText(error: unknown): string {
  if (error instanceof ApiError) return `Refused: ${error.message}`
  return `Not sent: ${error instanceof Error ? error.message : String(error)}`
}

function afterAction(queryClient: ReturnType<typeof useQueryClient>, sessionId: string): void {
  rereadSessionState(queryClient, sessionId)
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
  /** The server's refusal, as refusalText says it; null when none. */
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
 * the reader confirms, never on the first click, and a cancelled
 * confirmation sends nothing.
 */
export function useStopSession(sessionId: string): StopSessionState {
  const queryClient = useQueryClient()
  const [confirming, setConfirming] = useState<StopPlace | null>(null)
  const [askedAt, setAskedAt] = useState<StopPlace | null>(null)
  const mutation = useMutation({
    mutationFn: () => stopSession(sessionId),
    onSuccess: () => setConfirming(null),
    onSettled: () => afterAction(queryClient, sessionId),
  })
  return {
    confirming,
    pending: mutation.isPending,
    refusal: mutation.isError ? refusalText(mutation.error) : null,
    reached: mutation.data === undefined ? null : mutation.data.reachedSessionIds.length,
    askedAt,
    ask: (place) => {
      mutation.reset()
      setAskedAt(place)
      setConfirming(place)
    },
    cancel: () => setConfirming(null),
    confirm: () => mutation.mutate(),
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
    mutationFn: (planId: string) => approvePlan(sessionId, planId),
    onSettled: () => afterAction(queryClient, sessionId),
  })
  const resume = useMutation({
    mutationFn: () => createTurn(sessionId, { prompt: RESUME_PROMPT, modelId: null, effort: null, planMode: false }),
    onSettled: () => afterAction(queryClient, sessionId),
  })
  const failed = approve.isError ? approve.error : resume.isError ? resume.error : null
  return {
    pending: approve.isPending || resume.isPending,
    refusal: failed === null ? null : refusalText(failed),
    approve: (planId) => {
      resume.reset()
      approve.mutate(planId)
    },
    resume: () => {
      approve.reset()
      resume.mutate()
    },
  }
}

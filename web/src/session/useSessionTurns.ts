// useSessionTurns.ts -- the timeline's read of GET /api/sessions/:id/turns
// (technical plan §45.3), behind each turn card's runtime line
// (turnRuntime.ts).
import { useEffect, useMemo, useRef } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import { listSessionTurns } from '../api/endpoints'
import { sessionQueryKeys } from '../api/queryKeys'
import type { TurnNode } from './timelineModel'
import { indexSessionTurns, turnRuntimeLine, turnsRefreshKey } from './turnRuntime'

// useSessionTurns reads GET /api/sessions/:id/turns for the timeline's
// per-turn runtime line: one request for the whole session, never one per
// turn. While the session runs, it reads again -- one request -- whenever a
// turn card gains the key it joins on or ends, which is when a turn the last
// read did not hold, or held as still running, can have been dispatched: so
// the live turn's line appears without a reload. The first read is the
// query's own; a refresh invalidates it, and the lines already shown stay
// while it runs.
export function useSessionTurns(sessionId: string, turns: TurnNode[]): (turn: TurnNode) => string | null {
  const queryClient = useQueryClient()
  const query = useQuery({
    queryKey: sessionQueryKeys.turns(sessionId),
    queryFn: ({ signal }) => listSessionTurns(sessionId, signal),
    retry: false,
  })
  const refreshKey = turnsRefreshKey(turns)
  const lastRefreshKey = useRef(refreshKey)
  useEffect(() => {
    if (lastRefreshKey.current === refreshKey) return
    lastRefreshKey.current = refreshKey
    void queryClient.invalidateQueries({ queryKey: sessionQueryKeys.turns(sessionId), exact: true })
  }, [queryClient, refreshKey, sessionId])
  const lookup = useMemo(() => indexSessionTurns(query.data?.turns ?? []), [query.data])
  return (turn) => {
    const read = lookup(turn.turnRef)
    return read === null ? null : turnRuntimeLine(read)
  }
}

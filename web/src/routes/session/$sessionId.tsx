// The session workspace (§12.2 item 1): sidebar (status chips, session
// source, My sessions/All filter, boot n/m) + the typed-event timeline
// (sub-task lane nesting, failure cards + Resume). Driven by §12.1's own
// WS pipeline (useSessionStream) rather than fetching independently --
// this route is that pipeline's first real consumer.
//
// Singular "/session/$sessionId", not the plural "/sessions/...": the
// PLURAL prefix is server-reserved (internal/adapters/inbound/webui/
// mount.go's own protectedPrefixes -- GET /sessions/{sessionID}/ws, §6.2's
// sandbox/client WS upgrade, lives there) and Mount's own r.NotFound
// handler 404s ANY path under it rather than ever falling back to the SPA
// shell, on purpose (doc.go's own "never let a typo'd/removed API route
// silently start serving the SPA instead" guarantee) -- confirmed live
// during this Step's own browser verification pass (the plural form
// 404'd for exactly this reason before this route was renamed).
//
// The redrawn view (§12.2 item 1, mockups decisions 67 to 71) reads where the session stands from the
// status and result reads (useSessionReads), never from the event log alone;
// its header's chip and the open row of the sidebar come from the session's
// activity (sessionStatus.ts's headerChip); a state panel sits above the
// conversation (statePanel.ts, StatePanel.tsx); the rail follows mockups
// decision 71's order, with Stop session while a turn is open; and the
// composer's status line sits above its field.
import { useEffect, useMemo, useRef, useState } from 'react'
import { createFileRoute } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import type { Session } from '@narvi/contracts/rest-dtos'

import { requireAuth } from '../../auth/requireAuth'
import { meQueryOptions } from '../../auth/session'
import { getSession, listPlans, listSessionTurns } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { planQueryKeys, sessionQueryKeys } from '../../api/queryKeys'
import { buildCostRollup } from '../../session/costRollup'
import { Composer } from '../../session/Composer'
import { parseParticipants } from '../../session/participants'
import { parseSandboxSnapshot } from '../../session/sandboxSnapshot'
import { parseSessionCorrelationId } from '../../session/sessionCorrelationId'
import { buildSandboxRailModel } from '../../session/sandboxRail'
import { SessionHeader } from '../../session/SessionHeader'
import { SessionRail } from '../../session/SessionRail'
import { deriveSessionRights, reviewSessionKnowledge } from '../../session/sessionRights'
import { SessionSidebar } from '../../session/SessionSidebar'
import { headerChip, isStillBooting } from '../../session/sessionStatus'
import { derivePanel, timelineAnchor, type LogOpenTurn } from '../../session/statePanelModel'
import { StatePanelView, StopSessionControl } from '../../session/StatePanel'
import { Timeline } from '../../session/Timeline'
import { buildTimelineModel, type TimelineModel } from '../../session/timelineModel'
import { usePanelActions, useStopSession } from '../../session/useSessionActions'
import { useQuietTurn, useSessionReads } from '../../session/useSessionReads'
import { useSessionStream } from '../../session/useSessionStream'
import '../../styles/session.css'

export const Route = createFileRoute('/session/$sessionId')({
  beforeLoad: requireAuth,
  component: SessionWorkspace,
})

/** The open turn as the log shows it: the live card, its calls, and the latest call still waiting for its result. */
function logOpenTurn(model: TimelineModel): LogOpenTurn | null {
  const last = model.turns[model.turns.length - 1]
  if (last === undefined || !last.live) return null
  let calls = 0
  let openCall: LogOpenTurn['openCall'] = null
  for (const step of last.steps) {
    for (const call of step.toolCalls) {
      calls += 1
      if (call.result === null) openCall = { callId: call.callId, toolName: call.toolName, input: call.input, startedAt: call.startedAt }
    }
  }
  return { firstEventId: last.firstEventId, calls, openCall }
}

function latest(...isoTimes: (string | null | undefined)[]): number | null {
  let best: number | null = null
  for (const iso of isoTimes) {
    if (iso === null || iso === undefined) continue
    const ms = Date.parse(iso)
    if (Number.isFinite(ms) && (best === null || ms > best)) best = ms
  }
  return best
}

function SessionWorkspace() {
  const { sessionId } = Route.useParams()
  const queryClient = useQueryClient()

  const sessionQuery = useQuery({
    queryKey: sessionQueryKeys.detail(sessionId),
    queryFn: ({ signal }) => getSession(sessionId, signal),
    // A 404 here is a definitive "this session does not exist" answer,
    // not a transient failure -- TanStack Query's own default (retry 3x
    // with backoff) would otherwise leave the "Loading session…" state
    // showing for several extra seconds on every genuinely-missing
    // session before the error state ever appears (confirmed live during
    // this Step's own browser verification pass: a bogus session id sat
    // on "Loading session…" for ~7s). Mirrors auth/session.ts's own
    // meQueryOptions precedent for the identical reasoning on a 401.
    retry: (failureCount, error) => {
      if (error instanceof ApiError && error.status === 404) return false
      return failureCount < 3
    },
  })
  const stream = useSessionStream(sessionId)
  const model = useMemo(() => buildTimelineModel(stream.events), [stream.events])
  const sandboxSnapshot = useMemo(() => parseSandboxSnapshot(stream.sandboxState), [stream.sandboxState])
  const sandboxModel = useMemo(
    () => buildSandboxRailModel(stream.events, sandboxSnapshot, stream.serverReportsSandbox),
    [stream.events, sandboxSnapshot, stream.serverReportsSandbox],
  )
  const costModel = useMemo(() => buildCostRollup(stream.events), [stream.events])
  const participants = useMemo(() => parseParticipants(stream.participantsState), [stream.participantsState])
  const correlationId = useMemo(() => parseSessionCorrelationId(stream.correlationIdState), [stream.correlationIdState])

  // The history is loaded once the stream has read it to its end, and stays
  // so for this session: a live event, or a socket that reconnects, reads a
  // page again without making the history new.
  const [loadedFor, setLoadedFor] = useState<string | null>(null)
  if (stream.syncState === 'complete' && loadedFor !== sessionId) setLoadedFor(sessionId)
  const historyLoaded = loadedFor === sessionId || stream.syncState === 'complete'
  const endedTurns = model.turns.reduce((n, t) => (t.outcome !== null ? n + 1 : n), 0)
  const reads = useSessionReads(sessionId, endedTurns, historyLoaded)
  const activity = reads.status.state === 'answered' ? reads.status.activity : null

  const meQuery = useQuery(meQueryOptions)
  const reader = meQuery.data === undefined ? null : { id: meQuery.data.id, role: meQuery.data.role }
  const review = reviewSessionKnowledge(reads.result)
  const creator = sessionQuery.data?.creator ?? null
  const rights = deriveSessionRights(reader, creator, review)
  const chip = headerChip(reads.status)

  const turnsQuery = useQuery({ queryKey: sessionQueryKeys.turns(sessionId), queryFn: ({ signal }) => listSessionTurns(sessionId, signal), retry: false })
  const plansQuery = useQuery({ queryKey: planQueryKeys.list(sessionId), queryFn: ({ signal }) => listPlans(sessionId, signal) })
  // The turns read names the queued and the open turn by their rank: read it
  // again when the status read says another turn is queued, open or ended.
  const turnsKey = activity === null ? null : `${activity.inFlightTurn?.turnId ?? ''}:${activity.pendingTurns}:${activity.lastRun?.turnId ?? ''}`
  const lastTurnsKey = useRef<string | null>(null)
  useEffect(() => {
    if (turnsKey === null) return
    const before = lastTurnsKey.current
    lastTurnsKey.current = turnsKey
    if (before !== null && before !== turnsKey) void queryClient.invalidateQueries({ queryKey: sessionQueryKeys.turns(sessionId), exact: true })
  }, [queryClient, sessionId, turnsKey])
  const turnsRead = turnsQuery.data
  const turnRank = (turnId: string): number | null => {
    if (turnsRead === undefined || turnsRead.truncated) return null
    const index = turnsRead.turns.findIndex((t) => t.id === turnId)
    return index < 0 ? null : index + 1
  }
  const pendingRow = turnsRead?.turns.find((t) => t.status === 'pending') ?? null
  const oldestPending = pendingRow === null ? null : { id: pendingRow.id, createdAt: pendingRow.createdAt }

  const plans = plansQuery.data?.plans ?? []
  const awaitingPlan = activity?.awaiting?.kind === 'plan' ? (plans.find((p) => p.id === activity.awaiting?.id) ?? null) : null
  const newestPlan = plans.reduce<(typeof plans)[number] | null>((best, p) => (best === null || p.version > best.version ? p : best), null)

  const openTurn = logOpenTurn(model)
  const lastEnvelope = stream.events[stream.events.length - 1]
  const lastEvent = lastEnvelope === undefined ? null : { type: lastEnvelope.type, at: lastEnvelope.createdAt }
  const turnIsOpen = activity !== null && (activity.inFlightTurn !== null || activity.pendingTurns > 0)
  // Quiet since the later of the log's last event and the open turn's start:
  // an event before the turn opened says nothing about it.
  const quietSinceMs = latest(lastEvent?.at, activity?.inFlightTurn?.dispatchedAt, oldestPending?.createdAt)
  const quiet = useQuietTurn(turnIsOpen, quietSinceMs, reads.clockOffsetMs)

  const stop = useStopSession(sessionId)
  const actions = usePanelActions(sessionId)
  const panel = derivePanel({
    historyLoaded,
    eventCount: stream.events.length,
    status: reads.status,
    result: reads.result,
    reader,
    creatorName: creator?.displayName ?? null,
    rights,
    review,
    turnRank,
    oldestPending,
    log: { openTurn, lastEvent, bootPhases: sandboxModel.bootPhases },
    plan: awaitingPlan === null ? null : { version: awaitingPlan.version },
    build: { modelId: sessionQuery.data?.buildModelId ?? null, effort: sessionQuery.data?.buildEffort ?? null },
    quiet: { stale: quiet.stale, sinceMs: quietSinceMs },
    nowMs: quiet.nowMs,
  })
  const failedTurn = [...model.turns].reverse().find((t) => t.outcome !== null && t.outcome.outcome !== 'completed')
  const targets = {
    liveTurnId: openTurn === null ? null : timelineAnchor.turn(openTurn.firstEventId),
    openCallId: openTurn?.openCall ? timelineAnchor.call(openTurn.openCall.callId) : null,
    failureId: failedTurn === undefined ? null : timelineAnchor.turn(failedTurn.firstEventId),
    planId: activity?.awaiting?.kind === 'plan' ? activity.awaiting.id : null,
  }

  // The composer locks Send while the status read says a turn is open; until
  // it answers, while the log shows the last turn live.
  const logTurnLive = model.turns.length > 0 && (model.turns[model.turns.length - 1]?.live ?? false)
  const hasOpenTurn = activity !== null ? turnIsOpen : logTurnLive
  const openTurnLabel =
    activity === null || !turnIsOpen
      ? null
      : activity.inFlightTurn !== null
        ? `${turnRank(activity.inFlightTurn.turnId) === null ? 'The open turn' : `Turn ${turnRank(activity.inFlightTurn.turnId)}`} is open`
        : `${oldestPending !== null && turnRank(oldestPending.id) !== null ? `Turn ${turnRank(oldestPending.id)}` : 'A turn'} is queued`

  return (
    <div className={sessionQuery.isSuccess ? 'app' : 'app no-rail'}>
      <SessionSidebar openChip={chip} />
      <section className="main">
        {sessionQuery.isPending && (
          <div className="session-state" aria-live="polite">
            <p>Loading session…</p>
          </div>
        )}

        {sessionQuery.isError && (
          <div className="session-state" role="alert">
            {sessionQuery.error instanceof ApiError && sessionQuery.error.status === 404 ? (
              <p>This session doesn't exist, or you don't have access to it.</p>
            ) : (
              <p>Couldn't load this session. This is a connection problem, not a missing session.</p>
            )}
            <button
              type="button"
              className="btn"
              onClick={() => void queryClient.invalidateQueries({ queryKey: sessionQueryKeys.detail(sessionId) })}
            >
              Try again
            </button>
          </div>
        )}

        {sessionQuery.isSuccess && (
          <>
            <SessionHeader
              session={sessionQuery.data}
              chip={chip}
              model={model}
              cost={costModel}
              participants={participants}
              outcome={reads.result.state === 'answered' ? reads.result.outcome : null}
              plan={newestPlan === null ? null : { version: newestPlan.version, awaitingApproval: newestPlan.status === 'awaiting_approval' }}
            />
            <StatePanelView sessionId={sessionId} model={panel} targets={targets} actions={actions} stop={stop} onReadAgain={reads.readAgain} />
            {stream.syncState === 'syncing' && (
              <div className="sync-banner" role="status">
                Syncing session history…
              </div>
            )}
            {(stream.connectionStatus === 'reconnecting' || stream.connectionStatus === 'closed') && (
              <div className="sync-banner sync-banner-warn" role="status">
                {stream.connectionStatus === 'reconnecting' ? 'Reconnecting…' : 'Disconnected — reconnecting shortly.'}
              </div>
            )}

            <SessionTimelineBody
              sessionId={sessionId}
              model={model}
              bootPhase={model.latestBootPhase}
              sandboxStatus={sandboxSnapshot?.status ?? null}
              rollout={{ serverReportsSandbox: stream.serverReportsSandbox, sawAgentReady: model.sawAgentReady }}
              sessionStatus={sessionQuery.data.status}
            />
            <Composer
              sessionId={sessionId}
              sessionRuntime={sessionQuery.data.runtime}
              sandboxStatus={sandboxModel.status}
              hasOpenTurn={hasOpenTurn}
              historyLoading={!historyLoaded}
              openTurnLabel={openTurnLabel}
            />
          </>
        )}
      </section>
      {sessionQuery.isSuccess && (
        <SessionRail
          session={sessionQuery.data}
          sandbox={sandboxModel}
          cost={costModel}
          correlationId={correlationId}
          result={reads.result}
          stopControl={turnIsOpen && rights.stop ? <StopSessionControl stop={stop} /> : null}
        />
      )}
    </div>
  )
}

function SessionTimelineBody({
  sessionId,
  model,
  bootPhase,
  sandboxStatus,
  rollout,
  sessionStatus,
}: {
  sessionId: string
  model: ReturnType<typeof buildTimelineModel>
  bootPhase: string | null
  /** The server's sandbox status (the stream's snapshot), never inferred from the event log -- see isStillBooting. */
  sandboxStatus: string | null
  /** Rollout compatibility: whether the control plane reports the sandbox row, and whether the agent's `ready` was seen -- see isStillBooting. */
  rollout: { serverReportsSandbox: boolean; sawAgentReady: boolean }
  sessionStatus: Session['status']
}) {
  const hasContent = model.turns.length > 0 || model.warnings.length > 0 || model.errors.length > 0

  if (!hasContent) {
    if (isStillBooting(sessionStatus, sandboxStatus, rollout)) {
      return (
        <div className="session-state" aria-live="polite">
          <p>{bootPhase ? `Sandbox is booting — ${bootPhase}…` : 'Sandbox is booting…'}</p>
        </div>
      )
    }
    return (
      <div className="session-state">
        <p>No events yet.</p>
      </div>
    )
  }

  return (
    <>
      {model.errors.map((e) => (
        <div key={e.id} className="banner banner-crit">
          <span className="overline crit">
            <span className="smark" aria-hidden="true">
              ✕
            </span>
            error
          </span>{' '}
          {e.message}
        </div>
      ))}
      {model.warnings.map((w) => (
        <div key={w.id} className="banner banner-warn">
          <span className="overline warn">
            <span className="smark" aria-hidden="true">
              !
            </span>
            warning
          </span>{' '}
          {w.message}
        </div>
      ))}
      <Timeline sessionId={sessionId} turns={model.turns} />
    </>
  )
}

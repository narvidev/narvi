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
// activity (sessionStatus.ts's headerChip), every other row from the
// activity the list read carries (sessionRowView); a state panel sits above the
// conversation (statePanel.ts, StatePanel.tsx); the rail follows mockups
// decision 71's order, with Stop session while a turn is open; and the
// composer's status line sits above its field.
//
// Two readings sit under a switch (mockups decisions 69 and 70): the
// Summary, by default (SessionSummary.tsx, summaryModel.ts), and the
// Timeline, one gesture away; the reading and an anchored event are named
// in the route's search parameters (readingState.ts), and the reader's
// choice is remembered in this browser. Whenever keeping the rail would
// leave the centre column under 760 px, measured on the view's grid
// (railPlacement.ts), the rail's content moves under a third entry,
// Details, the sessions list kept; under the 981 px breakpoint the view is
// one column, the list hidden, Details still reachable.
import { useEffect, useMemo, useRef, useState } from 'react'
import { createFileRoute } from '@tanstack/react-router'
import { useQuery, useQueryClient } from '@tanstack/react-query'

import type { Session } from '@narvi/contracts/rest-dtos'

import { requireAuth } from '../../auth/requireAuth'
import { meQueryOptions } from '../../auth/session'
import { getSession, listDecisionInbox, listPlans, listSessionTurns } from '../../api/endpoints'
import { ApiError } from '../../api/http'
import { decisionInboxQueryKeys, planQueryKeys, sessionQueryKeys } from '../../api/queryKeys'
import { browserDocument, landOn } from '../../session/anchorFocus'
import { buildCostRollup } from '../../session/costRollup'
import { Composer } from '../../session/Composer'
import { parseParticipants } from '../../session/participants'
import { parseSandboxSnapshot } from '../../session/sandboxSnapshot'
import { parseSessionCorrelationId } from '../../session/sessionCorrelationId'
import { useRailPlacement } from '../../session/railPlacement'
import { backStep, browserStorage, isAnchor, lineNavigation, rememberReading, shownReading, storedReading, switchStep, validateSessionSearch, type Reading, type SessionSearch } from '../../session/readingState'
import { buildSandboxRailModel } from '../../session/sandboxRail'
import { SessionHeader } from '../../session/SessionHeader'
import { SessionRail } from '../../session/SessionRail'
import { deriveSessionRights, reviewSessionKnowledge, whoMayLine } from '../../session/sessionRights'
import { SessionSidebar } from '../../session/SessionSidebar'
import { headerChip, isStillBooting } from '../../session/sessionStatus'
import { derivePanel, HISTORY_NOT_READ_IN_FULL, historyNotReadLine, lastProgressEvent, timelineAnchor, type LogOpenTurn } from '../../session/statePanelModel'
import { StatePanelView, StopSessionControl } from '../../session/StatePanel'
import { ReadingSwitch, SessionSummary } from '../../session/SessionSummary'
import { buildSummary, mayBeOfferedReview, replyFromLog, reviewAsksForAPerson, stepCosts } from '../../session/summaryModel'
import { Timeline, type TimelineResume } from '../../session/Timeline'
import { buildTimelineModel, type TimelineModel } from '../../session/timelineModel'
import { usePanelActions, useStopSession } from '../../session/useSessionActions'
import { useCachedStatusRead, useQuietTurn, useSessionReads } from '../../session/useSessionReads'
import { useSessionStream } from '../../session/useSessionStream'
import '../../styles/session.css'

export const Route = createFileRoute('/session/$sessionId')({
  beforeLoad: requireAuth,
  // The reading and an anchored event (readingState.ts): a link opens the Timeline on its event; anything else is dropped.
  validateSearch: (search: Record<string, unknown>): SessionSearch => validateSessionSearch(search),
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

/** nowOnThisClock is this browser's clock, read when the view first sees a turn open. */
function nowOnThisClock(): number {
  return Date.now()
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

/**
 * SessionWorkspace lays out the view: the sessions list stays mounted as the
 * view moves from one session to the next (its filter and its scroll kept),
 * and the session's own part is mounted afresh for each, keyed by its id,
 * so an open confirmation, a stop's answer, an action in flight and the
 * composer's draft never show on the next session. The list's open row
 * shows the header's chip, over the session's status read in the cache.
 */
function SessionWorkspace() {
  const { sessionId } = Route.useParams()
  const loaded = useQuery({ queryKey: sessionQueryKeys.detail(sessionId), queryFn: ({ signal }) => getSession(sessionId, signal), enabled: false }).isSuccess
  const openRead = useCachedStatusRead(sessionId)
  // Where the rail goes, measured on this grid and its list as drawn, again
  // whenever either changes size: the rail stays beside the centre column
  // until keeping it would leave that column under 760 px. A grid not laid
  // out yet moves nothing.
  const { ref: grid, underDetails: railUnderDetails } = useRailPlacement()
  return (
    <div ref={grid} className={loaded && !railUnderDetails ? 'app' : 'app no-rail'}>
      <SessionSidebar openRead={openRead} />
      <SessionWorkspaceOf key={sessionId} sessionId={sessionId} railUnderDetails={railUnderDetails} />
    </div>
  )
}

function SessionWorkspaceOf({ sessionId, railUnderDetails }: { sessionId: string; railUnderDetails: boolean }) {
  const search = Route.useSearch()
  const navigate = Route.useNavigate()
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
  // The history's read stopped short of its end on an open socket (the
  // stream's 'failed'), before it was ever read to its end: the panel, the
  // Summary and the composer say so rather than that it is loading, and
  // conclude nothing from the log; Read again, the next live event, or a
  // reconnect reads on.
  const historyFailed = !historyLoaded && stream.syncState === 'failed'
  // Whether the log is read to its end: what it says of a turn running (the
  // open turn, its calls, the last event, a failure to open, the lock it
  // puts on Send, the Timeline's streaming card) counts only then. A cut log
  // can stop mid-turn: read before its end, or after a later pass stopped
  // short, it names no turn running, the status read deciding alone.
  const logWhole = historyLoaded && stream.syncState !== 'failed'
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

  const openTurn = logWhole ? logOpenTurn(model) : null
  // The latest event that says the work moved: a heartbeat says the sandbox
  // lives, not that the turn progressed (a default, docs/DECISIONS.md).
  const lastEvent = useMemo(() => lastProgressEvent(stream.events), [stream.events])
  const turnIsOpen = activity !== null && (activity.inFlightTurn !== null || activity.pendingTurns > 0)
  // Quiet since the later of the log's last event and the open turn's start:
  // an event before the turn opened says nothing about it.
  // The open turn's start: its dispatch, else its row's creation, else, while
  // no read says yet when it began (a turn just sent), the moment this view
  // first saw it open; the quiet is never counted from before it.
  const openKey = turnIsOpen ? `${activity?.inFlightTurn?.turnId ?? 'queued'}:${activity?.pendingTurns ?? 0}` : null
  const [openSeen, setOpenSeen] = useState<{ key: string; at: number } | null>(null)
  if (openKey !== null && openSeen?.key !== openKey) setOpenSeen({ key: openKey, at: reads.clockOffsetMs + nowOnThisClock() })
  const openStart = latest(activity?.inFlightTurn?.dispatchedAt, oldestPending?.createdAt) ?? (openSeen !== null && openSeen.key === openKey ? openSeen.at : null)
  const quietSinceMs = openStart === null ? null : Math.max(openStart, latest(lastEvent?.at) ?? openStart)
  const quiet = useQuietTurn(turnIsOpen, quietSinceMs, reads.clockOffsetMs)

  const stop = useStopSession(sessionId)
  const actions = usePanelActions(sessionId)
  const panel = derivePanel({
    historyLoaded,
    historyFailed,
    eventCount: stream.events.length,
    status: reads.status,
    result: reads.result,
    reader,
    creatorName: creator?.displayName ?? null,
    rights,
    review,
    turnRank,
    oldestPending,
    log: logWhole ? { openTurn, lastEvent, bootPhases: sandboxModel.bootPhases } : null,
    plan: awaitingPlan === null ? null : { version: awaitingPlan.version },
    build: { modelId: sessionQuery.data?.buildModelId ?? null, effort: sessionQuery.data?.buildEffort ?? null },
    quiet: { stale: quiet.stale, sinceMs: quietSinceMs },
    nowMs: quiet.nowMs,
  })
  const failedTurn = logWhole ? [...model.turns].reverse().find((t) => t.outcome !== null && t.outcome.outcome !== 'completed') : undefined
  const targets = {
    liveTurnId: openTurn === null ? null : timelineAnchor.turn(openTurn.firstEventId),
    openCallId: openTurn?.openCall ? timelineAnchor.call(openTurn.openCall.callId) : null,
    failureId: failedTurn === undefined ? null : timelineAnchor.turn(failedTurn.firstEventId),
    planId: activity?.awaiting?.kind === 'plan' ? activity.awaiting.id : null,
  }

  // The composer locks Send while the status read says a turn is open; until
  // it answers, while the log shows the last turn live.
  // Send locks while the status read or the log shows a turn open, and from
  // an action's send until a read after it answers: never less locked than
  // the log alone would leave it, once the log is read to its end; a cut log
  // locks nothing, Send then following the status read.
  const logTurnLive = logWhole && model.turns.length > 0 && (model.turns[model.turns.length - 1]?.live ?? false)
  // A read after an action still awaited, unless that read has failed: the
  // panel then says so and offers Read again, and Send follows the log.
  const readingAfterAction = reads.awaitingAction && reads.status.state !== 'failed'
  const hasOpenTurn = logTurnLive || turnIsOpen || readingAfterAction
  const creatorName = creator?.displayName ?? null
  // The failed turn's card offers Resume as the panel does: to a reader the
  // rule of POST /turns allows, and only while no turn is open, the server
  // refusing a second open turn.
  const resume: TimelineResume = !rights.prompt
    ? { allowed: false, who: whoMayLine('resume', reader, creatorName, rights, false) }
    : hasOpenTurn
      ? { allowed: false, who: 'Resume is offered once no turn is open.' }
      : { allowed: true, who: null }
  // What the composer's status line says locks Send: the open turn the
  // status read names, a read after an action still awaited, or the turn the
  // log shows running; never a turn open the status read has not said.
  const turnLabel =
    activity === null || !turnIsOpen
      ? null
      : activity.inFlightTurn !== null
        ? `${turnRank(activity.inFlightTurn.turnId) === null ? 'The open turn' : `Turn ${turnRank(activity.inFlightTurn.turnId)}`} is open`
        : `${oldestPending !== null && turnRank(oldestPending.id) !== null ? `Turn ${turnRank(oldestPending.id)}` : 'A turn'} is queued`
  // The readings (readingState.ts): the one the URL names, else the one
  // this browser remembers, the Summary by default; Details only while the
  // rail's content is under it. A move between readings never resets the
  // page's scroll (resetScroll: false): the reading lands on its anchored
  // element itself, and the router's reset to the top would undo it.
  const [remembered, setRemembered] = useState(() => storedReading(browserStorage()))
  const reading = shownReading(search, remembered, railUnderDetails)
  // The anchored event: only a well-formed anchor, whatever the URL carries.
  const anchored = reading === 'timeline' && isAnchor(search.event) ? search.event : null
  // A Summary line opens the Timeline on its event: the Summary's entry is
  // first rewritten to name the line, so the browser's back button, as Back
  // to the summary, returns to it with the focus on it.
  const fromLine = useRef<string | null>(null)
  // The switch names the reading in place of the current entry; choosing
  // the Summary from an anchored Timeline is Back to the summary (switchStep).
  const goBack = (step: ReturnType<typeof backStep>): void => {
    fromLine.current = null
    if (step.kind === 'history_back') window.history.back()
    else void navigate({ search: step.search, replace: true, resetScroll: false })
  }
  const choose = (next: Reading): void => {
    if (next !== 'details') {
      rememberReading(browserStorage(), next)
      setRemembered(next)
    }
    goBack(switchStep(next, anchored, fromLine.current))
  }
  const openEvent = (anchor: string): void => {
    fromLine.current = anchor
    const step = lineNavigation(anchor)
    void navigate({ search: step.replace, replace: true, resetScroll: false }).then(() => navigate({ search: step.push, resetScroll: false }))
  }
  // The panel's Jump to live, Open call, Open turn and Open failure open the Timeline on their element.
  const openInTimeline = (anchor: string): void => {
    if (reading === 'timeline' && search.event === anchor) {
      landOn(browserDocument(), anchor)
      return
    }
    fromLine.current = null
    void navigate({ search: { reading: 'timeline', event: anchor }, resetScroll: false })
  }
  const backToSummary = anchored === null ? null : (): void => goBack(backStep(anchored, fromLine.current))
  // A reading lands on its anchored event, or gives the focus back to a
  // line, once the view above it has its first answered state: the history
  // read to its end, or its read stopped short of it (the reading then
  // lands on what was read, the banner saying the rest could not be), the
  // status and the result reads past pending. The state panel then has the
  // height of a known state, and the end of the loading no longer moves the
  // reader. Latched for this session's view: a read made again later lands
  // nothing anew.
  const [settled, setSettled] = useState(false)
  if (!settled && (historyLoaded || historyFailed) && reads.status.state !== 'pending' && reads.result.state !== 'pending') setSettled(true)

  // Whether a pull request offered for review is in the reader's queue is
  // the decision inbox's to say: read only when one is offered, to a role
  // the review is offered to (mayBeOfferedReview, the review item's rule).
  const outcomeNow = reads.result.state === 'answered' ? reads.result.outcome : null
  const offersReview =
    outcomeNow !== null &&
    reader !== null &&
    mayBeOfferedReview(reader.role) &&
    [...outcomeNow.pullRequests.map((pr) => pr.review), ...(outcomeNow.reviewedPullRequest === null ? [] : [outcomeNow.reviewedPullRequest.review])].some(reviewAsksForAPerson)
  const inboxQuery = useQuery({ queryKey: decisionInboxQueryKeys.list(), queryFn: ({ signal }) => listDecisionInbox(signal), enabled: offersReview })
  const costs = useMemo(() => stepCosts(stream.events), [stream.events])
  const newestTurn = model.turns[model.turns.length - 1]
  const summary = buildSummary({
    historyLoaded,
    historyFailed,
    model,
    turnsRead,
    status: reads.status,
    result: reads.result,
    reader,
    readerRead: meQuery.data !== undefined ? 'answered' : meQuery.isError ? 'failed' : 'pending',
    panel,
    rights,
    inbox: inboxQuery.isError ? undefined : inboxQuery.data,
    headerChip: chip,
    sessionUsd: costs.sessionUsd,
    unpricedSteps: costs.unpricedSteps,
    openTurnUsd: newestTurn?.live ? costs.turnUsd(newestTurn, undefined) : null,
    turnUsd: costs.turnUsd,
    replyOf: (turn, next) => replyFromLog(stream.events, turn, next),
  })

  const lockLine =
    turnLabel !== null
      ? `${turnLabel}: Send unlocks when it ends`
      : readingAfterAction
        ? "Reading the session's state: Send unlocks once it is read"
        : logTurnLive
          ? 'The log shows a turn running: Send unlocks when it ends'
          : null

  // Read again: the history's, when the panel says its read stopped short
  // (history_failed); the status and the result reads' otherwise.
  const readAgain = panel.key === 'history_failed' ? stream.readAgain : reads.readAgain

  // The rail: beside the centre column, or its content under Details (railPlacement.ts).
  // Its cost, as the header's, says what the Summary's does while the history
  // is not read to its end, never a figure summed from a partial log.
  const rail = (placement: 'beside' | 'details') =>
    sessionQuery.isSuccess ? (
      <SessionRail
        session={sessionQuery.data}
        sandbox={sandboxModel}
        cost={costModel}
        costUnread={historyLoaded ? null : historyNotReadLine(historyFailed)}
        correlationId={correlationId}
        result={reads.result}
        stopControl={turnIsOpen && rights.stop ? <StopSessionControl stop={stop} /> : null}
        placement={placement}
      />
    ) : null

  return (
    <>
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
              cost={historyLoaded ? costModel : null}
              participants={participants}
              outcome={reads.result.state === 'answered' ? reads.result.outcome : null}
              plan={newestPlan === null ? null : { version: newestPlan.version, awaitingApproval: newestPlan.status === 'awaiting_approval' }}
              // A read again that failed leaves an older answer, which may miss the last turn: it is not read.
              turns={turnsQuery.isError ? { state: 'failed' } : turnsRead === undefined ? { state: 'pending' } : { state: 'answered', ...turnsRead }}
              isAdmin={reader?.role === 'admin'}
            />
            <StatePanelView sessionId={sessionId} model={panel} targets={targets} actions={actions} stop={stop} onReadAgain={readAgain} onOpen={openInTimeline} />
            {/* The sync and connection banners overlay the top of the reading
                (session.css's .sync-overlay): they take no height, so their
                coming and going never moves a reader on an anchored event.
                The history's read stopped short lasts until it is read
                again: its banner takes its place in the flow, under the
                switch, so it covers none of the reading, with Read again
                unless the panel offers it. */}
            <div className="svswitch-wrap">
              <div className="sync-overlay">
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
              </div>
              <ReadingSwitch reading={reading} detailsOffered={railUnderDetails} onChoose={choose} onBack={backToSummary} />
              {stream.syncState === 'failed' && (
                <div className="sync-banner sync-banner-held">
                  <span role="status">{HISTORY_NOT_READ_IN_FULL}</span>
                  {panel.key !== 'history_failed' && (
                    <button type="button" className="btn" onClick={stream.readAgain}>
                      Read again
                    </button>
                  )}
                </div>
              )}
            </div>
            {reading === 'details' ? (
              rail('details')
            ) : reading === 'timeline' ? (
              <SessionTimelineBody
                sessionId={sessionId}
                model={model}
                bootPhase={model.latestBootPhase}
                sandboxStatus={sandboxSnapshot?.status ?? null}
                rollout={{ serverReportsSandbox: stream.serverReportsSandbox, sawAgentReady: model.sawAgentReady }}
                sessionStatus={sessionQuery.data.status}
                resume={resume}
                anchor={settled ? anchored : null}
                logWhole={logWhole}
              />
            ) : (
              <SessionSummary
                model={summary}
                run={{ sessionId, targets, actions, stop, onReadAgain: readAgain, onOpen: openInTimeline }}
                focusAnchor={search.event ?? null}
                landReady={settled}
                historyLoaded={historyLoaded}
                historyFailed={historyFailed}
                notices={model.errors}
                onOpenEvent={openEvent}
                onOpenTimeline={() => void navigate({ search: { reading: 'timeline' }, resetScroll: false })}
              />
            )}
            <Composer
              sessionId={sessionId}
              sessionRuntime={sessionQuery.data.runtime}
              sandboxStatus={sandboxModel.status}
              hasOpenTurn={hasOpenTurn}
              mayPrompt={rights.prompt}
              mayNotWrite={rights.prompt ? null : whoMayLine('write', reader, creatorName, rights, false)}
              historyLoading={!historyLoaded && !historyFailed}
              historyFailed={historyFailed}
              lockLine={lockLine}
            />
          </>
        )}
      </section>
      {sessionQuery.isSuccess && !railUnderDetails && rail('beside')}
    </>
  )
}

function SessionTimelineBody({
  sessionId,
  model,
  bootPhase,
  sandboxStatus,
  rollout,
  sessionStatus,
  resume,
  anchor,
  logWhole,
}: {
  sessionId: string
  model: ReturnType<typeof buildTimelineModel>
  bootPhase: string | null
  /** The server's sandbox status (the stream's snapshot), never inferred from the event log -- see isStillBooting. */
  sandboxStatus: string | null
  /** Rollout compatibility: whether the control plane reports the sandbox row, and whether the agent's `ready` was seen -- see isStillBooting. */
  rollout: { serverReportsSandbox: boolean; sawAgentReady: boolean }
  sessionStatus: Session['status']
  /** Whether the failed turn's card offers Resume, as the panel's does (§13.3). */
  resume: TimelineResume
  /** The element the route's search parameters anchor, which gets the focus once drawn. */
  anchor: string | null
  /** False while the history is not read to its end: no turn is drawn streaming. */
  logWhole: boolean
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
      <Timeline sessionId={sessionId} turns={model.turns} resume={resume} anchor={anchor} logWhole={logWhole} />
    </>
  )
}

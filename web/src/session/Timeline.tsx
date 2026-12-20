// Timeline.tsx -- decision 4 ("A timeline of typed events") + decision 3
// ("Every failure is actionable"): renders a TimelineModel
// (timelineModel.ts) as the mockup's own turn/step card sequence,
// including §7.1's sub-task lane nesting and the failure card + Resume.
//
// # This Step's own defining risk, concretely, in this file
//
// Every string rendered below that originates from an event payload --
// toolName, a tool's freeform input/output, an execution_complete's own
// reason, a warning/error message -- is rendered as plain React text
// content (JSX text/attribute interpolation, which escapes by
// construction) or through safeJsonPreview (textSafety.ts, which caps
// length before the DOM ever sees it). Nothing in this file ever calls
// dangerouslySetInnerHTML, and no event-sourced string is ever built into
// a URL (artifact links live in the rail -- this file renders no
// href from event content at all).
import { useState } from 'react'

import { browserDocument, useLandOnce, type FocusDocument } from './anchorFocus'
import { formatUsd } from './money'

import { RESUME_EXPLANATION } from './resume'
import { safeJsonPreview } from './textSafety'
import { MAX_RENDERED_TURNS, type StepNode, type SubTaskNode, type ToolCallNode, type TurnNode } from './timelineModel'
import { useResume } from './useSessionActions'
import { useSessionTurns } from './useSessionTurns'
import { LocalTime } from './Timestamp'

// Resume's prompt and what Resume does live in resume.ts, re-exported here
// for the views that import them from the timeline.
export { RESUME_EXPLANATION, RESUME_PROMPT } from './resume'

// MAX_RENDERED_TURNS -- the "very long timeline must stay readable and
// must not hang the tab" requirement: rather than rendering every turn a
// long-lived session ever ran, only the most recent MAX_RENDERED_TURNS
// are mounted, with an honest count of what's hidden above them. A full
// virtualized scroller is a reasonable future enhancement; this fixed cap
// is the simplest thing that keeps a pathologically long history from
// ever reaching the DOM at all. The Summary shows the same turns and says
// how many it does not (summaryModel.ts); the value lives beside the model
// both read (timelineModel.ts).
export { MAX_RENDERED_TURNS } from './timelineModel'

function formatDuration(startIso: string, endIso: string): string {
  const ms = new Date(endIso).getTime() - new Date(startIso).getTime()
  if (!Number.isFinite(ms) || ms < 0) return ''
  if (ms < 1000) return `${ms}ms`
  return `${(ms / 1000).toFixed(1)}s`
}

// A tool call's state comes from its own result and its turn, never from its
// position: parallel calls of one message run side by side, so any call of a
// live turn without a result is running, not only the last one drawn. A call
// of an ended turn without a result never got one -- its turn was cancelled,
// timed out or lost its sandbox, and a result the agent sends after that is
// not stored (technical plan §6.1) -- so it reads "no result", never ✓.
// While the history is not read to its end, the last turn the log shows open
// may have ended past the cut: its call without a result says neither
// running nor no result, only the mark of a call with no state.
type ToolCallState = 'running' | 'done' | 'err' | 'none' | 'unread'

/** How a turn stands as the log shows it: open, ended, or open in a log not read to its end, which says neither. */
type TurnState = 'live' | 'ended' | 'unread'

const TOOL_CALL_GLYPH: Record<ToolCallState, { className: string; glyph: string }> = {
  running: { className: 'live', glyph: '●' },
  done: { className: 'done', glyph: '✓' },
  err: { className: 'err', glyph: '✕' },
  none: { className: 'none', glyph: '–' },
  unread: { className: 'none', glyph: '–' },
}

function toolCallState(tc: ToolCallNode, turnState: TurnState): ToolCallState {
  if (tc.result === null) return turnState === 'live' ? 'running' : turnState === 'ended' ? 'none' : 'unread'
  return tc.result.isError ? 'err' : 'done'
}

function ToolCallRow({ tc, turnState }: { tc: ToolCallNode; turnState: TurnState }) {
  const [open, setOpen] = useState(false)
  const state = toolCallState(tc, turnState)
  const { className, glyph } = TOOL_CALL_GLYPH[state]
  return (
    // The id is where the state panel's Open call goes (StatePanel.tsx).
    <div className="tool-block" id={tc.callId ? `call-${tc.callId}` : undefined} tabIndex={-1}>
      <button type="button" className="tool tool-toggle" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
        <span className={`st ${className}`}>{glyph}</span>
        {tc.toolName}
        <span className="dur">
          {state === 'running' ? 'running…' : state === 'none' ? 'no result' : tc.result ? formatDuration(tc.startedAt, tc.result.finishedAt) : ''}
        </span>
      </button>
      {open && (
        <pre className="evt-json">
          {safeJsonPreview(tc.input)}
          {tc.result ? `\n\n→ ${safeJsonPreview(tc.result.output)}` : ''}
        </pre>
      )}
      {tc.subTasks.length > 0 && <SubTaskLanes subTasks={tc.subTasks} />}
    </div>
  )
}

function SubTaskLanes({ subTasks }: { subTasks: SubTaskNode[] }) {
  const running = subTasks.filter((s) => s.status === 'running').length
  return (
    <div className="sublanes">
      {subTasks.length > 1 && (
        <div className="sublane-summary">
          {running > 0 ? `${running} running` : `${subTasks.length} sub-tasks`}
        </div>
      )}
      {subTasks.map((s) => (
        <div key={s.subTaskId} className={`sublane sublane-${s.status}`}>
          <span className="st">{s.status === 'running' ? '●' : s.status === 'completed' ? '✓' : s.status === 'failed' ? '✕' : '⦸'}</span>
          {s.label}
          {s.subAgentType ? <span className="sublane-agent"> · {s.subAgentType}</span> : null}
        </div>
      ))}
    </div>
  )
}

function ToolCallList({ toolCalls, turnState }: { toolCalls: ToolCallNode[]; turnState: TurnState }) {
  const [expanded, setExpanded] = useState(false)
  const HEAD = 2
  const TAIL = 1
  if (toolCalls.length <= HEAD + TAIL || expanded) {
    return (
      <>
        {toolCalls.map((tc) => (
          <ToolCallRow key={tc.callId || tc.messageId} tc={tc} turnState={turnState} />
        ))}
      </>
    )
  }
  const head = toolCalls.slice(0, HEAD)
  const tail = toolCalls.slice(toolCalls.length - TAIL)
  const hidden = toolCalls.length - HEAD - TAIL
  return (
    <>
      {head.map((tc) => (
        <ToolCallRow key={tc.callId || tc.messageId} tc={tc} turnState={turnState} />
      ))}
      <button type="button" className="fold" onClick={() => setExpanded(true)}>
        ▸ {hidden} more tool call{hidden === 1 ? '' : 's'}
      </button>
      {tail.map((tc) => (
        <ToolCallRow key={tc.callId || tc.messageId} tc={tc} turnState={turnState} />
      ))}
    </>
  )
}

// live marks the card the turn is streaming into (its last step); turnState
// is whether its turn is still running at all, which every tool call of
// every step of the turn reads its state from.
function StepCard({ step, live, turnState }: { step: StepNode; live: boolean; turnState: TurnState }) {
  const tokenText = step.tokens.map((t) => t.text).join('\n\n')
  return (
    // The id is where the Summary's line for this step opens the Timeline (summaryModel.ts's anchorOf).
    <div className={`card${live ? ' stream' : ''}`} id={`step-${step.firstEventId}`} tabIndex={-1}>
      <div className="who">
        <span className="avatar b">A</span>
        <b>Agent</b>
        {step.startedAt && <time>
            <LocalTime value={step.startedAt} />
          </time>}
      </div>
      <div className="steps">
        <ToolCallList toolCalls={step.toolCalls} turnState={turnState} />
        {step.cost && (
          <div className="step-sum">
            {step.toolCalls.length} call{step.toolCalls.length === 1 ? '' : 's'} · {`${step.cost.inputTokens + step.cost.outputTokens}\u00a0tokens`}
            {step.cost.usd !== null ? ` · ${formatUsd(step.cost.usd)}` : ''}
          </div>
        )}
      </div>
      {tokenText && (
        <p>
          {tokenText}
          {live && <span className="caret" aria-hidden="true" />}
        </p>
      )}
    </div>
  )
}

const OUTCOME_HEADLINE: Record<string, string> = {
  heartbeat_silence: 'Sandbox lost mid-turn',
  timeout: 'This turn ran out of time',
  never_started: 'This turn never started',
}

// TurnRuntimeLine is a turn's one quiet line -- "pi 1.8.0 · P/m · high"
// (turnRuntime.ts) -- shown on every turn the read holds, nothing for a
// turn it does not hold or one never dispatched.
function TurnRuntimeLine({ line }: { line: string | null }) {
  if (line === null) return null
  return <div className="turn-runtime">{line}</div>
}

/** FailureCardView is the failed or stopped turn's card (decision 3): its reason, what Resume does, and Resume to a reader the view offers it, the rule of POST /api/sessions/{sessionID}/turns, or who may resume to any other; a refusal shows the server's text. */
export function FailureCardView({
  outcome,
  resume,
  pending,
  refusal,
  onResume,
}: {
  outcome: NonNullable<TurnNode['outcome']>
  resume: TimelineResume
  pending: boolean
  refusal: string | null
  onResume: () => void
}) {
  const headline = (outcome.reason && OUTCOME_HEADLINE[outcome.reason]) || 'This turn did not complete'
  // A cancelled turn was stopped, not failed: the neutral mark, a square, as
  // the charts and a cancelled session's chip draw it (mockups decision 65).
  const stopped = outcome.outcome === 'cancelled'
  return (
    <div className={stopped ? 'card failcard stopped' : 'card failcard'}>
      <div className="fh">
        <span className={stopped ? 'overline neutral' : 'overline crit'}>
          <span className="smark" aria-hidden="true">
            {stopped ? '■' : '✕'}
          </span>
          turn {outcome.outcome}
        </span>
        <b>{headline}</b>
      </div>
      <p>{RESUME_EXPLANATION}</p>
      {!resume.allowed && resume.who !== null && <p className="fc-who">{resume.who}</p>}
      <div className="btnrow">
        {resume.allowed && (
          <button type="button" className="btn primary" disabled={pending} onClick={onResume}>
            {pending ? 'Resuming…' : 'Resume turn'}
          </button>
        )}
        <span className="reason">reason: {outcome.reason ?? 'not provided'}</span>
      </div>
      {refusal !== null && (
        <p className="sp-refusal" role="alert">
          {refusal}
        </p>
      )}
    </div>
  )
}

function FailureCard({ sessionId, turn, resume }: { sessionId: string; turn: TurnNode; resume: TimelineResume }) {
  // The panel's own Resume: marked, read back, its refusal in the server's words.
  const action = useResume(sessionId)
  const outcome = turn.outcome
  if (!outcome || outcome.outcome === 'completed') return null
  return <FailureCardView outcome={outcome} resume={resume} pending={action.pending} refusal={action.refusal} onResume={action.resume} />
}

/** Whether the view offers the reader Resume (sessionRights.ts's prompt), and the line saying who may resume when it does not. */
export interface TimelineResume {
  allowed: boolean
  who: string | null
}

/**
 * Timeline draws the newest MAX_RENDERED_TURNS turns. `anchor`, the event the
 * route's search parameters name, gets the focus once it is drawn, and once
 * only (anchorFocus.ts): a live event arriving after moves nothing. While the
 * log is not read to its end (`logWhole` false), no turn is drawn streaming:
 * a cut log can stop mid-turn, and the view's banner says the history is
 * not read in full.
 */
export function Timeline({
  sessionId,
  turns,
  resume,
  anchor = null,
  logWhole = true,
  focusDocument = browserDocument,
}: {
  sessionId: string
  turns: TurnNode[]
  resume: TimelineResume
  anchor?: string | null
  /** False while the history is not read to its end. */
  logWhole?: boolean
  /** The document the anchor is looked up in: the browser's. */
  focusDocument?: () => FocusDocument | undefined
}) {
  useLandOnce(anchor, focusDocument)
  const runtimeLine = useSessionTurns(sessionId, turns)
  const shown = turns.slice(-MAX_RENDERED_TURNS)
  const hiddenCount = turns.length - shown.length
  return (
    <div className="timeline">
      {hiddenCount > 0 && <div className="resumed-note">{hiddenCount} earlier turns not shown in this view</div>}
      {shown.map((turn) => {
        const turnState: TurnState = !turn.live ? 'ended' : logWhole ? 'live' : 'unread'
        return (
          // The id is where the state panel's Jump to live, Open turn and Open failure go (StatePanel.tsx).
          <div key={turn.firstEventId} className="turn-block" id={`turn-${turn.firstEventId}`} tabIndex={-1}>
            <TurnRuntimeLine line={runtimeLine(turn)} />
            {turn.steps.map((step, i) => (
              <StepCard key={step.stepId} step={step} live={turnState === 'live' && i === turn.steps.length - 1} turnState={turnState} />
            ))}
            {/* Sub-tasks that found no spawning tool call: lanes of the turn itself, never dropped (timelineModel.ts). */}
            {turn.subTasks.length > 0 && <SubTaskLanes subTasks={turn.subTasks} />}
            <FailureCard sessionId={sessionId} turn={turn} resume={resume} />
          </div>
        )
      })}
    </div>
  )
}

// SessionSummary.tsx -- the Session view's Summary reading and the reading
// switch above it (§12.2 item 1; mockups decisions 69 and 70). The words
// are summaryModel.ts's model; this file renders them. Each line's link
// opens the Timeline on its event (onOpenEvent), and a line asked in the
// route's search parameters gets the focus back when the Summary is drawn
// (Back to the summary, the browser's back button). For you's actions are
// the state panel's own (PanelActionButton), sent and read back as the
// panel sends them. Every string from an event or a route is rendered as
// React text; the one URL drawn from a route is checked (isSafeHref).
import { useState } from 'react'
import { Link } from '@tanstack/react-router'

import { browserDocument, useLandOnce, type FocusDocument } from './anchorFocus'
import { formatUsd } from './money'
import type { Reading } from './readingState'
import { PanelActionButton, type PanelTargets } from './StatePanel'
import { HISTORY_NOT_READ_IN_FULL, type Seg } from './statePanelModel'
import { firstSentence, hoursMinutes, summaryLineId, type ForYouItem, type SummaryModel, type SummaryRow, type SummaryStep, type SummaryTurn } from './summaryModel'
import type { TimelineNotice } from './timelineModel'
import { isSafeHref } from './urlSafety'
import type { PanelActionsState, StopSessionState } from './useSessionActions'

function Segs({ segs }: { segs: readonly Seg[] }) {
  return (
    <>
      {segs.map((s, i) =>
        typeof s === 'string' ? (
          s
        ) : (
          <span key={i} className="nw">
            {s.nw}
          </span>
        ),
      )}
    </>
  )
}

const READING_LABEL: Record<Reading, string> = { summary: 'Summary', timeline: 'Timeline', details: 'Details' }

/**
 * ReadingSwitch is the switch above the reading: Summary and Timeline, and
 * Details while the rail's content is under it; with Back to the summary
 * beside it while the Timeline shows an anchored event.
 */
export function ReadingSwitch({ reading, detailsOffered, onChoose, onBack }: { reading: Reading; detailsOffered: boolean; onChoose: (reading: Reading) => void; onBack: (() => void) | null }) {
  const readings: Reading[] = detailsOffered ? ['summary', 'timeline', 'details'] : ['summary', 'timeline']
  return (
    <div className="svswitch">
      <span className="themeseg" role="group" aria-label="Reading">
        {readings.map((r) => (
          <button key={r} type="button" aria-pressed={reading === r} onClick={() => onChoose(r)}>
            {READING_LABEL[r]}
          </button>
        ))}
      </span>
      {onBack !== null && (
        <button type="button" className="fold back" onClick={onBack}>
          ← Back to the summary
        </button>
      )}
    </div>
  )
}

/** The panel's props For you's actions run with: the same handlers, the same read-back. */
export interface ForYouActions {
  sessionId: string
  targets: PanelTargets
  actions: PanelActionsState
  stop: StopSessionState
  onReadAgain: () => void
  onOpen: (elementId: string) => void
}

function ReviewItem({ item, sessionId }: { item: Extract<ForYouItem, { kind: 'review' }>; sessionId: string }) {
  const name = `PR #${item.number}`
  const href = item.href !== null && isSafeHref(item.href) ? item.href : null
  return (
    <div className="fy">
      <span>
        Review{' '}
        {href !== null ? (
          <a href={href} target="_blank" rel="noreferrer noopener">
            {name}
          </a>
        ) : (
          <span className="nw">{name}</span>
        )}
        : its code review asks for a person
      </span>
      <span className="chip warn">
        <span className="dot" />
        {item.risk}
      </span>
      {href !== null ? (
        <a className="btn" href={href} target="_blank" rel="noreferrer noopener">
          Open {name}
        </a>
      ) : (
        <Link to="/session/$sessionId/review" params={{ sessionId }} className="btn">
          Open the review
        </Link>
      )}
      <span className="why">
        offered to every member, maintainer and admin while its verdict is current
        {item.inQueue ? ' · in your queue: your decision inbox lists it' : ''}
      </span>
    </div>
  )
}

/** "A, B and C", the first capitalized. */
function listed(names: readonly string[]): string {
  const text = names.length <= 1 ? (names[0] ?? '') : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`
  return text.charAt(0).toUpperCase() + text.slice(1)
}

/**
 * ForYou says what waits on the reader: reading while the status, the
 * result or the reader is not read yet; what could not be read when a read
 * failed, beside what it can still show; and that nothing waits only when
 * all three answered.
 */
function ForYou({ model, run }: { model: SummaryModel['forYou']; run: ForYouActions }) {
  if (model.state === 'reading') return <p className="sline muted">Reading where the session stands…</p>
  const unread =
    model.unread.length === 0 ? null : (
      <p className="sline muted">
        {listed(model.unread)} could not be read: {model.items.length === 0 ? 'nothing here says what waits on you' : 'what else waits on you is not known'}.
      </p>
    )
  if (model.items.length === 0) return unread ?? <p className="sline muted">Nothing waits on you.</p>
  const writes = model.items.some((i) => i.kind === 'act' && i.actions.some((a) => a.kind === 'approve' || a.kind === 'resume'))
  return (
    <>
      {model.items.map((item) =>
        item.kind === 'review' ? (
          <ReviewItem key={item.key} item={item} sessionId={run.sessionId} />
        ) : (
          <div key={item.key} className="fy">
            <span>
              <Segs segs={item.text} />
            </span>
            {/* Secondary here: the panel above carries the act's one filled action (mockups decision 65, one filled button per area). */}
            {item.actions.map((a) => (
              <PanelActionButton key={a.kind} action={{ ...a, filled: false }} sessionId={run.sessionId} targets={run.targets} actions={run.actions} stop={run.stop} onReadAgain={run.onReadAgain} onOpen={run.onOpen} />
            ))}
          </div>
        ),
      )}
      {writes && run.actions.refusal !== null && (
        <p className="sp-refusal" role="alert">
          {run.actions.refusal}
        </p>
      )}
      {unread}
    </>
  )
}

const STEP_MARK: Record<SummaryStep['state'], { label: string; glyph: string | null }> = {
  done: { label: 'done', glyph: '✓' },
  live: { label: 'live', glyph: null },
  fail: { label: 'failed', glyph: '✕' },
}

function StepLine({ step, onOpenEvent }: { step: SummaryStep; onOpenEvent: (anchor: string) => void }) {
  const mark = STEP_MARK[step.state]
  const calls = step.calls === 0 ? 'Open →' : `${step.calls} call${step.calls === 1 ? '' : 's'}${step.state === 'live' ? ' so far' : ''} →`
  return (
    <li>
      <span className={`st ${step.state}`} aria-label={mark.label}>
        {mark.glyph === null ? <i className="sdot" /> : mark.glyph}
      </span>
      <span className={step.text === null ? 'sx muted' : 'sx'}>{step.text ?? 'No message in this step'}</span>
      <button type="button" className="fold" id={summaryLineId(step.anchor)} onClick={() => onOpenEvent(step.anchor)}>
        {calls}
      </button>
    </li>
  )
}

function FoldRow({ steps, startOpen, onOpenEvent }: { steps: SummaryStep[]; startOpen: boolean; onOpenEvent: (anchor: string) => void }) {
  const [open, setOpen] = useState(startOpen)
  return (
    <>
      <li className="fold-row">
        <button type="button" className="fold" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
          {open ? `Fold ${steps.length} step${steps.length === 1 ? '' : 's'}` : `${steps.length} more step${steps.length === 1 ? '' : 's'}`}
        </button>
      </li>
      {open && steps.map((step) => <StepLine key={step.anchor} step={step} onOpenEvent={onOpenEvent} />)}
    </>
  )
}

function Rows({ rows, focusAnchor, onOpenEvent }: { rows: SummaryRow[]; focusAnchor: string | null; onOpenEvent: (anchor: string) => void }) {
  return (
    <ol className="slines">
      {rows.map((row) =>
        row.kind === 'step' ? (
          <StepLine key={row.step.anchor} step={row.step} onOpenEvent={onOpenEvent} />
        ) : (
          <FoldRow key={`fold-${row.steps[0]?.anchor ?? ''}`} steps={row.steps} startOpen={row.steps.some((s) => s.anchor === focusAnchor)} onOpenEvent={onOpenEvent} />
        ),
      )}
    </ol>
  )
}

function turnWords(turn: SummaryTurn): { name: string; of: string } {
  if (turn.name !== null) return { name: turn.name, of: turn.name.toLowerCase() }
  return { name: turn.at === null ? 'this turn' : `the turn of ${hoursMinutes(turn.at)}`, of: 'this turn' }
}

function TurnBody({ turn, focusAnchor, onOpenEvent }: { turn: SummaryTurn; focusAnchor: string | null; onOpenEvent: (anchor: string) => void }) {
  const words = turnWords(turn)
  return (
    <>
      {turn.rows.length > 0 && <Rows rows={turn.rows} focusAnchor={focusAnchor} onOpenEvent={onOpenEvent} />}
      {turn.prs.length > 0 && (
        <p className="fl">
          {turn.prs.map((pr, i) => (
            <span key={`${pr.label}-${i}`}>
              {i > 0 ? ' · ' : ''}
              {pr.label} opened{pr.review !== null ? ` · ${pr.review}` : ''}
            </span>
          ))}
        </p>
      )}
      {!turn.live &&
        (turn.reply.text === null ? (
          <p className="fl">
            <b>Agent</b> · No message
          </p>
        ) : (
          <div className="reply">
            <p>{turn.reply.text}</p>
            {turn.reply.truncated && (
              <button type="button" className="fold" onClick={() => onOpenEvent(turn.anchor)}>
                The reply is cut at 4,000 characters: read it whole in the Timeline →
              </button>
            )}
          </div>
        ))}
      <footer className="tf">
        <button type="button" className="fold" id={summaryLineId(turn.anchor)} onClick={() => onOpenEvent(turn.anchor)}>
          {turn.calls === 0 ? `Open ${words.of} in the Timeline →` : `Show the ${turn.calls} call${turn.calls === 1 ? '' : 's'} of ${words.of} →`}
        </button>
        <span className="spacer" />
        {turn.model !== null && <span>{turn.model}</span>}
      </footer>
    </>
  )
}

function holds(turn: SummaryTurn, anchor: string | null): boolean {
  if (anchor === null) return false
  if (turn.anchor === anchor) return true
  return turn.rows.some((r) => (r.kind === 'step' ? r.step.anchor === anchor : r.steps.some((s) => s.anchor === anchor)))
}

function TurnCard({ turn, focusAnchor, onOpenEvent }: { turn: SummaryTurn; focusAnchor: string | null; onOpenEvent: (anchor: string) => void }) {
  const [open, setOpen] = useState(turn.open || holds(turn, focusAnchor))
  const words = turnWords(turn)
  const firstPr = turn.prs[0]
  return (
    <article className="card sturn" aria-label={turn.name ?? (turn.at === null ? 'A turn' : `The turn of ${hoursMinutes(turn.at)}`)}>
      <header className="th">
        {turn.name !== null && <b>{turn.name}</b>}
        {turn.at !== null && <time dateTime={turn.at}>{hoursMinutes(turn.at)}</time>}
        <span className={`chip ${turn.chip.tone}`}>
          <span className="dot" />
          {turn.chip.label}
        </span>
        {firstPr !== undefined && <span className="cost">{firstPr.label}</span>}
        <span className="spacer" />
        <span className="cost">{turn.usd === null ? 'cost not reported' : `${formatUsd(turn.usd)}${turn.live ? ' so far' : ''}`}</span>
      </header>
      {turn.open ? (
        <TurnBody turn={turn} focusAnchor={focusAnchor} onOpenEvent={onOpenEvent} />
      ) : (
        <>
          <p className="fl">
            <b>Agent</b> · {turn.reply.text === null ? 'No message' : firstSentence(turn.reply.text)}
          </p>
          <button type="button" className="fold turn-open" aria-expanded={open} onClick={() => setOpen((v) => !v)}>
            {open ? `Fold ${words.of}` : `Open ${words.of}`}
          </button>
          {open && <TurnBody turn={turn} focusAnchor={focusAnchor} onOpenEvent={onOpenEvent} />}
        </>
      )}
    </article>
  )
}

export interface SessionSummaryProps {
  model: SummaryModel
  run: ForYouActions
  /** The line to give the focus back to: the anchor the route's search parameters name; null for none. Its fold opens whatever landReady says. */
  focusAnchor: string | null
  /** Whether the view above has settled, so the focus may be given back now (the route's settled); true by default. */
  landReady?: boolean
  /** False until the history has been read to its end once: no turn is said missing before. */
  historyLoaded: boolean
  /** True when the history, never read to its end yet, stopped being read short of it: said where the Summary would say it is reading it. */
  historyFailed?: boolean
  /** The errors the log reports (timelineModel.ts), shown above the turns as the Timeline shows them. */
  notices: readonly TimelineNotice[]
  onOpenEvent: (anchor: string) => void
  onOpenTimeline: () => void
  /** The document the line is looked up in: the browser's. */
  focusDocument?: () => FocusDocument | undefined
}

/** SessionSummary is the Summary reading: For you, Results and Cost, the queued turns, then the turns latest first, the last one open. */
export function SessionSummary({ model, run, focusAnchor, landReady = true, historyLoaded, historyFailed = false, notices, onOpenEvent, onOpenTimeline, focusDocument = browserDocument }: SessionSummaryProps) {
  useLandOnce(focusAnchor === null || !landReady ? null : summaryLineId(focusAnchor), focusDocument)
  return (
    <div className="r-sum" aria-label="Summary">
      {notices.map((e) => (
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
      <section className="card stand">
        <div>
          <h4 className="lbl">For you</h4>
          <ForYou model={model.forYou} run={run} />
        </div>
        <div>
          <h4 className="lbl">Results</h4>
          {model.results.map((line, i) => (
            <p key={i} className="sline">
              <Segs segs={line} />
            </p>
          ))}
        </div>
        <div>
          <h4 className="lbl">Cost</h4>
          <p className="sline">
            <Segs segs={model.cost} />
          </p>
        </div>
      </section>

      {model.queued.map((q) => (
        <article key={q.id} className="card sturn" aria-label={q.name ?? 'A queued turn'}>
          <header className="th">
            {q.name !== null && <b>{q.name}</b>}
            <time dateTime={q.at}>{hoursMinutes(q.at)}</time>
            <span className="chip warn">
              <span className="dot" />
              queued
            </span>
          </header>
        </article>
      ))}

      {model.turns.map((turn) => (
        <TurnCard key={turn.key} turn={turn} focusAnchor={focusAnchor} onOpenEvent={onOpenEvent} />
      ))}
      {model.turns.length === 0 && model.queued.length === 0 && <p className="fl">{historyLoaded ? 'No turn has run yet.' : historyFailed ? HISTORY_NOT_READ_IN_FULL : "Reading the session's history…"}</p>}

      {model.hiddenTurns > 0 && (
        <p className="fl">
          {model.hiddenTurns} earlier turn{model.hiddenTurns === 1 ? '' : 's'} not shown ·{' '}
          <button type="button" className="fold" onClick={onOpenTimeline}>
            Open the Timeline →
          </button>
        </p>
      )}
    </div>
  )
}

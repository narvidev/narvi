// SessionHeader.tsx -- the session workspace's own `.sess-head`, as
// mockups decision 71 draws it (§12.2 item 1): the title, the status
// chip, who is here; then the repository and branch, the source (decision
// 31), the cost, the plan's link and each pull request's with its review
// beside it; the model router's decision closes it (decision 87,
// RouterChip.tsx). The status chip comes from the session's activity (the status read,
// decision 1), never from Session.status, which is derived only when a turn
// ends and can read completed while a turn runs: until the read answers, or
// when it fails, the chip claims no state (sessionStatus.ts's headerChip).
import { Link } from '@tanstack/react-router'

import type { Session, SessionOutcome } from '@narvi/contracts/rest-dtos'

import type { CostRollup } from './costRollup'
import { formatUsd } from './money'
import type { Participant } from './participants'
import { initials } from './participants'
import { RouterChip } from './RouterChip'
import type { RoutedTurns } from './routerFormat'
import type { StatusChip } from './sessionStatus'
import { reviewChip } from './statePanelModel'
import { SourceIcon } from './SourceIcon'
import { sourceTagLabel } from './sourceLabel'
import type { TimelineModel } from './timelineModel'
import { isSafeHref } from './urlSafety'

/**
 * PresenceIndicator renders §8.11's own "multiplayer presence" (§12.2
 * item 1's own "Multiplayer presence" inventory line): an avatar per
 * distinct live participant plus an "N watching" count, sourced from the
 * WS subscribe reply's real, live participant set (session/participants.ts's
 * own parseParticipants) -- never a fabricated "just you" placeholder.
 * Renders nothing at all when 0 or 1 participant is live: a solo viewer
 * is the common case, and a "1 watching" badge would just be noise for a
 * signal whose entire point is telling you when you are NOT alone.
 */
function PresenceIndicator({ participants }: { participants: Participant[] }) {
  if (participants.length <= 1) return null
  return (
    <span className="presence" title={participants.map((p) => p.displayName).join(', ')}>
      <span className="avatar-stack">
        {participants.map((p) => (
          <span className="avatar" key={p.userId}>
            {initials(p.displayName)}
          </span>
        ))}
      </span>
      <span className="watching">{participants.length} watching</span>
    </span>
  )
}

export interface HeaderPlan {
  version: number
  awaitingApproval: boolean
}

const TURNS_NOT_READ: RoutedTurns = { state: 'pending' }

export function SessionHeader({
  session,
  chip,
  model,
  cost,
  participants,
  outcome = null,
  plan = null,
  turns = TURNS_NOT_READ,
  isAdmin = false,
}: {
  session: Session
  /** The status chip: headerChip over the status read (sessionStatus.ts). */
  chip: StatusChip
  model: TimelineModel
  /** The cost rollup; null while the history is not read to its end, when the Summary gives no cost either: the header then gives no cost and no tool-call count from the partial log. */
  cost: CostRollup | null
  participants: Participant[]
  /** The result read's answer, for the pull requests' links; null before it answers or when it failed. */
  outcome?: SessionOutcome | null
  /** The newest plan, for the plan's link; null when the session has none or the plans read has not answered. */
  plan?: HeaderPlan | null
  /** The turns read, for what each ran of the model router's pick; not read when absent, and the chip then names no model as run. */
  turns?: RoutedTurns
  /** Whether the reader is an administrator, who alone labels a session for the router. */
  isAdmin?: boolean
}) {
  const title = model.latestTitle ?? session.title ?? '(untitled session)'
  const primaryRepo = session.repos[0]

  // The session total comes from the cost rollup, the SAME value the rail
  // shows, and deliberately not from the timeline model beside it. This
  // header used to sum the timeline's own per-step costs, and costRollup.ts
  // says in its own words why that is the wrong source: the timeline routes
  // every sub-task-tagged step_finish away from the main lane, which is
  // right for rendering a timeline and wrong for a total that must include
  // sub-task spend. The result was two different session totals on the same
  // screen, a few hundred pixels apart, with the smaller one here.
  const totalCost = cost === null ? null : cost.sessionUsd
  let toolCalls = 0
  if (cost !== null) {
    for (const turn of model.turns) {
      for (const step of turn.steps) {
        toolCalls += step.toolCalls.length
      }
    }
  }

  return (
    <header className="sess-head">
      <span className="title">{title}</span>
      <span className={`chip ${chip.tone}`}>
        <span className="dot" />
        {chip.label}
      </span>
      <span className="spacer" />
      <PresenceIndicator participants={participants} />
      <div className="sh-meta">
        {primaryRepo && (
          <span className="repo">
            {primaryRepo.name}
            {primaryRepo.branch ? ` · ${primaryRepo.branch}` : ''}
          </span>
        )}
        <span className="srctag">
          <SourceIcon source={session.spawnSource} />
          {sourceTagLabel(session.spawnSource)}
        </span>
        {(totalCost !== null || toolCalls > 0) && (
          <span className="cost">
            {totalCost !== null ? `${formatUsd(totalCost)} · ` : ''}
            {toolCalls} tool call{toolCalls === 1 ? '' : 's'}
          </span>
        )}
        {plan !== null && (
          <Link to="/session/$sessionId/plan" params={{ sessionId: session.id }}>
            Plan v{plan.version}
            {plan.awaitingApproval ? ' · awaiting approval' : ''}
          </Link>
        )}
        {outcome?.pullRequests.map((pr) => {
          const review = reviewChip(pr.review)
          return (
            <span key={`${pr.repoFullName}#${pr.number}`} className="sh-pr">
              {isSafeHref(pr.url) ? (
                <a href={pr.url} target="_blank" rel="noreferrer noopener">
                  PR #{pr.number}
                </a>
              ) : (
                <span>PR #{pr.number}</span>
              )}
              <span className={`chip ${review.tone}`}>
                <span className="dot" />
                {review.label}
              </span>
            </span>
          )
        })}
        <RouterChip key={session.id} sessionId={session.id} routing={session.routing} turns={turns} isAdmin={isAdmin} />
      </div>
    </header>
  )
}

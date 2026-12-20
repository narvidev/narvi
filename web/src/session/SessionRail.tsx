// SessionRail.tsx -- decision 6 ("'What happened?' as self-service") /
// §12.2's own "sandbox rail (transitions, gen, fingerprint, boot phases,
// artifacts, cost incl. sub-task roll-up)". Four panels, each sourced from
// real data only -- see sandboxRail.ts's own top comment for the full
// accounting of what each panel can and cannot honestly show. The agent
// fingerprint (agentVersion/imageDigest, sandboxRail.ts) and correlation
// id (sessionCorrelationId.ts) are both real now, sourced from two
// DIFFERENT tables for the reason each module's own top comment gives (a
// fingerprint is a property of the sandbox; a correlation id names a
// request) -- either can still honestly render "not reported yet" when
// its own gen/turn has not reported it yet. The runtime row is the
// session's own (Session.runtime, technical plan §45.3): every session
// records one when it is created, so it is never "not reported".
//
// Every artifact-sourced string rendered here (filename, PR/preview repo
// name) is plain React text content only -- never dangerouslySetInnerHTML
// -- and every artifact URL is passed through urlSafety.ts's isSafeHref
// before it is EVER used as an href; a `javascript:`-scheme or otherwise
// unsafe url renders as plain text instead of a link (this Step's own
// defining security requirement, §28: "the filename is attacker-supplied
// ... never render it as HTML" / "any artifact URL you render must go
// through urlSafety.ts").
//
// The rail follows mockups decision 71's order (§12.2 item 1): the
// Result (each pull request the session opened with its review, then the
// other artifacts), the Cost, the Plan, the Turns, the sandbox panel folded
// (decisions 2 and 6), the Workflow runs, and the Session, with Stop session
// while a turn is open (decision 68). Linked sessions, which decision 71
// places after the Turns, come with the route that names them (§49.3).
import { Fragment, type ReactNode } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'

import type { Session, SessionOutcome } from '@narvi/contracts/rest-dtos'

import { listArtifacts, listPlans, listSessionTurns } from '../api/endpoints'
import { planQueryKeys, sessionQueryKeys } from '../api/queryKeys'
import type { ParsedArtifact } from './artifactPayloads'
import { parseArtifacts } from './artifactPayloads'
import type { CostRollup } from './costRollup'
import { formatRelativeTime } from './relativeTime'
import { runtimeLabel } from './sandboxRail'
import type { BootPhase, SandboxRailModel } from './sandboxRail'
import { reviewChip } from './statePanelModel'
import { formatUsd } from './money'
import { sourceTagLabel } from './sourceLabel'
import { isSafeHref } from './urlSafety'
import { LocalDateTime, LocalTime } from './Timestamp'
import type { ResultRead } from './useSessionReads'

function formatTokenCount(n: number): string {
  if (n >= 1000) return `${(n / 1000).toFixed(1)}k`
  return String(n)
}

/** formatSeconds joins the number and its unit with a no-break space: a duration is never broken inside itself (decision 66). */
function formatSeconds(seconds: number): string {
  if (seconds < 10) return `${seconds.toFixed(1)}\u00a0s`
  return `${Math.round(seconds)}\u00a0s`
}

/** formatBootPhase renders one phase's cell: running while open, its duration once it ended, and a bare tick for a phase the server's status shows over without saying when (sandboxRail.ts's BootPhase). */
function formatBootPhase(phase: Pick<BootPhase, 'open' | 'seconds'>): string {
  if (phase.open) return 'running…'
  return phase.seconds === null ? '✓' : `${formatSeconds(phase.seconds)} ✓`
}

function statusTone(status: string | null): 'ok' | 'warn' | 'crit' | 'neutral' {
  if (status === 'ready') return 'ok'
  if (status === 'failed') return 'crit'
  if (status === 'pending' || status === 'spawning' || status === 'connecting' || status === 'booting') return 'warn'
  return 'neutral'
}

/** Exported for direct render-safety testing (mirrors ArtifactRow's own identical precedent, __tests__/sessionRailRendering.test.tsx) -- no Router/QueryClient dependency of its own, unlike the sibling panels SessionRail composes. Folded in the rail (decision 71): its summary line gives the status, the generation and when the sandbox was last seen; opened, it shows the rest and the boot phases. */
export function SandboxPanel({ model, correlationId, sessionRuntime }: { model: SandboxRailModel; correlationId: string | null; sessionRuntime: string }) {
  const agent = runtimeLabel(model.agentVersion, model.imageDigest)
  return (
    <details className="rail-fold">
      <summary>
        <span className="rh">Sandbox</span>
        <span className={`chip ${statusTone(model.status)}`}>
          <span className="dot" />
          {model.status ?? 'not started'}
        </span>
        {model.gen !== null && <span className="nw">gen {model.gen}</span>}
        {model.lastSeenAt && <span className="nw">seen {formatRelativeTime(model.lastSeenAt)}</span>}
      </summary>
      <dl className="kv">
        <dt>status</dt>
        <dd>{model.status ?? 'not started'}</dd>
        <dt>gen</dt>
        <dd>{model.gen ?? '—'}</dd>
        <dt>last seen</dt>
        <dd>{model.lastSeenAt ? formatRelativeTime(model.lastSeenAt) : '—'}</dd>
        {/* runtime: the agent runtime the session runs on (Session.runtime),
            fixed when it was created. agent: the fingerprint of the agent
            its sandbox reported (agentVersion/imageDigest, sandboxRail.ts).
            The agent fingerprint and correlation id
            (sessionCorrelationId.ts) are each real now, sourced
            independently -- see this file's own top comment for why they
            are never a single shape even though they render side by side
            here. Each still honestly falls back to "not reported yet" on
            its own, independent condition. */}
        <dt>runtime</dt>
        <dd>{sessionRuntime}</dd>
        <dt>agent</dt>
        <dd className="ident">{agent ?? 'not reported yet'}</dd>
        <dt>trace</dt>
        <dd className="ident">{correlationId ?? 'not reported yet'}</dd>
      </dl>
      {model.transitions.length > 0 && (
        <ul className="transitions">
          {model.transitions.map((t, i) => (
            <li key={t.id} className={i === model.transitions.length - 1 ? `now tone-${t.tone}` : `tone-${t.tone}`}>
              {t.label} · <LocalTime value={t.at} />
            </li>
          ))}
        </ul>
      )}
      <BootProgressPanel model={model} />
    </details>
  )
}

function BootProgressPanel({ model }: { model: SandboxRailModel }) {
  if (model.bootPhases.length === 0) return null
  return (
    <dl className="kv rail-phases">
      {model.bootPhases.map((p, i) => (
        <Fragment key={i}>
          <dt>{p.phase}</dt>
          <dd>{formatBootPhase(p)}</dd>
        </Fragment>
      ))}
    </dl>
  )
}

/** Exported for direct render-safety testing (__tests__/sessionRailRendering.test.tsx) -- takes a ParsedArtifact as a plain prop, no I/O, so it can be rendered via react-dom/server's renderToStaticMarkup exactly like Timeline.tsx's own precedent, without needing a QueryClient/fetch mock. */
export function ArtifactRow({ artifact }: { artifact: ParsedArtifact }) {
  const safe = isSafeHref(artifact.url)
  if (artifact.type === 'upload') {
    const failed = artifact.status === 'failed'
    return (
      <div className="art">
        <span className="ttl">
          {failed && (
            <span className="chip crit">
              <span className="dot" />
              failed
            </span>
          )}
          {artifact.filename ?? '(unnamed upload)'}
        </span>
        {failed && artifact.failureReason && <span className="sub">reason: {artifact.failureReason}</span>}
        {!failed &&
          (safe ? (
            <a href={artifact.url} target="_blank" rel="noreferrer noopener">
              Download →
            </a>
          ) : (
            <span className="sub">link unavailable</span>
          ))}
      </div>
    )
  }

  if (artifact.type === 'pr') {
    const repo = typeof artifact.metadata.repo === 'string' ? artifact.metadata.repo : null
    const number = typeof artifact.metadata.number === 'number' ? artifact.metadata.number : null
    return (
      <div className="art">
        <span className="ttl">{number !== null ? `PR #${number}` : 'Pull request'}</span>
        {repo && <span className="sub">{repo}</span>}
        {safe ? (
          <a href={artifact.url} target="_blank" rel="noreferrer noopener">
            View on GitHub →
          </a>
        ) : (
          <span className="sub">link unavailable</span>
        )}
      </div>
    )
  }

  // 'preview' (or an unrecognized future type -- rendered the same
  // generic way rather than dropped, this file's own top comment on
  // never crashing/silently discarding an artifact row).
  const repo = typeof artifact.metadata.repo === 'string' ? artifact.metadata.repo : null
  const sha = typeof artifact.metadata.sha === 'string' ? artifact.metadata.sha.slice(0, 7) : null
  return (
    <div className="art">
      <span className="ttl">{artifact.type === 'preview' ? 'Preview' : artifact.type}</span>
      <span className="sub">
        {sha ? `deployed at ${sha}` : 'deployed'}
        {repo ? ` · ${repo}` : ''}
      </span>
      {safe ? (
        <a href={artifact.url} target="_blank" rel="noreferrer noopener">
          Open preview →
        </a>
      ) : (
        <span className="sub">link unavailable</span>
      )}
    </div>
  )
}

/** PullRequestCard is one pull request the session opened, with its review (SessionOutcomePullRequest). */
function PullRequestCard({ pr }: { pr: SessionOutcome['pullRequests'][number] }) {
  const review = reviewChip(pr.review)
  const verdict = pr.review.state === 'assessed' ? pr.review.verdict : null
  return (
    <div className="art">
      <span className="ttl">PR #{pr.number}</span>
      <span className="sub">{pr.repoFullName}</span>
      <span className="rv">
        <span className={`chip ${review.tone}`}>
          <span className="dot" />
          {review.label.replace(/^review: /, '')}
        </span>
        {verdict !== null && `${verdict.riskLevel} risk · ${pr.review.freshness.state.replace('_', ' ')}`}
      </span>
      {isSafeHref(pr.url) ? (
        <a href={pr.url} target="_blank" rel="noreferrer noopener">
          View on GitHub →
        </a>
      ) : (
        <span className="sub">link unavailable</span>
      )}
    </div>
  )
}

/**
 * ResultPanel is decision 71's Result: each pull request the session opened
 * with its review, the pull request it reviews, then the other artifacts.
 * Until the result read answers, or when it failed, the artifacts read
 * alone shows what the session produced, its pull requests included.
 */
function ResultPanel({ sessionId, result }: { sessionId: string; result: ResultRead }) {
  const query = useQuery({
    queryKey: sessionQueryKeys.artifacts(sessionId),
    queryFn: ({ signal }) => listArtifacts(sessionId, signal),
  })
  const outcome = result.state === 'answered' ? result.outcome : null
  const artifacts = query.data ? parseArtifacts(query.data.artifacts) : []
  const others = outcome === null ? artifacts : artifacts.filter((a) => a.type !== 'pr')
  const reviewed = outcome?.reviewedPullRequest ?? null
  const cards: ReactNode[] = []
  for (const pr of outcome?.pullRequests ?? []) cards.push(<PullRequestCard key={`pr-${pr.repoFullName}#${pr.number}`} pr={pr} />)
  if (reviewed !== null) {
    const review = reviewChip(reviewed.review)
    cards.push(
      <div key="reviewed" className="art">
        <span className="ttl">Reviews PR #{reviewed.number}</span>
        <span className="sub">{reviewed.repoFullName}</span>
        <span className="rv">
          <span className={`chip ${review.tone}`}>
            <span className="dot" />
            {review.label.replace(/^review: /, '')}
          </span>
        </span>
        <Link to="/session/$sessionId/review" params={{ sessionId }}>
          Open the code review →
        </Link>
      </div>,
    )
  }
  for (const a of others) cards.push(<ArtifactRow key={a.id} artifact={a} />)
  return (
    <div>
      <h3>Result</h3>
      {cards.length === 0 ? <p className="rail-empty">Nothing yet.</p> : <div className="rail-cards">{cards}</div>}
      <div className="rail-links">
        <Link to="/session/$sessionId/review" params={{ sessionId }} className="wl">
          Code review →
        </Link>
        <Link to="/session/$sessionId/release-review" params={{ sessionId }} className="wl">
          Release review →
        </Link>
      </div>
    </div>
  )
}

/** CostPanel is the rail's Cost; `unread`, while the history is not read to its end, says what the Summary's Cost says in place of figures from the partial log. */
export function CostPanel({ cost, unread = null }: { cost: CostRollup; unread?: string | null }) {
  return (
    <div>
      <h3>Cost</h3>
      {unread !== null ? (
        <p className="rail-empty">{unread}</p>
      ) : (
        <dl className="kv">
          <dt>this turn</dt>
          <dd>{formatUsd(cost.turnUsd)}</dd>
          <dt>session</dt>
          <dd>{formatUsd(cost.sessionUsd)}</dd>
          <dt>tokens</dt>
          <dd className="count">
            {formatTokenCount(cost.sessionInputTokens)} in · {formatTokenCount(cost.sessionOutputTokens)} out
          </dd>
        </dl>
      )}
    </div>
  )
}

/** PlanPanel is decision 71's Plan: the newest plan's version, its state and its models, the plan's from the plans read and the build's from the session (decision 17), and its link. */
function PlanPanel({ sessionId, build }: { sessionId: string; build: { modelId: string | null; effort: string | null } }) {
  const query = useQuery({ queryKey: planQueryKeys.list(sessionId), queryFn: ({ signal }) => listPlans(sessionId, signal) })
  const plans = query.data?.plans ?? []
  const newest = plans.reduce<(typeof plans)[number] | null>((best, p) => (best === null || p.version > best.version ? p : best), null)
  return (
    <div>
      <h3>Plan</h3>
      {query.isError ? (
        <p className="rnote">The plans could not be read</p>
      ) : query.data === undefined ? (
        <p className="rnote">Reading the plans…</p>
      ) : newest === null ? (
        <p className="rnote">No plan in this session</p>
      ) : (
        <>
          <dl className="kv">
            <dt>plan</dt>
            <dd>
              v{newest.version} · {newest.status.replace('_', ' ')}
            </dd>
            <dt>by</dt>
            <dd>{newest.planModelId ?? 'default model'}</dd>
            <dt>build</dt>
            <dd>
              <span className="nw">{build.modelId ?? 'default model'}</span>
              {build.effort ? ` · ${build.effort}` : ''}
            </dd>
          </dl>
          <Link to="/session/$sessionId/plan" params={{ sessionId }} className="wl">
            Open plan v{newest.version} →
          </Link>
        </>
      )}
    </div>
  )
}

/** TurnsPanel is decision 71's Turns: how many, and the last one's runtime, model and effort, from the turns read (decision 44). */
function TurnsPanel({ sessionId }: { sessionId: string }) {
  const query = useQuery({ queryKey: sessionQueryKeys.turns(sessionId), queryFn: ({ signal }) => listSessionTurns(sessionId, signal), retry: false })
  const turns = query.data?.turns ?? []
  const open = turns.filter((t) => t.status === 'pending' || t.status === 'dispatched' || t.status === 'processing').length
  const last = [...turns].reverse().find((t) => t.dispatchedAt !== null) ?? null
  return (
    <div>
      <h3>Turns</h3>
      {query.isError ? (
        <p className="rnote">The turns could not be read</p>
      ) : query.data === undefined ? (
        <p className="rnote">Reading the turns…</p>
      ) : (
        <dl className="kv">
          <dt>turns</dt>
          <dd>
            {query.data.truncated ? `the newest ${turns.length}` : turns.length}
            {open > 0 ? ` · ${open} open` : ''}
          </dd>
          {last !== null && (
            <>
              <dt>last</dt>
              <dd>{last.runtimeName === null ? 'runtime not recorded' : last.runtimeVersion === null ? last.runtimeName : `${last.runtimeName} ${last.runtimeVersion}`}</dd>
              <dt>model</dt>
              {/* The model's own name, its provider left to the timeline's line (decision 44), kept whole; its effort may go under it. */}
              <dd>
                <span className="nw">{last.modelId === null ? 'default model' : (last.modelId.split('/').pop() ?? last.modelId)}</span>
                {last.effort ? ` · ${last.effort}` : ''}
              </dd>
            </>
          )}
        </dl>
      )}
    </div>
  )
}

/** SessionPanel is decision 71's Session: repository, branch, source, who started it and when, with Stop session while a turn is open (decision 68). */
function SessionPanel({ session, stopControl }: { session: Session; stopControl: ReactNode | null }) {
  const repo = session.repos[0]
  return (
    <div>
      <h3>Session</h3>
      <dl className="kv">
        {repo && (
          <>
            <dt>repo</dt>
            <dd>{repo.name}</dd>
            <dt>branch</dt>
            <dd>{repo.branch ?? 'default branch'}</dd>
          </>
        )}
        <dt>source</dt>
        <dd>{sourceTagLabel(session.spawnSource)}</dd>
        {session.creator ? (
          <>
            <dt>started by</dt>
            <dd>{session.creator.displayName}</dd>
          </>
        ) : null}
        <dt>created</dt>
        <dd>
          <LocalDateTime value={session.createdAt} />
        </dd>
      </dl>
      {stopControl !== null && (
        <div className="rail-stop">
          {stopControl}
          <p className="rhint">Asks first: it also stops every session this one started.</p>
        </div>
      )}
    </div>
  )
}

export function SessionRail({
  session,
  sandbox,
  cost,
  costUnread = null,
  correlationId,
  result,
  stopControl = null,
  placement = 'beside',
}: {
  session: Session
  sandbox: SandboxRailModel
  cost: CostRollup
  /** While the history is not read to its end, the Summary's words for its Cost, said in place of the rail's figures; null once it is read. */
  costUnread?: string | null
  correlationId: string | null
  result: ResultRead
  /** Stop session, offered while a turn is open to a reader who may stop (decision 68); null otherwise. */
  stopControl?: ReactNode | null
  /** Beside the centre column, or its content under the reading switch's Details (mockups decision 70, railPlacement.ts). */
  placement?: 'beside' | 'details'
}) {
  const sessionId = session.id
  return (
    <aside className={placement === 'details' ? 'rail rail-details' : 'rail'} aria-label="Session details">
      <ResultPanel sessionId={sessionId} result={result} />
      <CostPanel cost={cost} unread={costUnread} />
      <PlanPanel sessionId={sessionId} build={{ modelId: session.buildModelId, effort: session.buildEffort }} />
      <TurnsPanel sessionId={sessionId} />
      <SandboxPanel model={sandbox} correlationId={correlationId} sessionRuntime={session.runtime} />
      <div>
        <Link to="/session/$sessionId/runs" params={{ sessionId }} className="wl">
          Workflow runs →
        </Link>
      </div>
      <SessionPanel session={session} stopControl={stopControl} />
    </aside>
  )
}

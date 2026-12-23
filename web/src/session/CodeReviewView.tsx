// CodeReviewView.tsx -- §26.1's merge-readout layout (§12.2 item 2): digest
// sections FIRST ("What this PR does", architecture choices, stack risks,
// contested points), findings in a COLLAPSED appendix. The whole point is
// that a reviewer reads the merge decision before the finding-by-finding
// detail -- this file's own component order matches that: DigestSections
// renders before FindingsAppendix in JSX source order, and the appendix
// starts closed (useState(false)).
//
// # This view's own defining risk
//
// Every string rendered below -- digest.summary, archDecisions[].*,
// stackRisks, unverifiedLimits, contestedPoints, every finding's own
// description/filePath/suggestedFix/rebuttalText, the PR's own title --
// is authored by a model or by the PR's own author, i.e. by an attacker in
// the threat model that matters (this file's own defining risk). None of
// it is ever markdown-parsed or passed through dangerouslySetInnerHTML --
// every one of those fields renders as plain React text/attribute content
// (escaped by construction) or, for suggestedFix (a unified diff), inside
// a plain <pre> (this repo's own established "code snippets/diffs render
// as plain text in a <pre>" convention, mirroring Timeline.tsx's own
// .evt-json block). The ONE href this view ever constructs from review
// content -- "Open PR on GitHub" -- is built from server-resolved
// repoFullName/prNumber (never raw attacker text) and still goes through
// urlSafety.ts's isSafeHref before it becomes an anchor, exactly like
// every other REST-content-derived link in this codebase (SessionRail.tsx
// artifact links).
//
// # FilesChanged/BlastRadius gate nothing (§21.2)
//
// filesChanged and blastRadius below are rendered as plain informational
// text/chips ONLY -- neither is ever read by this file to enable/disable
// a button, sort with implied authority, or drive an auto-approval
// affordance. The ONLY thing that gates the maintainer-only actions
// (re-run, rebut, apply-suggestion, retire a false-positive pattern) is
// the signed-in caller's own role (meQuery.data.role) -- and even that is
// a UX nicety, never the real enforcement point: the server independently
// re-checks authz.Authorize on every one of those endpoints regardless of
// what this view chooses to render.
import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'

import type { ArchDecision, ReviewReadout, ReviewReadoutFinding, ReviewReadoutSessionReuse, ReviewReadoutVerdict, ReviewVerdictHistoryEntry } from '@narvi/contracts/rest-dtos'

// sentinelFix/handoffReadiness (unlike sessionReuse) have no standalone
// named export -- their JSON Schema defs use an inline `type:
// ["object","null"]` rather than a $ref (dtos.schema.json's own comment on
// each: the $ref form collided with go-jsonschema's auto-derived wrapper
// name on the Go side, e.g. Automation.runHealth hit the exact same
// collision first). Indexed-access off ReviewReadout itself, rather than a
// hand-duplicated shape, so these two can never silently drift from the
// wire type they name.
type SentinelFix = NonNullable<ReviewReadout['sentinelFix']>
type HandoffReadiness = NonNullable<ReviewReadout['handoffReadiness']>

import { applySuggestion, getReviewReadout, listFalsePositivePatterns, rebutReviewFinding, retireFalsePositivePattern } from '../api/endpoints'
import { falsePositivePatternQueryKeys, reviewQueryKeys } from '../api/queryKeys'
import { meQueryOptions } from '../auth/session'
import { formatRelativeTime } from './relativeTime'
import { additionCheckReason, additionsRunSummary, askedRepairScope, blockerNote, couldNotReadKindLabel, defectClassLabel, descriptionAdequacyTone, findingStandingChip, findingStatusText, findingStatusTone, holdsForAuthor, isUnverifiedAddition, riskTone, sentinelFixLabel, sentinelFixTone, shippableInputLabel, shippableLabel, shippableTone, visualQaTone } from './reviewFormat'
import { truncateForDisplay } from './textSafety'
import { isSafeHref } from './urlSafety'
import { LocalDateTime } from './Timestamp'
import { useRetriggerReview } from './useSessionActions'

const MAX_FIELD_CHARS = 4000

function T({ text }: { text: string }) {
  return <>{truncateForDisplay(text, MAX_FIELD_CHARS)}</>
}

function isMaintainerPlus(role: string | undefined): boolean {
  return role === 'admin' || role === 'maintainer'
}

/** BLOCKERS_LEAD_IN opens the blockers under the class: it marks them as the server's decision, never the reviewer's claim, as the posted comment's own lead-in does. */
export const BLOCKERS_LEAD_IN = 'Kept from ready to merge by (decided by the server, not asserted by the reviewer):'

/** NOT_RECORDED says why a verdict shows neither its why-line nor its blockers, and where to read them. */
export const NOT_RECORDED = 'Why-line and blockers not recorded: this verdict was stored before Narvi kept them. Its posted PR comment shows both.'

/**
 * VerdictHeader is the readout header's verdict line (§26.1 item 1): the
 * server-computed class with, under it, the blockers the server named for
 * it; and the verdict's risk with, beside it, the reviewer's why-line.
 *
 * The why-line is reviewer text: plain text through the view's display
 * bound (T), never markdown. The blockers follow a lead-in that marks them
 * as the server's decision, and an auto verdict shows none, whatever the
 * wire holds: the class is authoritative. A verdict with neither recorded
 * (null on the wire: stored before they were, never reconstructed) says
 * so in plain words rather than showing an empty line or an empty list,
 * which would read as "nothing held it back" (design decision 63).
 */
export function VerdictHeader({ verdict }: { verdict: ReviewReadoutVerdict }) {
  const whyLine = verdict.whyLine ?? null
  const blockers = verdict.blockers ?? null
  const neither = whyLine === null && blockers === null
  const shownBlockers = verdict.shippable === 'auto' ? [] : (blockers ?? [])
  return (
    <div className="verdict-head">
      <div className="vh-class">
        <span className={`chip ${shippableTone(verdict.shippable)}`}>
          <span className="dot" />
          {shippableLabel(verdict.shippable)}
        </span>
        {shownBlockers.length > 0 && (
          <div className="vh-blockers">
            <p className="vh-lead">{BLOCKERS_LEAD_IN}</p>
            <ul>
              {shownBlockers.map((b, i) => {
                const note = blockerNote(b.input, b.value)
                return (
                  <li key={i}>
                    {shippableInputLabel(b.input)} <code>{b.value === '' ? 'unset' : b.value}</code>
                    {note ? ` (${note})` : ''} <span className="vh-level">→ {shippableLabel(b.level)}</span>
                  </li>
                )
              })}
            </ul>
          </div>
        )}
        {!neither && blockers === null && verdict.shippable !== 'auto' && <p className="vh-missing">Blockers not recorded for this verdict; its posted PR comment lists them.</p>}
      </div>
      <div className="vh-why">
        {verdict.riskLevel && (
          <span className={`chip ${riskTone(verdict.riskLevel)}`}>
            <span className="dot" />
            {verdict.riskLevel} risk
          </span>
        )}
        {whyLine !== null && (
          <p className="vh-why-line">
            <T text={whyLine} />
          </p>
        )}
        {!neither && whyLine === null && <p className="vh-missing">Why-line not recorded for this verdict; its posted PR comment shows it.</p>}
      </div>
      {neither && <p className="vh-missing vh-span">{NOT_RECORDED}</p>}
    </div>
  )
}

export function DigestSections({ verdict }: { verdict: ReviewReadoutVerdict }) {
  const d = verdict.digest
  const hasArch = (d.archDecisions?.length ?? 0) > 0
  return (
    <div className="card">
      <div className="who">
        <span className="avatar b">R</span>
        <b>Review verdict</b>
        <time>
          <LocalDateTime value={verdict.postedAt} />
        </time>
      </div>

      <div className="digest-section">
        <h4>What this PR does</h4>
        <p>
          <T text={d.summary} />
        </p>
      </div>

      {hasArch && (
        <div className="digest-section">
          <h4>Architecture choices</h4>
          {(d.archDecisions ?? []).map((ad: ArchDecision, i: number) => (
            <div className="arch-decision" key={i}>
              <p>
                <T text={ad.decision ?? ''} />
              </p>
              <dl>
                {ad.rejectedAlternative && (
                  <>
                    <dt>not chosen</dt>
                    <dd>
                      <T text={ad.rejectedAlternative} />
                    </dd>
                  </>
                )}
                {ad.conventionConformance && (
                  <>
                    <dt>conformance</dt>
                    <dd>
                      <T text={ad.conventionConformance} />
                    </dd>
                  </>
                )}
              </dl>
            </div>
          ))}
        </div>
      )}

      {(d.stackRisks || verdict.blastRadius.length > 0 || d.unverifiedLimits) && (
        <div className="digest-section">
          <h4>Risks to the stack</h4>
          {verdict.blastRadius.length > 0 && (
            <div className="btnrow" style={{ marginBottom: 6 }}>
              {verdict.blastRadius.map((tag) => (
                <span className="chip neutral" key={tag}>
                  <span className="dot" />
                  {tag.replace('_', ' ')}
                </span>
              ))}
            </div>
          )}
          {d.stackRisks && (
            <p>
              <T text={d.stackRisks} />
            </p>
          )}
          {d.unverifiedLimits && (
            <p style={{ marginTop: 6, color: 'var(--muted)' }}>
              Not verified: <T text={d.unverifiedLimits} />
            </p>
          )}
        </div>
      )}

      <div className="digest-section">
        <h4>Description adequacy</h4>
        <div className="btnrow">
          <span className={`chip ${descriptionAdequacyTone(d.descriptionAdequacy)}`}>
            <span className="dot" />
            {d.descriptionAdequacy}
          </span>
          <span style={{ color: 'var(--muted)', fontSize: 'var(--text-body)' }}>
            <T text={d.adequacyExplanation} />
          </span>
        </div>
      </div>

      {d.contestedPoints && (
        <div className="digest-section">
          <h4>Contested points</h4>
          <p>
            <T text={d.contestedPoints} />
          </p>
        </div>
      )}

      <div className="verdict-foot">
        <span className="lock">⛨ posted via server-side verdict tool</span>
        <span>· files changed: {verdict.filesChanged} (self-reported, display only)</span>
        {verdict.reviewPath && <span>· {verdict.reviewPath} path</span>}
      </div>
    </div>
  )
}

/**
 * SuggestedFix renders a finding's suggested fix in a <pre>, as text. A fix
 * written as a diff is marked as the mockups mark one (decision 65): each
 * line that adds or removes code carries a 3px bar in its gutter and its
 * sign in --ok or --crit, the code in ink, never a tinted line; a file
 * header, a hunk header or a context line carries no mark, and a fix that
 * is not a diff renders as before.
 */
export function SuggestedFix({ text }: { text: string }) {
  const lines = text.split('\n')
  if (lines.length > 1 && lines[lines.length - 1] === '') lines.pop()
  // A file header is the "--- a" line followed by its "+++ b" line.
  const header = (i: number) => (lines[i].startsWith('--- ') && lines[i + 1]?.startsWith('+++ ')) || (lines[i].startsWith('+++ ') && lines[i - 1]?.startsWith('--- '))
  const mark = (i: number) => (header(i) ? null : lines[i].startsWith('+') ? 'add' : lines[i].startsWith('-') ? 'del' : null)
  if (!lines.some((_, i) => mark(i) !== null)) return <pre className="snippet">{text}</pre>
  return (
    <pre className="snippet diff">
      {lines.map((line, i) => {
        const kind = mark(i)
        return kind === null ? (
          <span key={i} className="dl">
            {line || ' '}
          </span>
        ) : (
          <span key={i} className={`dl ${kind}`}>
            <b>{line[0]}</b>
            {line.slice(1)}
          </span>
        )
      })}
    </pre>
  )
}

/**
 * RepairNote says how wide a finding's fix must be, in the posted comment's
 * words (technical plan §26.1, mockups decision 83): every place the same
 * cause shows, with the search that finds them, or the approach itself. When
 * it is the server that asks for a rethink (rethinkAfter), it names the
 * defect class that came back, the finding it came back after and the head
 * that finding's fix reached, and what the review had said. The locator, the
 * path and the identity are shown as text.
 */
function RepairNote({ finding, scope, earlier }: { finding: ReviewReadoutFinding; scope: string; earlier?: ReviewReadoutFinding }) {
  const locator = finding.repairLocator ? <code>{truncateForDisplay(finding.repairLocator, 512)}</code> : null
  const after = finding.rethinkAfter
  const said = finding.reportedRepairScope
  return (
    <p style={{ color: 'var(--muted)', fontSize: 'var(--text-label)' }}>
      {scope === 'pattern' && (
        <>
          Repair every place the same cause shows
          {locator ? <>: {locator}</> : '.'}
        </>
      )}
      {scope === 'rethink' && 'Repair: rethink the approach, not this place.'}
      {scope !== 'pattern' && scope !== 'rethink' && (
        <>
          Repair: <T text={scope} />.
        </>
      )}
      {scope === 'rethink' && after && (
        <>
          {' '}
          Its class{finding.defectClass && <>, {<T text={defectClassLabel(finding.defectClass)} />},</>} came back after finding <code>{after.identityHash.slice(0, 12)}</code>
          {earlier && (
            <>
              {' '}
              (<code>{truncateForDisplay(earlier.filePath, 512)}</code>)
            </>
          )}{' '}
          was fixed{after.headSha ? <> at <code>{after.headSha.slice(0, 7)}</code></> : ' (head not recorded)'}
          {said && (
            <>
              ; the review said <T text={said} />
            </>
          )}
          {said === 'pattern' && locator ? <>: {locator}</> : '.'}
        </>
      )}
    </p>
  )
}

export function FindingCard({
  finding,
  earlier,
  canAct,
  sessionId,
  lead = false,
}: {
  finding: ReviewReadoutFinding
  /** earlier is the finding rethinkAfter names, from the same readout. */
  earlier?: ReviewReadoutFinding
  canAct: boolean
  sessionId: string
  /** lead is the list's first open finding: the only one whose action is the filled primary button (mockups decision 65: one filled button per area). */
  lead?: boolean
}) {
  const queryClient = useQueryClient()
  const [rebutting, setRebutting] = useState(false)
  const [rebuttalText, setRebuttalText] = useState('')

  const rebutMutation = useMutation({
    mutationFn: () => rebutReviewFinding(sessionId, finding.identityHash, { rebuttalText }),
    onSuccess: () => {
      setRebutting(false)
      setRebuttalText('')
      void queryClient.invalidateQueries({ queryKey: reviewQueryKeys.readout(sessionId) })
    },
  })
  const applyMutation = useMutation({
    mutationFn: () => applySuggestion(sessionId, finding.identityHash),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: reviewQueryKeys.readout(sessionId) }),
  })

  const actionable = finding.status === 'open'
  // §26.6's amendment: a counter-review addition is marked as such, and
  // one the server could not count as checked is marked unverified, with
  // the server's reason. Every other finding renders as before.
  const addition = finding.source === 'counter_review'
  const unverified = isUnverifiedAddition(finding)
  // §26.1: what the finding holds, from the server's standing (mockups
  // decision 72). A could-not-read finding names what the reviewer could
  // not read; a person, not the author, decides it.
  const standingChip = findingStandingChip(finding)
  const couldNotRead = finding.standing === 'could_not_read' ? (finding.couldNotRead ?? null) : null
  // §26.1: how wide the fix must be (mockups decision 83).
  const repairScope = askedRepairScope(finding)
  const locLine = finding.startLine > 0 ? `${finding.startLine}${finding.endLine > finding.startLine ? `-${finding.endLine}` : ''}` : finding.line !== null && finding.line !== undefined ? String(finding.line) : null

  return (
    <div className={`card finding${finding.severity === 'high' ? ' high' : ''}`}>
      <div className="who">
        <b>
          <T text={finding.description.length > 80 ? `${finding.description.slice(0, 80)}…` : finding.description} />
        </b>
        <span className={`chip ${finding.severity === 'high' ? 'crit' : finding.severity === 'medium' ? 'warn' : 'ok'}`} style={{ marginLeft: 'auto' }}>
          <span className="dot" />
          {finding.severity}
        </span>
        <span className={`chip ${findingStatusTone(finding.status)}`} style={{ marginLeft: 6 }}>
          <span className="dot" />
          {findingStatusText(finding)}
        </span>
        {standingChip && (
          <span className={`chip ${standingChip.tone}`} style={{ marginLeft: 6 }}>
            <span className="dot" />
            {standingChip.text}
          </span>
        )}
        {addition && (
          <span className={`chip ${unverified ? 'warn' : 'neutral'}`} style={{ marginLeft: 6 }}>
            <span className="dot" />
            {unverified ? 'unverified addition' : 'counter-review addition, checked'}
          </span>
        )}
        {repairScope === 'rethink' && (
          <span className="chip warn" style={{ marginLeft: 6 }}>
            <span className="dot" />
            rethink
          </span>
        )}
      </div>
      <span className="loc">
        <T text={finding.filePath} />
        {locLine ? `:${locLine}` : ''}
        {finding.startLine === 0 && ' · position unresolved'}
        {finding.defectClass && (
          <>
            {' · '}
            <T text={defectClassLabel(finding.defectClass)} />
          </>
        )}
      </span>
      <p>
        <T text={finding.description} />
      </p>
      {couldNotRead && (
        <p style={{ color: 'var(--muted)', fontSize: 'var(--text-label)' }}>
          Rests on <code>{truncateForDisplay(couldNotRead.reference, 512)}</code> ({couldNotReadKindLabel(couldNotRead.kind)}), which the reviewer could not read: a person decides, not the author.
        </p>
      )}
      {unverified && <p style={{ color: 'var(--muted)', fontSize: 'var(--text-label)' }}>Added by the counter-review and not fact-checked: {additionCheckReason(finding.additionCheck)}.</p>}
      {repairScope && <RepairNote finding={finding} scope={repairScope} earlier={earlier} />}
      {finding.suggestedFix && <SuggestedFix text={truncateForDisplay(finding.suggestedFix, 8000)} />}
      {finding.status === 'rebutted' && finding.rebuttalText && (
        <p style={{ color: 'var(--muted)', fontSize: 'var(--text-label)' }}>
          rebuttal: <T text={finding.rebuttalText} />
        </p>
      )}

      {canAct && actionable && !rebutting && (
        <div className="btnrow">
          <button type="button" className={lead ? 'btn primary' : 'btn'} disabled={applyMutation.isPending || !finding.suggestedFix} onClick={() => applyMutation.mutate()}>
            {applyMutation.isPending ? 'Applying…' : 'Apply suggestion'}
          </button>
          <button type="button" className="btn" onClick={() => setRebutting(true)}>
            Dismiss with rebuttal
          </button>
        </div>
      )}
      {canAct && rebutting && (
        <div className="btnrow" style={{ flexDirection: 'column', alignItems: 'stretch' }}>
          <textarea
            className="btn"
            style={{ resize: 'vertical', minHeight: 60, textAlign: 'left' }}
            placeholder="Why is this not a real issue?"
            value={rebuttalText}
            onChange={(e) => setRebuttalText(e.target.value)}
          />
          <div className="btnrow">
            <button type="button" className="btn primary" disabled={rebutMutation.isPending || rebuttalText.trim().length === 0} onClick={() => rebutMutation.mutate()}>
              {rebutMutation.isPending ? 'Submitting…' : 'Submit rebuttal'}
            </button>
            <button type="button" className="btn" onClick={() => setRebutting(false)}>
              Cancel
            </button>
          </div>
        </div>
      )}
      {(rebutMutation.isError || applyMutation.isError) && (
        <p className="sidebar-notice" role="alert">
          That action failed. Try again.
        </p>
      )}
    </div>
  )
}

/**
 * FindingsAppendix is the collapsed findings appendix. §26.6's amendment:
 * counter-review additions the server could not count as checked are
 * counted apart -- never in the total or the blocking count -- and listed
 * apart, after the other findings, mirroring the posted comment.
 * defaultOpen renders it expanded (collapsed by default).
 */
export function FindingsAppendix({ findings, canAct, sessionId, defaultOpen = false }: { findings: ReviewReadoutFinding[]; canAct: boolean; sessionId: string; defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen)
  if (findings.length === 0) {
    return <p className="rail-empty">No findings have ever been posted for this PR.</p>
  }
  const listed = findings.filter((f) => !isUnverifiedAddition(f))
  const unverified = findings.filter((f) => isUnverifiedAddition(f))
  // §26.1: "N blocking" counts the author's findings by their standing,
  // never by their status; a finding a person decides is counted apart.
  const blockingCount = listed.filter(holdsForAuthor).length
  const forPersonCount = listed.filter((f) => f.standing === 'could_not_read').length
  const leadHash = listed.find((f) => f.status === 'open')?.identityHash
  const earlierOf = (f: ReviewReadoutFinding) => (f.rethinkAfter ? findings.find((e) => e.identityHash === f.rethinkAfter?.identityHash) : undefined)
  return (
    <div className="turn-block">
      <button type="button" className="appendix-toggle" onClick={() => setOpen((v) => !v)} aria-expanded={open}>
        {open ? '▾' : '▸'} Findings ({listed.length} total{blockingCount > 0 ? `, ${blockingCount} blocking` : ''}{forPersonCount > 0 ? `, ${forPersonCount} for a person` : ''}){unverified.length > 0 ? ` · ${unverified.length} unverified, counted apart` : ''}
      </button>
      {open && (
        <div className="timeline" style={{ padding: 0, marginTop: 10 }}>
          {listed.map((f) => (
            <FindingCard key={f.identityHash} finding={f} earlier={earlierOf(f)} canAct={canAct} sessionId={sessionId} lead={f.identityHash === leadHash} />
          ))}
          {unverified.length > 0 && (
            <>
              <h3>Unverified -- added by the counter-review and not fact-checked ({unverified.length})</h3>
              {unverified.map((f) => (
                <FindingCard key={f.identityHash} finding={f} earlier={earlierOf(f)} canAct={canAct} sessionId={sessionId} />
              ))}
            </>
          )}
        </div>
      )}
    </div>
  )
}

/**
 * PrGitHubLink builds an "Open PR on GitHub"-style link from repoFullName/
 * prNumber -- server-resolved fields, never raw review-content text, but
 * still passed through urlSafety.ts's isSafeHref before ever becoming an
 * href (this view's own top comment: "the ONE href this view ever
 * constructs from review content"). Exported for direct render-safety
 * testing (mirrors DigestSections/FindingCard's own precedent): a hostile
 * repoFullName (e.g. one somehow containing a `javascript:`-shaped
 * segment) must degrade to the plain-text fallback below, never an
 * anchor. label defaults to "Open PR on GitHub" (every pre-existing call
 * site's own unchanged behavior); SentinelAutoFixPanel below overrides it
 * to name the FIX pr distinctly from the origin PR this whole view is
 * already about.
 */
export function PrGitHubLink({ repoFullName, prNumber, label = 'Open PR on GitHub' }: { repoFullName: string; prNumber: number; label?: string }) {
  const href = `https://github.com/${repoFullName}/pull/${prNumber}`
  if (!isSafeHref(href)) {
    return <span className="sub">PR link unavailable</span>
  }
  return (
    <a className="btn" href={href} target="_blank" rel="noreferrer noopener" style={{ textAlign: 'center', textDecoration: 'none' }}>
      {label}
    </a>
  )
}

/**
 * ReviewSessionPanel is §12.2 item 2's own "coalesced-mention/session-
 * reuse info" gap (mockups.html's own "Review session" rail panel,
 * decision 10: "trigger: @mention x2 -> coalesced" / "session: reused
 * (same PR)"). Only trigger/session are rendered -- the mockup's own
 * adjacent "model"/"diff" rows name facts this readout has no field for
 * at all (no per-turn model id or diff-prefetch flag on ReviewReadout),
 * so this panel renders exactly what is real rather than a fabricated
 * pair of rows alongside them.
 */
export function ReviewSessionPanel({ sessionReuse }: { sessionReuse: ReviewReadoutSessionReuse }) {
  const reused = sessionReuse.mentionCount > 1
  return (
    <div>
      <h3>Review session</h3>
      <dl className="kv">
        <dt>trigger</dt>
        <dd>{reused ? `@mention ×${sessionReuse.mentionCount} → coalesced` : 'single @mention'}</dd>
        <dt>session</dt>
        <dd>{reused ? 'reused (same PR)' : 'new'}</dd>
      </dl>
    </div>
  )
}

/**
 * SentinelAutoFixPanel is §12.2 item 2's own "sentinel auto-fix PR link
 * with its merge-gated state" gap (§17). Renders nothing at all when no
 * sentinel-fix was ever triggered for this PR (sentinelFix null) -- an
 * honest absence, never an empty panel. mockups.html names this gap in
 * §12.2's own inventory text but draws no screenshot state for it; this
 * panel derives its layout from the SAME kv/chip/link component patterns
 * every other rail panel on this screen already establishes (§12's own
 * "derive an undrawn state from the established design system" rule)
 * rather than inventing a new visual idiom.
 */
export function SentinelAutoFixPanel({ sentinelFix, repoFullName }: { sentinelFix: SentinelFix | null; repoFullName: string }) {
  if (sentinelFix === null) return null
  return (
    <div>
      <h3>Sentinel auto-fix</h3>
      <dl className="kv">
        <dt>status</dt>
        <dd>
          <span className={`chip ${sentinelFixTone(sentinelFix.status)}`}>
            <span className="dot" />
            {sentinelFixLabel(sentinelFix.status)}
          </span>
        </dd>
      </dl>
      {sentinelFix.fixPrNumber !== null && (
        <div className="btnrow" style={{ marginTop: 6 }}>
          <PrGitHubLink repoFullName={repoFullName} prNumber={sentinelFix.fixPrNumber} label="View fix PR on GitHub" />
        </div>
      )}
    </div>
  )
}

/**
 * HandoffReadinessCard is §12.2 item 2's own "handoff-readiness display"
 * gap (§14.4) -- mirrors mockups.html's own "Handoff-readiness sentinel"
 * timeline card (avatar + area/status table + verdict-foot), scoped to
 * THIS review's own PR (the mockup's own example instead narrates a
 * DIFFERENT, related PR as a cross-PR notification -- this readout has no
 * data about any PR other than the one it is already about, so this card
 * reports only what is real for THIS one). Renders nothing when this PR's
 * session was never a scoped-Environment prototype (handoffReadiness
 * null).
 */
export function HandoffReadinessCard({ handoffReadiness }: { handoffReadiness: HandoffReadiness | null }) {
  if (handoffReadiness === null) return null
  return (
    <div className="card">
      <div className="who">
        <span className="avatar b">R</span>
        <b>Handoff-readiness sentinel</b>
        <span className="chip neutral" style={{ marginLeft: 8 }}>
          <span className="dot" />
          handoff
        </span>
        <time>{formatRelativeTime(handoffReadiness.flaggedAt)} ago</time>
      </div>
      <dl className="kv">
        <dt>contract drift</dt>
        <dd>
          <span className={`chip ${handoffReadiness.contractDriftFlagged ? 'warn' : 'ok'}`}>
            <span className="dot" />
            {handoffReadiness.contractDriftFlagged ? 'drifted' : 'none'}
          </span>
        </dd>
        <dt>backend TODOs</dt>
        <dd>
          <span className={`chip ${handoffReadiness.todoCount > 0 ? 'warn' : 'ok'}`}>
            <span className="dot" />
            {handoffReadiness.todoCount > 0 ? `${handoffReadiness.todoCount} found` : 'none'}
          </span>
        </dd>
      </dl>
      <div className="verdict-foot">
        <span className="lock">⛨ posted via the handoff-sentinel notifier</span>
      </div>
    </div>
  )
}

/**
 * SentinelsPanel is the rail's sentinel summary. hasUnsourcedFinding says
 * some published finding has no recorded source (§26.6's amendment): the
 * second-run row then never claims that no addition was published.
 */
export function SentinelsPanel({ verdict, visualQa, hasUnsourcedFinding = false }: { verdict: ReviewReadoutVerdict | null; visualQa: string | null; hasUnsourcedFinding?: boolean }) {
  return (
    <div>
      <h3>Sentinels</h3>
      <dl className="kv">
        <dt>coverage</dt>
        <dd>
          <span className={`chip ${verdict?.testsCoverage === 'adequate' ? 'ok' : verdict?.testsCoverage === 'insufficient' ? 'crit' : 'neutral'}`}>
            <span className="dot" />
            {verdict?.testsCoverage ?? 'not reviewed yet'}
          </span>
        </dd>
        <dt>doc drift</dt>
        <dd>
          <span className={`chip ${verdict?.docsDrift === 'found' ? 'warn' : verdict?.docsDrift === 'none' ? 'ok' : 'neutral'}`}>
            <span className="dot" />
            {verdict?.docsDrift ?? 'not reviewed yet'}
          </span>
        </dd>
        {/* visual QA (§12.2 item 2's own gap): read live from this PR's
            own "visual-qa:" GitHub label -- a human applies it, Narvi
            never computes it. Null means either no such label exists yet,
            or the live label fetch itself degraded (reviewreadout.go's
            own doc comment) -- the two are indistinguishable here, same
            as prTitle's own identical degrade. */}
        <dt>visual QA</dt>
        <dd>
          {visualQa !== null ? (
            <span className={`chip ${visualQaTone(visualQa)}`}>
              <span className="dot" />
              <T text={visualQa} />
            </span>
          ) : (
            <span className="chip neutral">
              <span className="dot" />
              not set
            </span>
          )}
        </dd>
        <dt>fact check</dt>
        <dd>{verdict?.factCheck ?? '—'}</dd>
        <dt>counter-review</dt>
        <dd>{verdict?.counterReview ?? '—'}</dd>
        {/* §26.6's amendment: the second fact-check run, over what the
            counter-review added -- the reviewer's report beside the
            server's resolution, apart from the first run above. */}
        <dt>fact check (additions)</dt>
        <dd>{additionsRunSummary(verdict, hasUnsourcedFinding)}</dd>
      </dl>
    </div>
  )
}

function HistoryPanel({ history }: { history: ReviewVerdictHistoryEntry[] }) {
  if (history.length === 0) return null
  return (
    <div>
      <h3>History</h3>
      <ul className="transitions">
        {history
          .slice()
          .reverse()
          .map((h, i) => (
            <li key={`${h.headSha}-${h.postedAt}`} className={i === history.length - 1 ? `now tone-${riskTone(h.riskLevel) === 'crit' ? 'crit' : riskTone(h.riskLevel) === 'warn' ? 'warn' : ''}` : ''}>
              <b>{h.riskLevel} risk</b> · {shippableLabel(h.shippable)} · <LocalDateTime value={h.postedAt} />
            </li>
          ))}
      </ul>
    </div>
  )
}

function FalsePositivePatternsPanel({ repoFullName }: { repoFullName: string }) {
  const [expanded, setExpanded] = useState(false)
  const queryClient = useQueryClient()
  const [owner, repo] = repoFullName.split('/')
  const patternsQuery = useQuery({
    queryKey: falsePositivePatternQueryKeys.list(repoFullName),
    queryFn: ({ signal }) => listFalsePositivePatterns(owner ?? '', repo ?? '', signal),
    enabled: expanded && Boolean(owner) && Boolean(repo),
  })
  const retireMutation = useMutation({
    mutationFn: (patternId: string) => retireFalsePositivePattern(owner ?? '', repo ?? '', patternId),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: falsePositivePatternQueryKeys.list(repoFullName) }),
  })

  return (
    <div>
      <h3>False-positive patterns</h3>
      <button type="button" className="btn" onClick={() => setExpanded((v) => !v)}>
        {expanded ? 'Hide' : 'View patterns for this repo'}
      </button>
      {expanded && patternsQuery.isPending && <p className="rail-empty">Loading…</p>}
      {expanded && patternsQuery.isSuccess && patternsQuery.data.patterns.length === 0 && <p className="rail-empty">No taught patterns yet.</p>}
      {expanded &&
        patternsQuery.isSuccess &&
        patternsQuery.data.patterns.map((p) => (
          <div key={p.id} className={`fp-pattern-row${p.retiredAt ? ' retired' : ''}`}>
            <span className="reason">
              <T text={p.reason} /> · hit {p.hitCount}×{p.retiredAt ? ' · retired' : ''}
            </span>
            {!p.retiredAt && (
              <button type="button" className="btn" disabled={retireMutation.isPending} onClick={() => retireMutation.mutate(p.id)}>
                Retire
              </button>
            )}
          </div>
        ))}
    </div>
  )
}

export function CodeReviewView({ sessionId }: { sessionId: string }) {
  const meQuery = useQuery(meQueryOptions)
  const canAct = isMaintainerPlus(meQuery.data?.role)

  const readoutQuery = useQuery({
    queryKey: reviewQueryKeys.readout(sessionId),
    queryFn: ({ signal }) => getReviewReadout(sessionId, signal),
  })

  // A re-run is a new turn: marked and read back on the session, as every action on it is (useSessionActions).
  const retriggerMutation = useRetriggerReview(sessionId)

  if (readoutQuery.isPending) {
    return (
      <div className="session-state" aria-live="polite">
        <p>Loading review…</p>
      </div>
    )
  }
  if (readoutQuery.isError) {
    return (
      <div className="session-state" role="alert">
        <p>Couldn't load this review. This session may not have an associated pull request.</p>
      </div>
    )
  }

  const readout = readoutQuery.data
  const verdict = readout.latestVerdict ?? null
  // The four gap fields (§12.2 item 2) are all optional on the wire --
  // absent (undefined) whenever the underlying row/label/fetch genuinely
  // has nothing to report, per each field's own doc comment in
  // dtos.schema.json. Normalized to null once, here, mirroring verdict's
  // own line above, so every render site below can use a single "is this
  // present" check instead of juggling undefined and null separately.
  const visualQa = readout.visualQa ?? null
  const sentinelFix = readout.sentinelFix ?? null
  const handoffReadiness = readout.handoffReadiness ?? null

  return (
    <div className="app two">
      <section className="main">
        <header className="sess-head">
          <Link to="/session/$sessionId" params={{ sessionId }} className="repo" style={{ textDecoration: 'none' }}>
            ← Session
          </Link>
          <span className="title">
            Review · PR #{readout.prNumber}
            {readout.prTitle ? ` — ${readout.prTitle}` : ''}
          </span>
          <span className="repo">{readout.repoFullName}</span>
          {readout.epistemicOutcome && (
            <span className="heads-up" title="The authoring session's own epistemic self-check flagged something worth a second look">
              ⚑ Heads-up ({readout.epistemicOutcome})
            </span>
          )}
          <span className="spacer" />
          {/* session reuse (§12.2 item 2's own gap) rides the SAME "cost"
              slot the mockup's own header uses ("review session · reused
              ×2") -- shown only when this PR's own claim was genuinely
              reused (a solo @mention says nothing new here, mirroring
              PresenceIndicator's own "only show when there is something
              notable" precedent, SessionHeader.tsx). */}
          {readout.sessionReuse.mentionCount > 1 && <span className="cost">review session · reused ×{readout.sessionReuse.mentionCount}</span>}
          {/* §26.1 item 1: the class and the risk, each with what it
              says about the verdict -- the server's blockers under the
              class, the reviewer's why-line beside the risk. */}
          {verdict && <VerdictHeader verdict={verdict} />}
        </header>

        <div className="timeline">
          {!verdict && (
            <div className="card">
              <p>No verdict has been posted for this PR yet.</p>
            </div>
          )}
          {verdict && <DigestSections verdict={verdict} />}
          <HandoffReadinessCard handoffReadiness={handoffReadiness} />
          <FindingsAppendix findings={readout.findings} canAct={canAct} sessionId={sessionId} />
        </div>
      </section>

      <aside className="rail" aria-label="Review details">
        <ReviewSessionPanel sessionReuse={readout.sessionReuse} />
        <SentinelAutoFixPanel sentinelFix={sentinelFix} repoFullName={readout.repoFullName} />
        <SentinelsPanel verdict={verdict} visualQa={visualQa} hasUnsourcedFinding={readout.findings.some((f) => !f.source)} />
        <div>
          <h3>Actions</h3>
          <div className="btnrow" style={{ flexDirection: 'column', alignItems: 'stretch' }}>
            {canAct && (
              <button type="button" className="btn" disabled={retriggerMutation.isPending} onClick={() => retriggerMutation.mutate()}>
                {retriggerMutation.isPending ? 'Re-running…' : 'Re-run review'}
              </button>
            )}
            <PrGitHubLink repoFullName={readout.repoFullName} prNumber={readout.prNumber} />
          </div>
          {retriggerMutation.isError && (
            <p className="sidebar-notice" role="alert">
              Re-run failed. Try again.
            </p>
          )}
        </div>
        <HistoryPanel history={readout.history} />
        {canAct && <FalsePositivePatternsPanel repoFullName={readout.repoFullName} />}
      </aside>
    </div>
  )
}

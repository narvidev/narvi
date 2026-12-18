// DecisionInboxView.tsx -- §16's own decision-inbox home view (decisions
// 32-34): "the home screen routes attention -- it doesn't monitor
// activity." A queue of pending decisions addressed to the signed-in
// user, sectioned by kind (ready_to_merge/needs_review/awaiting_approval/
// needs_attention), each row carrying its action inline.
//
// # The read model's own honest-state distinctions, and why this view
// # never collapses them
//
// GET /api/decision-inbox draws several real distinctions this view
// preserves rather than flattening into one generic "loading"/"empty":
//   - items is ALREADY ranked server-side (§16.1: decision cost then age)
//     -- this view renders that order as-is inside each section, never
//     re-sorting.
//   - scmAsOf==null && !scmFetchFailed means no GitHub identity is linked
//     -- a legitimate, non-degraded state -- distinct from scmFetchFailed
//     (a real but incomplete/degraded PR read), which is itself distinct
//     from carrying BOTH (a partial-but-real fetch: ListDecisionInboxResponse.
//     scmFetchFailed's own doc comment is explicit these two are NOT
//     mutually exclusive). ScmStatusBanner below renders all three
//     differently, and never presents scmAsOf as live truth -- only ever
//     "as of N ago".
//   - decisionLatencyComputed==false means "no data in the window", never
//     rendered identically to a real, computed zero-second median.
//   - needs_attention is decided inside decisioninbox.Build itself: an
//     administrator gets every row, and anyone else only the held
//     automations they created (technical plan §45.3, heldModelId) -- this
//     view does not re-filter it. The section shows for an administrator
//     always, and for anyone else as soon as the server sent it a row: a
//     member whose automation is held must see why it no longer launches.
//     It deliberately never renders an empty "Needs attention · 0" section
//     for a non-admin, which would misleadingly imply "nothing needs
//     attention" for a category that caller sees only in part.
//
// # Rendering safety
//
// item.title (a PR/plan/session/automation title), repoFullName,
// provenanceRepoFullName/provenancePattern (a CODEOWNERS pattern),
// failureReason, artifactSummary, lastError, outboxKind (DecisionInboxRow,
// the `dead-lettered · ${item.outboxKind}` text -- T7, round 4,
// adversarial review: rendered since this view's own outbox section
// existed, but never named here until this fix), acceptanceJustification
// (the accepting maintainer+'s own free-text justification, §21.1b --
// round 3, finding R8, adversarial review: added when this field started
// being rendered, round 2, but this accounting was never updated to name
// it), and acceptanceMergeBlockedReason (a short, SERVER-composed reason
// string, round 3, finding R1 -- never itself free text a THIRD party
// authors, but rendered through the identical T path anyway, since
// nothing here distinguishes "server-composed" from "third-party" at the
// render call site) are ALL third-party or model-influenced free text (a
// PR title is GitHub-author-controlled; a CODEOWNERS pattern is a
// repo-author-controlled string; failureReason/lastError can echo
// arbitrary upstream error text) -- every one of them renders through the
// plain-text T component below (truncateForDisplay, mirroring
// AutomationsView.tsx's own AutomationRow / MembersPanel.tsx's own
// MemberRow precedent exactly), never dangerouslySetInnerHTML.
// acceptedBy is a raw user id (a UUID string), never resolved to a
// display name -- mirrors restdtos.Plan.decidedBy/PlanModeView.tsx's own
// identical precedent, rendered through T anyway for consistency with
// every other field on this row, though it carries no injection risk of
// its own.
// mutation.error.message (T7, round 4, adversarial review: the four
// `{mutation.error instanceof ApiError ? <T text={mutation.error.
// message} /> : ...}` renders inside MergeButton/ApprovePlanButton/
// ResumeSessionButton/ResumeAutomationButton below) is the ONE class of
// string on this row that is not a wire field at all -- ApiError.message
// (api/http.ts) is server-composed error text from a REST response body,
// arbitrary in length and content the same way any of the fields above
// are, and already went through T (mirrors every field above); this
// accounting simply never named it, twice (round 3's own version of this
// list already omitted it).
// htmlUrl is the ONLY field that ever becomes an href, and only after
// isSafeHref (urlSafety.ts) accepts it -- mirrors SessionRail.tsx's own
// ArtifactRow precedent, including its identical "link unavailable"
// fallback text for a rejected URL.
//
// The unmet merge criteria (technical plan §21.2) add two more, each through
// T: UnmetCriteriaLine's labels, which carry MergeCriterion.subject (a
// required check's name, repository-controlled) and, for a criterion or a
// kind this bundle does not know, MergeCriterion.reason, whose tooltip is
// MergeCriterion.reason bounded by truncateForDisplay; and MergeRefusal's
// lines, MergeCriterion.reason read from ApiError.body (refusedCriteria).
//
// The autonomy freeze (technical plan §40.2) adds four more, each through
// T: AutonomyFreezeBanner's freeze.reason (an administrator's free text)
// and freeze.frozenByDisplayName (a user-chosen name), and
// HeldWorkflowAdvancesSection's advance.sessionTitle and
// advance.workflowName (a session's and a workflow definition's names,
// both user-authored).
//
// This list is audited against the code, not the other way around: T7
// (round 4, adversarial review) found it DRIFTED from DecisionInboxRow/
// MergeButton/ApprovePlanButton/ResumeSessionButton/ResumeAutomationButton
// TWICE already (outboxKind, mutation.error.message) -- an accounting
// that is itself incomplete verifies nothing. Anyone adding a new
// server-composed or third-party string render below must add it here IN
// THE SAME CHANGE, named by symbol (never paraphrased), or this list
// drifts a third time.
import { useMemo, useState, type ReactNode } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'

import type { AutonomyFreeze, DecisionInboxHeldWorkflowAdvance, DecisionInboxItem, DismissedFinding } from '@narvi/contracts/rest-dtos'

import { approvePlan, createTurn, listDecisionInbox, mergePullRequest, resumeAutomation } from '../api/endpoints'
import { ApiError } from '../api/http'
import { automationQueryKeys, decisionInboxQueryKeys, planQueryKeys, repoAnalyticsQueryKeys, sessionListQueryKeys, sessionQueryKeys } from '../api/queryKeys'
import { meQueryOptions } from '../auth/session'
import { AUTO_PAUSE_THRESHOLD } from './automationFormat'
import {
  canMergeDecisionInboxItem,
  canMergeIfRequiredChecksPass,
  canMergeNamingDismissed,
  dismissedMergeButtonText,
  canMergeViaAcceptance,
  formatAgeSeconds,
  formatDecisionLatencySeconds,
  hasAcceptedOverride,
  heldInboxText,
  isHeldAutomation,
  prChipData,
  provenanceText,
  refusalLines,
  refusedCriteria,
  releaseChipData,
  rowKeyFor,
  rowKind,
  SECTION_ORDER,
  sectionBlurb,
  sectionTitle,
  unmetCriteriaLine,
} from './decisionInboxFormat'
import { frozenByText, heldAdvancesCountText, heldAgoText } from './autonomyFreezeFormat'
import { formatRelativeTime } from './relativeTime'
import { RESUME_EXPLANATION, RESUME_PROMPT } from './resume'
import { sessionActionCallbacks, withinTimeout } from './useSessionReads'
import { truncateForDisplay } from './textSafety'
import { cutReason, type FrameCut } from './tokenCut'
import { isSafeHref } from './urlSafety'
import { LocalDateTime } from './Timestamp'

const MAX_FIELD_CHARS = 500

// A stable, empty, reused array -- see DecisionInboxView's own "items"
// derivation below for why this must be a single shared reference rather
// than a fresh `[]` literal on every render.
const EMPTY_ITEMS: DecisionInboxItem[] = []
const EMPTY_HELD: DecisionInboxHeldWorkflowAdvance[] = []

function T({ text }: { text: string }) {
  return <>{truncateForDisplay(text, MAX_FIELD_CHARS)}</>
}

/** OpenOnGitHubLink is the ONE href this view builds from PR-adjacent content -- htmlUrl comes straight from GitHub (never Narvi-authored) and is validated by isSafeHref before ever becoming a real anchor, mirroring SessionRail.tsx's own ArtifactRow precedent, including its "link unavailable" fallback. */
function OpenOnGitHubLink({ htmlUrl }: { htmlUrl: string | null }) {
  if (htmlUrl === null || !isSafeHref(htmlUrl)) {
    return <span className="qwhy">link unavailable</span>
  }
  return (
    <a className="btn" href={htmlUrl} target="_blank" rel="noreferrer noopener" style={{ textDecoration: 'none' }}>
      Open on GitHub ↗
    </a>
  )
}

/**
 * OpenReviewLink navigates into Narvi's own code-review screen for the
 * review session sessionId names -- ONLY ever rendered when the server
 * has already resolved a real session id for THIS exact PR
 * (DecisionInboxItem.sessionId's own doc comment), so this never links to
 * a screen that 400s at click time. A PR Narvi has never reviewed still
 * falls back to OpenOnGitHubLink instead (see DecisionInboxRow below) --
 * the honest "stays external" outcome for a row this client cannot offer
 * a working in-app action for.
 */
function OpenReviewLink({ sessionId }: { sessionId: string }) {
  return (
    <Link to="/session/$sessionId/review" params={{ sessionId }} className="btn" style={{ textDecoration: 'none' }}>
      Open review →
    </Link>
  )
}

/** OpenReleaseReviewLink is OpenReviewLink's own release-cut sibling, linking into the release-review screen instead -- same "only ever rendered with a real, server-resolved session id" guarantee. */
function OpenReleaseReviewLink({ sessionId }: { sessionId: string }) {
  return (
    <Link to="/session/$sessionId/release-review" params={{ sessionId }} className="btn" style={{ textDecoration: 'none' }}>
      Open release review →
    </Link>
  )
}

function PrChips({ item }: { item: DecisionInboxItem }) {
  return (
    <>
      {prChipData(item).map((chip) => (
        <span key={chip.text} className={`chip ${chip.tone}`}>
          <span className="dot" />
          {chip.text}
        </span>
      ))}
    </>
  )
}

/**
 * UnmetCriteriaLine is a pull-request row's one muted line of what remains
 * before a merge (technical plan §21.2, mockups decision 64): the labels of
 * unmetCriteriaLine, a kind's joined by ", " and the kinds by " · ", each
 * with the server's sentence as its tooltip. Nothing renders when the row
 * lists nothing or carries no list, so a ready row keeps its height.
 */
export function UnmetCriteriaLine({ item }: { item: DecisionInboxItem }) {
  const line = unmetCriteriaLine(item)
  if (line.length === 0) return null
  return (
    <span className="qwhy">
      <span>
        {line.map((group, g) => (
          <span key={g}>
            {g > 0 && ' · '}
            {group.map((entry, e) => (
              <span key={e}>
                {e > 0 && ', '}
                <span title={truncateForDisplay(entry.reason, MAX_FIELD_CHARS)}>
                  <T text={entry.label} />
                </span>
              </span>
            ))}
          </span>
        ))}
      </span>
    </span>
  )
}

/**
 * MergeRefusal is what a failed Merge says under its buttons. A refusal
 * that carries the merge criteria (the 409's unmetCriteria) lists every one
 * that refused, a line each, in the row's kind order; any other failure,
 * or a server that predates the list, shows the error text as before.
 */
export function MergeRefusal({ error }: { error: unknown }) {
  if (!(error instanceof ApiError)) return <>Merge failed. Try again.</>
  const lines = refusalLines(refusedCriteria(error.body))
  if (lines === null) return <T text={error.message} />
  return (
    <>
      <span>Not merged. What remains:</span>
      {lines.map((line, i) => (
        <span key={i}>
          <T text={line} />
        </span>
      ))}
    </>
  )
}

function ReleaseChips({ item }: { item: DecisionInboxItem }) {
  return (
    <>
      {releaseChipData(item).map((chip) => (
        <span key={chip.text} className={`chip ${chip.tone}`}>
          <span className="dot" />
          {chip.text}
        </span>
      ))}
    </>
  )
}

/**
 * MergeButton -- decision 33: "auto-approved still means human-merged".
 * One click reveals an inline confirm step (never a bare, immediately-
 * destructive click); the actual POST fires only from "Confirm merge".
 * canMerge is this view's own CLIENT-SIDE affordance gate (viewer role
 * sees the queue read-only, §16.2) -- the real gate is server-side
 * (RevalidateForMerge, decisioninbox.go), re-checked unconditionally at
 * click time regardless of what this component decided to render.
 * hasChangesRequested pre-disables the button with an explanation (never
 * hasApprovingReview, which is display-only -- DecisionInboxItem.
 * hasChangesRequested's own doc comment is explicit this is the field a
 * client gates on). A refused click lists under the buttons every criterion
 * that refused it (MergeRefusal), in place of the one error sentence.
 */
/**
 * DismissedMergeDialog is the confirmation a Merge opens on a row with
 * dismissed findings (technical plan §26.1, mockups decision 80): each
 * dismissed finding -- its file, its text, the rebuttal and who made it --
 * and one button that merges naming every one. Every string from the server
 * goes through T: reviewer text, a person's rebuttal, a display name.
 */
function DismissedMergeDialog({
  findings,
  lead,
  pending,
  onConfirm,
  onCancel,
  children,
}: {
  findings: readonly DismissedFinding[]
  lead: boolean
  pending: boolean
  onConfirm: () => void
  onCancel: () => void
  children?: ReactNode
}) {
  const n = findings.length
  return (
    <div className="dialog dismissed" role="dialog" aria-label={`Merge past ${n} dismissed finding${n === 1 ? '' : 's'}?`}>
      <div className="dlg-head">
        <b>{`Merge past ${n} dismissed finding${n === 1 ? '' : 's'}?`}</b>
        <span className="chip warn">
          <span className="dot" />
          auto-merge held
        </span>
      </div>
      <p className="ph">A person rebutted each of them; nothing showed the defect gone. The auto-merge worker never merges this pull request: you merge it by naming them.</p>
      <ul className="dlg-list">
        {findings.map((d) => (
          <li key={d.identityHash}>
            <code>
              <T text={d.filePath} />
            </code>{' '}
            <T text={d.description} />
            <span className="dlg-note">
              {'rebutted by '}
              <T text={d.rebuttedByName ?? 'an unrecorded author'} />
              {d.rebuttalText !== null ? ': ' : ''}
              {d.rebuttalText !== null && <T text={d.rebuttalText} />}
            </span>
          </li>
        ))}
      </ul>
      <div className="btnrow">
        <button type="button" className="btn" disabled={pending} onClick={onCancel}>
          Cancel
        </button>
        <button type="button" className={lead ? 'btn primary' : 'btn'} disabled={pending} onClick={onConfirm}>
          {pending ? 'Merging…' : dismissedMergeButtonText(n)}
        </button>
      </div>
      {children}
    </div>
  )
}

function MergeButton({ item, canMerge, lead }: { item: DecisionInboxItem; canMerge: boolean; lead: boolean }) {
  const [confirming, setConfirming] = useState(false)
  const queryClient = useQueryClient()
  // §26.1: a row's dismissed findings are named back on the click, once a
  // person confirmed each in the dialog below.
  const dismissed = item.dismissedFindings ?? []
  const mutation = useMutation({
    mutationFn: () =>
      mergePullRequest({
        repoFullName: item.repoFullName ?? '',
        prNumber: item.prNumber ?? 0,
        ...(dismissed.length > 0 ? { dismissedFindings: dismissed.map((d) => d.identityHash) } : {}),
      }),
    // A refused merge re-reads the inbox: a finding rebutted while the
    // confirmation was open shows on the row, and the next confirmation
    // names it (§26.1).
    onError: () => {
      void queryClient.invalidateQueries({ queryKey: decisionInboxQueryKeys.list() })
    },
    onSuccess: () => {
      setConfirming(false)
      void queryClient.invalidateQueries({ queryKey: decisionInboxQueryKeys.list() })
      // A successful merge also records a confirmed/overridden §21.2 stage
      // 2 outcome server-side (appreviewverdict.RecordConfirmed,
      // decisioninbox.go's own MergePullRequest) -- the repo's own
      // review-risk analytics (contradiction-rate) read model just
      // changed too.
      if (item.repoFullName !== null) {
        void queryClient.invalidateQueries({ queryKey: repoAnalyticsQueryKeys.reviewAnalytics(item.repoFullName) })
      }
    },
  })

  if (!canMerge) {
    return (
      <span className="qwhy" title="Viewers see the decision queue read-only and cannot merge.">
        read-only
      </span>
    )
  }

  const blockedByChangesRequested = item.hasChangesRequested === true

  if (confirming && dismissed.length > 0) {
    return (
      <DismissedMergeDialog findings={dismissed} lead={lead} pending={mutation.isPending} onConfirm={() => mutation.mutate()} onCancel={() => setConfirming(false)}>
        {mutation.isError && (
          <span className="qwhy" role="alert" style={{ paddingLeft: 0, flexDirection: 'column', alignItems: 'flex-start' }}>
            <MergeRefusal error={mutation.error} />
          </span>
        )}
      </DismissedMergeDialog>
    )
  }

  if (confirming) {
    return (
      <span className="btnrow" style={{ gap: 6, flex: 'none' }}>
        <button type="button" className={lead ? 'btn primary' : 'btn'} disabled={mutation.isPending} onClick={() => mutation.mutate()}>
          {mutation.isPending ? 'Merging…' : 'Confirm merge'}
        </button>
        <button type="button" className="btn" disabled={mutation.isPending} onClick={() => setConfirming(false)}>
          Cancel
        </button>
        {mutation.isError && (
          <span className="qwhy" role="alert" style={{ flexBasis: '100%', paddingLeft: 0, flexDirection: 'column', alignItems: 'flex-start' }}>
            <MergeRefusal error={mutation.error} />
          </span>
        )}
      </span>
    )
  }

  return (
    <button
      type="button"
      className={lead ? 'btn primary' : 'btn'}
      disabled={blockedByChangesRequested}
      title={blockedByChangesRequested ? 'A reviewer requested changes on this pull request -- merge is blocked until that is resolved.' : undefined}
      onClick={() => setConfirming(true)}
    >
      Merge
    </button>
  )
}

function ApprovePlanButton({ sessionId, planId, lead }: { sessionId: string; planId: string; lead: boolean }) {
  const queryClient = useQueryClient()
  const mutation = useMutation({
    mutationFn: () => withinTimeout((signal) => approvePlan(sessionId, planId, signal)),
    // Marked and read back on the session, as every action on it is (useSessionReads).
    ...sessionActionCallbacks(queryClient, sessionId),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: planQueryKeys.list(sessionId) })
      void queryClient.invalidateQueries({ queryKey: decisionInboxQueryKeys.list() })
    },
  })
  return (
    <span className="btnrow" style={{ gap: 6, flex: 'none' }}>
      <button type="button" className={lead ? 'btn primary' : 'btn'} disabled={mutation.isPending} onClick={() => mutation.mutate()}>
        {mutation.isPending ? 'Approving…' : 'Approve & build'}
      </button>
      <Link to="/session/$sessionId/plan" params={{ sessionId }} className="btn" style={{ textDecoration: 'none' }}>
        Open
      </Link>
      {mutation.isError && (
        <span className="qwhy" role="alert" style={{ flexBasis: '100%', paddingLeft: 0 }}>
          {mutation.error instanceof ApiError ? <T text={mutation.error.message} /> : 'Approval failed. Try again.'}
        </span>
      )}
    </span>
  )
}

/**
 * CutPlanNotice takes ApprovePlanButton's place for a plan whose text was
 * cut on its way from the sandbox (planCutKept/planCutTotal, technical plan
 * §6.1): the server refuses that approval, so the row gives the reason
 * instead of "Approve & build", and keeps Open, where Request changes and
 * Reject are.
 */
function CutPlanNotice({ sessionId, cut }: { sessionId: string; cut: FrameCut }) {
  return (
    <span className="btnrow" style={{ gap: 6, flex: 'none' }}>
      <span className="cut-reason" role="note">
        <T text={cutReason(cut)} />
      </span>
      <Link to="/session/$sessionId/plan" params={{ sessionId }} className="btn" style={{ textDecoration: 'none' }}>
        Open
      </Link>
    </span>
  )
}

/** ResumeSessionButton sends the exact same createTurn call the failed turn's card's "Resume turn" action does (RESUME_PROMPT, from resume.ts rather than a second, drifting copy). */
function ResumeSessionButton({ sessionId, lead }: { sessionId: string; lead: boolean }) {
  const queryClient = useQueryClient()
  const mutation = useMutation({
    mutationFn: () => withinTimeout((signal) => createTurn(sessionId, { prompt: RESUME_PROMPT, modelId: null, effort: null, planMode: false }, signal)),
    ...sessionActionCallbacks(queryClient, sessionId),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: sessionQueryKeys.detail(sessionId) })
      void queryClient.invalidateQueries({ queryKey: sessionListQueryKeys.list('mine') })
      void queryClient.invalidateQueries({ queryKey: sessionListQueryKeys.list('all') })
      void queryClient.invalidateQueries({ queryKey: decisionInboxQueryKeys.list() })
    },
  })
  return (
    <span className="btnrow" style={{ gap: 6, flex: 'none' }}>
      <button type="button" className={lead ? 'btn primary' : 'btn'} disabled={mutation.isPending} onClick={() => mutation.mutate()}>
        {mutation.isPending ? 'Resuming…' : 'Resume'}
      </button>
      {mutation.isError && (
        <span className="qwhy" role="alert" style={{ flexBasis: '100%', paddingLeft: 0 }}>
          {mutation.error instanceof ApiError ? <T text={mutation.error.message} /> : 'Resume failed. Try again.'}
        </span>
      )}
    </span>
  )
}

function ResumeAutomationButton({ automationId, lead }: { automationId: string; lead: boolean }) {
  const queryClient = useQueryClient()
  const mutation = useMutation({
    mutationFn: () => resumeAutomation(automationId),
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: automationQueryKeys.list({}) })
      void queryClient.invalidateQueries({ queryKey: decisionInboxQueryKeys.list() })
    },
  })
  return (
    <span className="btnrow" style={{ gap: 6, flex: 'none' }}>
      <button type="button" className={lead ? 'btn primary' : 'btn'} disabled={mutation.isPending} onClick={() => mutation.mutate()}>
        {mutation.isPending ? 'Resuming…' : 'Resume'}
      </button>
      {mutation.isError && (
        <span className="qwhy" role="alert" style={{ flexBasis: '100%', paddingLeft: 0 }}>
          {mutation.error instanceof ApiError ? <T text={mutation.error.message} /> : 'Resume failed. Try again.'}
        </span>
      )}
    </span>
  )
}

/**
 * DecisionInboxRow renders one row -- exported for direct render-safety
 * testing (mirrors AutomationsView.tsx's own AutomationRow / MembersPanel.
 * tsx's own MemberRow precedent exactly). rowKind (decisionInboxFormat.ts)
 * decides which action/chip set applies -- see this file's own top doc
 * comment for the full field-provenance/rendering-safety accounting.
 */
/**
 * lead marks the queue's first row: the only one whose action is the filled
 * primary button. In a list the rows take secondary buttons, and only the
 * list's first item may carry its action filled (mockups decision 65: one
 * filled button per area).
 */
export function DecisionInboxRow({ item, canMerge, lead = false }: { item: DecisionInboxItem; canMerge: boolean; lead?: boolean }) {
  const kind = rowKind(item)
  const why = provenanceText(item)
  const held = isHeldAutomation(item)

  return (
    <div className="qrow">
      <span className="qkind">{kind}</span>
      <span className="qt">
        <T text={item.title} />
      </span>

      {(kind === 'pr' || kind === 'handoff') && <PrChips item={item} />}
      {kind === 'release' && <ReleaseChips item={item} />}
      {kind === 'plan' && (
        <span className="chip warn">
          <span className="dot" />
          awaiting approval
        </span>
      )}
      {kind === 'session' && (
        <span className="chip crit">
          <span className="dot" />
          {item.failureReason ? <T text={`failed · ${item.failureReason}`} /> : 'failed'}
        </span>
      )}
      {kind === 'automation' && !held && (
        <span className="chip neutral">
          <span className="dot" />
          auto-paused
        </span>
      )}
      {held && (
        <span className="chip warn">
          <span className="dot" />
          held · model not active
        </span>
      )}
      {kind === 'outbox' && (
        <span className="chip crit">
          <span className="dot" />
          {item.outboxKind ? <T text={`dead-lettered · ${item.outboxKind}`} /> : 'dead-lettered'}
        </span>
      )}

      {/*
        `stale` is the server's own flag and it is past tense: DecisionInboxItem.stale
        is "true once age exceeds the configured staleness threshold" (§16.1's >48h,
        configurable). This read "going stale", which says the opposite -- that the
        item is approaching a threshold it has in fact already crossed. On a triage
        queue that is the difference between acting now and leaving it another day.
        The threshold itself is never recomputed here; the flag is taken as given.
      */}
      <span className={item.stale ? 'qage stale' : 'qage'} title={item.stale ? 'Older than the staleness threshold' : undefined}>
        {formatAgeSeconds(item.ageSeconds)}
        {item.stale ? ' — stale' : ''}
      </span>

      {/*
        finding F5 (adversarial review): an accepted-but-engine-refused PR
        (§21.1b) still classifies needs_review, DELIBERATELY (see
        hasAcceptedOverride's own doc comment, decisionInboxFormat.ts, for
        why the aggregate stays acceptance-blind) -- but that must never
        mean the ONLY way to act on it is the raw API a maintainer cannot
        reach from this screen. The Merge endpoint's own server-side gate
        (RevalidateForMerge) already honors an applicable acceptance
        regardless of which row kind this client thinks it is looking at
        (MergeButton's own doc comment: "the real gate is server-side...
        re-checked unconditionally at click time"), so offering it here is
        never unsafe -- it was simply never OFFERED before this fix.

        Round 3, finding R1 (adversarial review, corrected): this used to
        gate on hasAcceptedOverride(item) alone -- "an acceptance row
        exists" -- which rendered an enabled Merge button on a PR the
        server refuses UNCONDITIONALLY (an open review finding, changes
        requested...), since an acceptance row existing says nothing about
        whether it actually unblocks anything. canMergeViaAcceptance
        (decisionInboxFormat.ts) is the fix: this client never infers
        mergeability itself, it reads the SERVER's own answer
        (acceptanceMergeable, computed by re-running the real eligibility
        engine WITH the acceptance applied). See the "why not" text a few
        lines down for what a maintainer sees INSTEAD of the button on a
        row this still refuses.
      */}
      {/*
        canMergeIfRequiredChecksPass (technical plan §21.2): with GitHub
        outbound off the inbox reads no base's required checks, so a row
        that meets everything else stays needs_review -- and still offers
        Merge, with a line saying the click reads those checks itself. The
        server's own answer, like acceptanceMergeable; the Merge endpoint
        refuses, naming the check, when one is unmet.
      */}
      {/*
        canMergeNamingDismissed (technical plan §26.1): a row whose only
        refusing criterion is dismissed_findings offers Merge, which opens
        the confirmation listing each dismissed finding; the click names
        them, and the server re-checks everything.
      */}
      {(item.kind === 'ready_to_merge' ||
        (kind === 'pr' && item.kind === 'needs_review' && (canMergeViaAcceptance(item) || canMergeIfRequiredChecksPass(item) || canMergeNamingDismissed(item)))) && (
        <MergeButton item={item} canMerge={canMerge} lead={lead} />
      )}
      {kind === 'pr' && item.kind === 'needs_review' && !canMergeViaAcceptance(item) && canMergeIfRequiredChecksPass(item) && (
        <span className="qwhy" title="GitHub outbound is off, so this inbox does not read the checks the base branch requires">
          required checks are read when you merge
        </span>
      )}
      {/*
        The "if not, why" half of finding R1: a row WITH an acceptance
        that still does not unblock Merge (canMergeViaAcceptance false)
        must not simply render nothing where the button would have been
        -- that reads as "no acceptance was ever granted", the exact
        confusion the "accepted override" chip above already exists to
        dispel. acceptanceMergeBlockedReason is the server's own honest
        reason (Item.AcceptanceMergeBlockedReason's own doc comment,
        server-side); through T like every other untrusted string on this
        row.

        `kind === 'handoff'` (T6, round 4, adversarial review) joins the
        `kind === 'pr' && item.kind === 'needs_review'` half above --
        aggregate.go's own isHandoffPR branch now computes a real,
        non-empty AcceptanceMergeBlockedReason whenever this row carries
        an acceptance (mirroring RevalidateForMerge's own unconditional
        handoff refusal), and a handoff row never offers a Merge button
        at all (see the button's own condition a few lines up), so this
        is the ONLY place a maintainer+ can see WHY an acceptance they
        already granted still does nothing here.

        `kind === 'release'` (round-5 finding V4) joins the same two:
        aggregate.go's own isReleaseCut branch now ALSO computes a real,
        non-empty AcceptanceMergeBlockedReason whenever a release-cut row
        carries an acceptance, explaining that §15's manifest check is a
        separate gate an acceptance has no effect on. Before this fix
        that field was left uncomputed for this row kind specifically, so
        a release-cut row's own real, wire-carried acceptance rendered
        NOTHING anywhere on this screen -- no chip (releaseChipData's own
        matching fix), no justification, no accepter, no blocked reason
        -- indistinguishable from "no acceptance was ever granted".

        `!= null` (T5, round 4, adversarial review, corrected: was
        `!== null`) -- acceptanceMergeBlockedReason carries
        `omitempty,omitzero` server-side (restdtos.DecisionInboxItem), so
        an EMPTY reason (any acceptanceMergeable=false path that leaves
        the reason uncomputed) is OMITTED from the JSON entirely, arriving
        here as `undefined`, never `null`. `!== null` alone does not
        exclude `undefined` (`undefined !== null` is `true` in JS), so the
        OLD guard let this block through with `item.
        acceptanceMergeBlockedReason` itself `undefined`, rendering the
        literal text "Still blocked: undefined" -- a real string, not a
        crash, which is exactly why no test caught it. `!= null` (loose
        equality, an established idiom in this codebase -- costRollup.ts)
        excludes BOTH.
      */}
      {((kind === 'pr' && item.kind === 'needs_review') || kind === 'handoff' || kind === 'release') &&
        hasAcceptedOverride(item) &&
        !canMergeViaAcceptance(item) &&
        !(kind === 'pr' && canMergeIfRequiredChecksPass(item)) &&
        item.acceptanceMergeBlockedReason != null && (
          <span className="qwhy" title="This acceptance does not currently unblock a merge">
            <T text={`Still blocked: ${item.acceptanceMergeBlockedReason}`} />
          </span>
        )}
      {/*
        Open review links into Narvi's own code-review screen, but ONLY
        when the server has already resolved a real review session for
        THIS exact PR (item.sessionId's own doc comment) -- a PR Narvi has
        never been mentioned on falls back to the external GitHub link
        instead, exactly like before this row could ever carry a session
        id at all. This never offers an action that fails: the id, when
        present, always names a session GetReviewReadout can actually
        serve.
      */}
      {kind === 'pr' &&
        item.kind === 'needs_review' &&
        (item.sessionId !== null ? <OpenReviewLink sessionId={item.sessionId} /> : <OpenOnGitHubLink htmlUrl={item.htmlUrl} />)}
      {kind === 'release' &&
        (item.sessionId !== null ? <OpenReleaseReviewLink sessionId={item.sessionId} /> : <OpenOnGitHubLink htmlUrl={item.htmlUrl} />)}
      {kind === 'handoff' && <OpenOnGitHubLink htmlUrl={item.htmlUrl} />}
      {kind === 'plan' &&
        item.sessionId !== null &&
        item.planId !== null &&
        (item.planCutKept !== null && item.planCutTotal !== null ? (
          <CutPlanNotice sessionId={item.sessionId} cut={{ kept: item.planCutKept, total: item.planCutTotal }} />
        ) : (
          <ApprovePlanButton sessionId={item.sessionId} planId={item.planId} lead={lead} />
        ))}
      {kind === 'session' && item.sessionId !== null && <ResumeSessionButton sessionId={item.sessionId} lead={lead} />}
      {kind === 'automation' && !held && item.automationId !== null && <ResumeAutomationButton automationId={item.automationId} lead={lead} />}
      {held && (
        <Link to="/settings" search={{ tab: 'models' }} className="btn" style={{ textDecoration: 'none' }}>
          Settings › Models →
        </Link>
      )}

      {/*
        Through T like every other untrusted string on this row, not a bare
        interpolation: `why` is built from provenanceRepoFullName and
        provenancePattern, and a CODEOWNERS pattern is repository content, not
        something this platform validates. React escapes it either way, so the
        injection half was never at risk -- but the bound was, and the bound is
        what textSafety.ts exists for. This line was the one field named in
        this file's own rendering-safety accounting that did not actually go
        through it.
      */}
      {why !== null && (
        <span className="qwhy">
          <T text={why} />
        </span>
      )}
      {/*
        What remains before a merge, under the provenance line (owner's
        decision 18, mockups decision 64). An ordinary pull-request row
        only: a handoff or a release cut lists its exclusion alone, which
        its kind tag already says.
      */}
      {kind === 'pr' && <UnmetCriteriaLine item={item} />}
      {/*
        finding F5 (adversarial review): the accepting maintainer+'s own
        free-text justification (§21.1b: "carries author, justification")
        is untrusted, human-authored content -- through T like every other
        such string on this row (`why` immediately above, item.title),
        never a bare interpolation. Rendered only alongside the "accepted
        override" chip (prChipData), i.e. exactly when acceptanceId is
        set -- acceptanceJustification's own nullability already mirrors
        that same gate server-side (DecisionInboxItem.acceptanceJustification's
        own doc comment).

        Round 3, finding R7 (adversarial review): round 2 added
        acceptedBy/acceptedAt to the wire (Item.AcceptedByUserID's own doc
        comment: "the missing 'by whom'") but nothing here ever rendered
        either -- this line still read as anonymous and undated, the
        exact gap that addition claimed to close. acceptedBy renders
        through T like every other string on this row, never resolved to
        a display name: mirrors this codebase's own established
        precedent for a raw user-id wire field on a sibling DTO
        (restdtos.Plan.decidedBy/PlanModeView.tsx, restdtos.
        WorkflowStepRun.decidedBy/WorkflowRunsView.tsx's own StepRunCard)
        -- neither resolves the id to a name either; a future surface
        that DOES resolve user ids to display names should update all
        three together, never just this one. acceptedAt mirrors
        WorkflowRunsView.tsx's own identical
        `new Date(stepRun.decidedAt).toLocaleString()` formatting.
        acceptedBy is independently nullable from acceptanceJustification
        (Item.AcceptedByUserID's own doc comment: the accepting user's
        row can be deleted after the fact, ON DELETE SET NULL) so it gets
        its own null check, never assumed present just because
        acceptanceJustification is.

        `kind === 'handoff'` (T6, round 4, adversarial review) joins
        `kind === 'pr'` -- acceptanceJustification/acceptedBy/acceptedAt
        are populated server-side UNCONDITIONALLY for any row carrying an
        acceptance (buildPROpenItem sets them ahead of, and independently
        of, Kind classification, aggregate.go), so a handoff row already
        carried this data on the wire -- this view simply never rendered
        it. Before this fix, a handoff row's own "accepted override" chip
        (prChipData, rendered for `kind === 'pr' || kind === 'handoff'`
        already) had nothing beneath it explaining who accepted, why, or
        when -- a bare chip a maintainer+ could not act on or understand.

        `kind === 'release'` (round-5 finding V4) joins the same two, for
        the identical reason: acceptanceJustification/acceptedBy/
        acceptedAt were ALREADY on the wire, unconditionally, for a
        release-cut row carrying an acceptance -- this view was simply
        never told to look for `kind === 'release'` here, so that data
        rendered nowhere at all (the "accepted override" chip above,
        releaseChipData, closes the other half of this same gap).
      */}
      {(kind === 'pr' || kind === 'handoff' || kind === 'release') && hasAcceptedOverride(item) && item.acceptanceJustification !== null && (
        <span className="qwhy">
          <T text={`Accepted despite refusal: ${item.acceptanceJustification}`} />
          {item.acceptedBy !== null && (
            <>
              {' — by '}
              <T text={item.acceptedBy} />
            </>
          )}
          {item.acceptedAt !== null && (
            <>
              {' · '}
              <LocalDateTime value={item.acceptedAt} />
            </>
          )}
        </span>
      )}
      {kind === 'session' && (
        <span className="qwhy">
          {/*
            Not "your conversation". A failed session's row reaches an
            administrator alone, and those rows are system-wide:
            buildAttentionItems calls SessionStore.ListFailed, whose query
            carries no per-user filter at all ("an admin's own ops-triage
            view is system-wide, not narrowed to sessions they personally
            created"). The wire row has no owner
            field, so the client cannot know whose session this is -- and the
            usual reader of this string is an admin looking at someone else's.
            The resume semantics below are true regardless of owner, which is
            the part worth saying.
          */}
          {RESUME_EXPLANATION}
        </span>
      )}
      {held && (
        <span className="qwhy">
          <T text={heldInboxText(item)} />
        </span>
      )}
      {kind === 'automation' && !held && (
        <span className="qwhy">
          Auto-paused after {AUTO_PAUSE_THRESHOLD} consecutive failed invocations.{item.artifactSummary && ' '}
          {item.artifactSummary && <T text={item.artifactSummary} />}
        </span>
      )}
      {kind === 'outbox' && <span className="qwhy">{item.lastError ? <T text={item.lastError} /> : 'No error detail recorded.'}</span>}
    </div>
  )
}

function Section({ kind, items, canMerge, leadKey }: { kind: DecisionInboxItem['kind']; items: DecisionInboxItem[]; canMerge: boolean; leadKey: string | undefined }) {
  return (
    <div>
      <div className="qhead">
        <h4>{sectionTitle(kind)}</h4>
        <span className="qcount">
          {items.length} · {sectionBlurb(kind)}
        </span>
      </div>
      {items.length > 0 ? (
        <div className="qrows">
          {items.map((item) => (
            <DecisionInboxRow key={rowKeyFor(item)} item={item} canMerge={canMerge} lead={rowKeyFor(item) === leadKey} />
          ))}
        </div>
      ) : (
        <p className="rail-empty">Nothing here right now.</p>
      )}
    </div>
  )
}

/**
 * ScmStatusBanner -- §16.2's own three-way SCM state, rendered as three
 * genuinely different messages (never collapsed): no GitHub linked (a
 * legitimate empty state), a real but degraded/incomplete PR read (a
 * distinct, explicit warning, never silently presented as a complete
 * queue), and the two carried TOGETHER (a partial-but-real fetch --
 * ListDecisionInboxResponse.scmFetchFailed's own doc comment: "NOT
 * mutually exclusive"). scmAsOf is only ever shown as a staleness
 * marker ("as of N ago"), never as live truth.
 */
export function ScmStatusBanner({ scmAsOf, scmFetchFailed }: { scmAsOf: string | null; scmFetchFailed: boolean }) {
  if (scmFetchFailed) {
    return (
      <div className="sync-banner sync-banner-warn" role="status">
        Temporarily unable to load your pull requests — try again shortly.
        {scmAsOf !== null && ` Pull-request rows shown are as of ${formatRelativeTime(scmAsOf)} ago and may be incomplete.`}
      </div>
    )
  }
  if (scmAsOf !== null) {
    return (
      <div className="sync-banner" role="status">
        Pull requests as of {formatRelativeTime(scmAsOf)} ago.
      </div>
    )
  }
  return (
    <div className="sync-banner" role="status">
      No GitHub account linked — pull-request items won't appear here.
    </div>
  )
}

/**
 * RequiredChecksNotReadNotice -- ListDecisionInboxResponse.requiredChecksNotRead
 * (technical plan §21.2): with this deployment's GitHub outbound off, the
 * inbox reads no base branch's required checks, so no pull request is shown
 * ready to merge; a row that meets everything else still offers Merge
 * (canMergeIfRequiredChecksPass), and the click reads them. A
 * configuration, stable across loads, not a failure: a plain notice, never
 * ScmStatusBanner's "temporarily unable" warning.
 */
export function RequiredChecksNotReadNotice({ requiredChecksNotRead }: { requiredChecksNotRead: boolean }) {
  if (!requiredChecksNotRead) {
    return null
  }
  return (
    <div className="sync-banner" role="status">
      No pull request is shown ready to merge here: this deployment&apos;s GitHub outbound is off, so the inbox does not read the checks base branches
      require. Merge is still offered on a pull request that meets everything else: your merge reads its base branch&apos;s required checks with your own
      GitHub account, and is refused, naming the check, if one is not met.
    </div>
  )
}

/**
 * AutonomyFreezeBanner -- technical plan §40.2: while autonomy is frozen,
 * every role's inbox shows this one banner, naming when, by whom and why,
 * and that a person's own actions still work. It shows no held counts. When
 * the freeze could not be read (ListDecisionInboxResponse.
 * autonomyFreezeUnread) it says so, worded like ScmStatusBanner's own
 * degraded state -- never rendered as "not frozen", which is all
 * autonomyFreeze reads then. Exported for direct render testing
 * (decisionInboxRendering.test.tsx).
 */
export function AutonomyFreezeBanner({ freeze, unread }: { freeze: AutonomyFreeze | undefined; unread: boolean | undefined }) {
  if (unread === true) {
    return (
      <div className="sync-banner sync-banner-warn" role="status">
        Temporarily unable to read whether autonomy is frozen — try again shortly. Every automatic action reads the freeze itself before it starts.
      </div>
    )
  }
  // undefined: a replica that predates the freeze's fields answered, in a
  // rolling deploy -- it knows no freeze, so there is nothing to show.
  if (freeze === undefined || !freeze.frozen) {
    return null
  }
  return (
    <div className="sync-banner sync-banner-warn" role="status">
      Autonomy is frozen since {freeze.frozenAt ? <LocalDateTime value={freeze.frozenAt} /> : 'an unknown time'} by{' '}
      <T text={frozenByText(freeze)} />: <T text={freeze.reason ?? ''} />. Nothing automatic starts: no
      auto-merge, auto-fix, automatic re-review, automation run or workflow advance. Your own actions still work.
    </div>
  )
}

/**
 * HeldWorkflowAdvancesSection lists the workflow runs whose next step the
 * autonomy freeze holds (ListDecisionInboxResponse.heldWorkflowAdvances,
 * technical plan §40.2, §25.9) -- the server lists only those on sessions
 * the caller may decide workflow steps on. Each starts its next step once
 * the freeze lifts; stopping the session drops it instead. Nothing renders
 * when none is held. The list is bounded at 100, oldest first: total, the
 * server's count of every held advance the caller may see, makes a cut list
 * say so.
 */
export function HeldWorkflowAdvancesSection({ held, total }: { held: DecisionInboxHeldWorkflowAdvance[]; total?: number }) {
  if (held.length === 0) {
    return null
  }
  return (
    <div>
      <div className="qhead">
        <h4>Held by the freeze</h4>
        <span className="qcount">{heldAdvancesCountText(held.length, total)}</span>
      </div>
      <div className="qrows">
        {held.map((advance) => (
          <div className="qrow" key={advance.workflowRunId}>
            <span className="qkind">workflow</span>
            <span className="qt">
              <T text={advance.sessionTitle ?? 'untitled session'} />
            </span>
            <span className="chip warn">
              <span className="dot" />
              <T text={`held · ${advance.workflowName}`} />
            </span>
            <span className="qage">{heldAgoText(advance.heldAt)}</span>
            <Link to="/session/$sessionId" params={{ sessionId: advance.sessionId }} className="btn" style={{ textDecoration: 'none' }}>
              Open session →
            </Link>
          </div>
        ))}
      </div>
    </div>
  )
}

export function DecisionInboxView() {
  const meQuery = useQuery(meQueryOptions)
  const [repoFilter, setRepoFilter] = useState('all')

  const inboxQuery = useQuery({
    queryKey: decisionInboxQueryKeys.list(),
    queryFn: ({ signal }) => listDecisionInbox(signal),
    // The home screen is the one view a signed-in user is expected to
    // leave open longest (mockups.html's own decision 32: "the unit of
    // work is a decision, not a session") -- unlike a single session's own
    // WS-pushed live stream, this read model has no push channel at all,
    // so a moderate background refresh (mirrors SessionSidebar.tsx's own
    // 15s precedent for the identical "no live-update mechanism, but stale
    // data actively misleads" reasoning) is the honest middle ground
    // between "never updates" and hammering the endpoint.
    refetchInterval: 30_000,
  })

  // A stable module-level fallback -- `?? []` inline at the call site
  // would allocate a NEW array reference on every render while
  // inboxQuery.data is still undefined (pending/error), which defeats
  // repoOptions' own useMemo below (a changed dependency every render,
  // recomputing for no reason).
  const items = inboxQuery.data?.items ?? EMPTY_ITEMS

  // Repo-only filter (the inbox is inherently user-scoped -- no user
  // filter). Options are derived from the ALREADY-loaded items' own
  // repoFullName set -- there is no repo-enumeration endpoint for a
  // dropdown to populate from (mirrors AnalyticsView.tsx's own free-text
  // repo entry precedent for the identical reason), and every option this
  // produces is one that could plausibly narrow the CURRENT queue instead
  // of an empty guess.
  const repoOptions = useMemo(() => {
    const set = new Set<string>()
    for (const it of items) {
      if (it.repoFullName !== null) set.add(it.repoFullName)
    }
    return Array.from(set).sort()
  }, [items])

  const visibleItems = repoFilter === 'all' ? items : items.filter((it) => it.repoFullName === repoFilter)

  const role = meQuery.data?.role
  const isAdmin = role === 'admin'
  const canMerge = canMergeDecisionInboxItem(role)
  const shownSections = SECTION_ORDER.filter((kind) => kind !== 'needs_attention' || isAdmin || items.some((it) => it.kind === 'needs_attention'))
  // The queue's first row, in the order the sections render it: the only
  // one whose action is filled (DecisionInboxRow's lead).
  const leadItem = shownSections.map((kind) => visibleItems.find((it) => it.kind === kind)).find((it) => it !== undefined)
  const leadKey = leadItem ? rowKeyFor(leadItem) : undefined

  return (
    <div className="app one">
      <section className="main">
        <div className="anav">
          <span style={{ fontWeight: 600, fontSize: 'var(--text-title)', letterSpacing: '-0.01em' }}>Everything waiting on you</span>
          <select className="sel" aria-label="Filter by repo" value={repoFilter} onChange={(e) => setRepoFilter(e.target.value)}>
            <option value="all">All repos</option>
            {repoOptions.map((repo) => (
              <option key={repo} value={repo}>
                <T text={repo} />
              </option>
            ))}
          </select>
          <span style={{ flex: 1 }} />
          {inboxQuery.isSuccess && (
            <span className="cost">
              median time-to-decision ·{' '}
              {inboxQuery.data.decisionLatencyComputed && inboxQuery.data.decisionLatencyMedianSeconds !== null
                ? formatDecisionLatencySeconds(inboxQuery.data.decisionLatencyMedianSeconds)
                : 'not yet computed'}
            </span>
          )}
        </div>

        {inboxQuery.isSuccess && <AutonomyFreezeBanner freeze={inboxQuery.data.autonomyFreeze} unread={inboxQuery.data.autonomyFreezeUnread} />}
        {inboxQuery.isSuccess && <ScmStatusBanner scmAsOf={inboxQuery.data.scmAsOf} scmFetchFailed={inboxQuery.data.scmFetchFailed} />}
        {inboxQuery.isSuccess && <RequiredChecksNotReadNotice requiredChecksNotRead={inboxQuery.data.requiredChecksNotRead} />}

        {inboxQuery.isPending && (
          <div className="session-state" aria-live="polite">
            <p>Loading your queue…</p>
          </div>
        )}
        {inboxQuery.isError && (
          <div className="session-state" role="alert">
            <p>Couldn't load your decision queue.</p>
          </div>
        )}

        {inboxQuery.isSuccess && (
          <div className="inbox">
            <HeldWorkflowAdvancesSection held={inboxQuery.data.heldWorkflowAdvances ?? EMPTY_HELD} total={inboxQuery.data.heldWorkflowAdvancesTotal} />
            {shownSections.map((kind) => (
              <Section key={kind} kind={kind} items={visibleItems.filter((it) => it.kind === kind)} canMerge={canMerge} leadKey={leadKey} />
            ))}
          </div>
        )}
      </section>
    </div>
  )
}

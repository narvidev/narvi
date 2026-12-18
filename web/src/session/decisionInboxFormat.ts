// decisionInboxFormat.ts -- small, pure formatting/mapping helpers for
// DecisionInboxView.tsx, mirroring reviewFormat.ts/automationFormat.ts's
// own "closed-enum -> chip-tone/label mappings, no I/O, no rendering"
// shape. Every function here is a pure function over already-typed
// restdtos.DecisionInboxItem fields -- nothing here calls the network or
// touches the DOM.
import type { DecisionInboxItem, MergeCriterion } from '@narvi/contracts/rest-dtos'

import { inactiveReasonLabel } from './modelsFormat'
import type { ChipTone } from './reviewFormat'

// -- row "kind" tag (mockups.html's own `.qkind` column: pr/handoff/plan/
// session/automation/outbox/release) --
//
// This is DELIBERATELY a different axis from DecisionInboxItem.kind
// (ready_to_merge/needs_review/awaiting_approval/needs_attention, the
// SECTION a row lives in): mockups.html's own decision-inbox demo draws a
// "release" tag inside the needs_review section, alongside ordinary PR
// rows within that SAME kind=needs_review bucket -- distinguishing them
// needs `isRelease`, exactly the way distinguishing a handoff PR from an
// ordinary plan within kind=awaiting_approval needs `isHandoff`.
export type DecisionInboxRowKind = 'pr' | 'handoff' | 'release' | 'plan' | 'session' | 'automation' | 'outbox'

/**
 * rowKind derives the row's own type tag from which ID field the schema's
 * own per-kind field-population contract says is set (DecisionInboxItem's
 * own doc comment: "Only the fields relevant to `kind` are populated") --
 * never from `kind` itself, which cannot distinguish a handoff PR from an
 * ordinary plan within the SAME kind=awaiting_approval bucket (that is
 * exactly what `isHandoff` exists to answer, DecisionInboxItem.isHandoff's
 * own doc comment), nor a release cut from an ordinary PR within the SAME
 * kind=needs_review bucket (`isRelease`'s own identical role).
 */
export function rowKind(item: DecisionInboxItem): DecisionInboxRowKind {
  if (item.isHandoff) return 'handoff'
  if (item.isRelease) return 'release'
  if (item.repoFullName !== null) return 'pr'
  if (item.planId !== null) return 'plan'
  if (item.automationId !== null) return 'automation'
  if (item.outboxId !== null) return 'outbox'
  return 'session'
}

/**
 * provenanceText renders §16.1's own "a first-class field, not a UI
 * nicety" assignment provenance (decision 34: "every row says why it's
 * yours") -- null for any row provenanceKind itself is null on (every
 * plan/session/automation/outbox row, DecisionInboxItem.provenanceKind's
 * own doc comment), rendered as NOTHING by the caller, never a fabricated
 * "unknown".
 */
export function provenanceText(item: Pick<DecisionInboxItem, 'provenanceKind' | 'provenanceRepoFullName' | 'provenancePattern'>): string | null {
  switch (item.provenanceKind) {
    case 'assigned_directly':
      return 'assigned to you directly'
    case 'requested_reviewer':
      return item.provenanceRepoFullName ? `requested reviewer · ${item.provenanceRepoFullName}` : 'requested reviewer'
    case 'codeowners':
      return item.provenancePattern ? `yours via CODEOWNERS · ${item.provenancePattern}` : 'yours via CODEOWNERS'
    default:
      return null
  }
}

// -- risk-label chip (reviewpost.LabelLowRisk/MediumRisk/HighRisk's own
// wire values, "review:low-risk" etc -- verified directly against
// internal/domain/reviewpost/label.go, NOT the bare "low"/"medium"/"high"
// reviewFormat.ts's own riskTone expects for a ReviewReadoutVerdict's
// riskLevel, a structurally different field on a different DTO). --

export function riskLabelTone(riskLabel: string): ChipTone {
  if (riskLabel === 'review:high-risk') return 'crit'
  if (riskLabel === 'review:medium-risk') return 'warn'
  if (riskLabel === 'review:low-risk') return 'ok'
  return 'neutral'
}

/** riskLabelText renders the mockup's own "review: low risk" copy from the wire's "review:low-risk" label -- an unrecognized label (a future GitHub label this client predates) renders verbatim rather than throwing or silently disappearing. */
export function riskLabelText(riskLabel: string): string {
  if (riskLabel === 'review:high-risk') return 'review: high risk'
  if (riskLabel === 'review:medium-risk') return 'review: medium risk'
  if (riskLabel === 'review:low-risk') return 'review: low risk'
  return riskLabel
}

// -- age / decision-latency duration formatting --
//
// Both operate on a raw SECOND COUNT (DecisionInboxItem.ageSeconds,
// ListDecisionInboxResponse.decisionLatencyMedianSeconds), never an ISO
// timestamp -- relativeTime.ts's own formatRelativeTime takes an instant
// and diffs it against `now`, which is the wrong shape for a value the
// server already reduced to a duration.

/** Each age and duration below joins a number and its unit with a no-break space, so one is never broken inside itself (decision 66). */

/** formatAgeSeconds mirrors relativeTime.ts's own coarse "2 min"/"1 h"/"3 d" rounding (mockups.html's own `.qage` column), applied to a duration already in seconds rather than an instant to diff. */
export function formatAgeSeconds(totalSeconds: number): string {
  const seconds = Math.max(0, totalSeconds)
  const minutes = Math.floor(seconds / 60)
  if (minutes < 1) return 'just now'
  if (minutes < 60) return `${minutes}\u00a0min`
  const hours = Math.floor(minutes / 60)
  if (hours < 24) return `${hours}\u00a0h`
  const days = Math.floor(hours / 24)
  return `${days}\u00a0d`
}

/** formatDecisionLatencySeconds renders the header's own median time-to-decision (mockups.html: "median time-to-decision · 3.2 h") -- one decimal place once the unit is hours/days (a coarser "2 min"-style integer would lose exactly the precision this metric exists to show, §16.2: "the human bottleneck, made visible"). Caller-gated on decisionLatencyComputed -- see DecisionInboxView.tsx's own usage. */
export function formatDecisionLatencySeconds(totalSeconds: number): string {
  const seconds = Math.max(0, totalSeconds)
  const minutes = seconds / 60
  if (minutes < 60) return `${Math.round(minutes)}\u00a0min`
  const hours = minutes / 60
  if (hours < 24) return `${hours.toFixed(1)}\u00a0h`
  const days = hours / 24
  return `${days.toFixed(1)}\u00a0d`
}

// -- section labels/blurbs (mockups.html's own `.qhead`/`.qcount`) --

export const SECTION_ORDER: readonly DecisionInboxItem['kind'][] = ['ready_to_merge', 'needs_review', 'awaiting_approval', 'needs_attention']

export function sectionTitle(kind: DecisionInboxItem['kind']): string {
  switch (kind) {
    case 'ready_to_merge':
      return 'Ready to merge'
    case 'needs_review':
      return 'Needs your review'
    case 'awaiting_approval':
      return 'Awaiting your approval'
    case 'needs_attention':
      return 'Needs attention'
  }
}

export function sectionBlurb(kind: DecisionInboxItem['kind']): string {
  switch (kind) {
    case 'ready_to_merge':
      return 'auto-approved by code review, CI green, assigned to you'
    case 'needs_review':
      return 'human judgment required'
    case 'awaiting_approval':
      return 'plans and handoffs you can act on'
    case 'needs_attention':
      return 'recoverable'
  }
}

/** canMergeDecisionInboxItem is this view's own CLIENT-SIDE approximation of the server's real gate (authz.ActionMergePR, decisioninbox.go: "Viewer role sees the queue read-only... cannot merge"). Every ready_to_merge row already means the underlying PR IS assigned to this actor (buildPRItems' own discovery mechanism), so unlike canActOnPlan (planFormat.ts) this needs no ownership check of its own -- role alone decides. The server re-validates CI/approval-state/Authorize independently on every real merge call regardless of what this returns (MergePullRequest's own doc comment) -- this only ever decides whether the button renders. */
export function canMergeDecisionInboxItem(role: string | undefined): boolean {
  return role !== undefined && role !== 'viewer'
}

// -- PR-shaped row chips (ready_to_merge/needs_review, and the handoff
// sub-case of awaiting_approval) --

export interface DecisionInboxChip {
  tone: ChipTone
  text: string
}

/**
 * prChipData builds the mockup's own `.chip` sequence for a PR-shaped row
 * ("review: low risk", "CI green", a findings count, "changes requested")
 * from ONLY the fields DecisionInboxItem actually carries for such a row
 * -- ciGreen/findings/hasChangesRequested are each independently nullable
 * on the wire (set for any PR-shaped row, per each field's own doc
 * comment) and are skipped here rather than rendered as a false "0"/
 * "not green" when genuinely unknown.
 */
export function prChipData(
  item: Pick<DecisionInboxItem, 'riskLabel' | 'findings' | 'unverifiedAdditions' | 'ciGreen' | 'hasChangesRequested' | 'acceptanceId'> &
    Partial<Pick<DecisionInboxItem, 'heldByFreeze' | 'unmetCriteria' | 'couldNotReadFindings'>>,
): DecisionInboxChip[] {
  const chips: DecisionInboxChip[] = []

  const counts = findingCountsText(item)
  if (item.riskLabel) {
    chips.push({ tone: riskLabelTone(item.riskLabel), text: `${riskLabelText(item.riskLabel)}${counts ? ` · ${counts}` : ''}` })
  } else if (counts) {
    chips.push({ tone: 'warn', text: counts })
  }

  // §26.1: the findings chip counts the author's findings (the server's
  // `findings`); a finding resting on what the reviewer could not read
  // waits on a person instead, said beside it (mockups decision 72).
  const forPerson = forPersonText(item)
  if (forPerson) {
    chips.push({ tone: 'warn', text: forPerson })
  }

  const ci = ciChip(item)
  if (ci !== null) {
    chips.push(ci)
  }

  if (item.hasChangesRequested === true) {
    chips.push({ tone: 'crit', text: 'changes requested' })
  }

  // heldByFreeze (technical plan §40.2): auto-merge is armed on this
  // repository and the freeze holds the merge it would make. Only the
  // automatic merge waits -- the row keeps its Merge button.
  if (item.heldByFreeze === true) {
    chips.push({ tone: 'warn', text: HELD_BY_FREEZE_CHIP })
  }

  chips.push(...acceptedOverrideChipData(item))

  return chips
}

/** forPersonText is the "N for a person" chip's text: the row's open findings resting on what the reviewer could not read (DecisionInboxItem.couldNotReadFindings). Empty at 0, and when the count is unknown or absent (a server that predates it). */
export function forPersonText(item: Partial<Pick<DecisionInboxItem, 'couldNotReadFindings'>>): string {
  const n = item.couldNotReadFindings
  if (typeof n !== 'number' || n <= 0) return ''
  return `${n} for a person`
}

/** HELD_BY_FREEZE_CHIP is the held chip's text (prChipData): the automatic merge this row would get is held by the autonomy freeze. */
export const HELD_BY_FREEZE_CHIP = 'held · autonomy frozen'

/**
 * ciChip is a pull-request row's CI chip. It follows the row's `ci` entry
 * (technical plan §21.2, mockups decision 64): "CI running" is muted, since
 * nothing but time is missing; "CI failed" is crit; "CI: no result" and "CI
 * not read" are warn, a person or a retry being what they wait on. A
 * `ci_read` entry alone (a partial read that confirmed no failure) reads
 * "CI not read". With no CI entry, or with a server that predates the list
 * (unmetCriteria absent), or with a kind this bundle does not know, the chip
 * is ciGreen's, as before: "CI green", or "CI not green" when it says
 * nothing more.
 */
function ciChip(item: Pick<DecisionInboxItem, 'ciGreen'> & Partial<Pick<DecisionInboxItem, 'unmetCriteria'>>): DecisionInboxChip | null {
  const list = item.unmetCriteria ?? []
  const ci = list.find((entry) => entry.criterion === 'ci')
  switch (ci?.kind as string | undefined) {
    case 'failed':
      return { tone: 'crit', text: 'CI failed' }
    case 'waiting':
      return { tone: 'neutral', text: 'CI running' }
    case 'needs_person':
      return { tone: 'warn', text: 'CI: no result' }
    case 'unread':
      return { tone: 'warn', text: 'CI not read' }
  }
  if (ci === undefined && list.some((entry) => entry.criterion === 'ci_read')) {
    return { tone: 'warn', text: 'CI not read' }
  }
  if (item.ciGreen === null) return null
  return item.ciGreen ? { tone: 'ok', text: 'CI green' } : { tone: 'crit', text: 'CI not green' }
}

// -- what remains: a pull-request row's unmet merge criteria --
//
// DecisionInboxItem.unmetCriteria (technical plan §21.2) lists every merge
// criterion the pull request does not meet, each with a kind that says what
// it waits on. The row shows them as one muted line under its provenance
// line (owner's decision 18, mockups decision 64): grouped by kind in a
// fixed order, each a short label, the server's sentence its tooltip. The
// criterion and the kind are open enums: a value this bundle does not know
// is shown by its reason, never hidden.

/** UNMET_KIND_ORDER is the order a row groups its entries in: what failed, what only a person changes, what the review holds, what could not be read, and what only time settles. */
export const UNMET_KIND_ORDER: readonly string[] = ['failed', 'needs_person', 'review', 'unread', 'waiting']

/** An entry as a row shows it: its short label, and the server's sentence. */
export interface UnmetCriterionLabel {
  label: string
  reason: string
}

/**
 * unmetCriterionLabel is an entry's short label. The open-findings count is
 * the row's (findings plus unverifiedAdditions: the merge gate counts both),
 * a label without a number when the row has none to give. An entry whose
 * criterion or kind this bundle does not know, or a required check with no
 * name, is labelled by its reason.
 */
export function unmetCriterionLabel(entry: MergeCriterion, counts: Partial<Pick<DecisionInboxItem, 'findings' | 'unverifiedAdditions' | 'couldNotReadFindings' | 'dismissedFindings'>> = {}): string {
  const kind = entry.kind as string
  if (!UNMET_KIND_ORDER.includes(kind)) return entry.reason
  const check = entry.subject ?? ''
  switch (entry.criterion as string) {
    case 'draft':
      return 'draft'
    case 'sentinel_fix_follow_up':
      return 'sentinel fix, merges itself'
    case 'handoff':
      return 'handoff'
    case 'release_cut':
      return 'release cut'
    case 'review_decision':
      return 'review decision not read'
    case 'changes_requested':
      return 'changes requested'
    case 'platform_authored':
      return kind === 'unread' ? 'authorship not read' : 'not authored by a platform session'
    case 'open_findings':
      return kind === 'unread' ? 'open findings not counted' : openFindingsLabel(counts)
    case 'could_not_read_findings':
      return forPersonFindingsLabel(counts)
    case 'dismissed_findings':
      return dismissedFindingsLabel(counts)
    case 'needs_human_label':
      return 'needs-human label'
    case 'verdict_current':
      return kind === 'unread' ? 'verdict freshness not read' : 'verdict not current'
    case 'ci_read':
      return 'CI partly read'
    case 'required_checks_read':
      return 'required checks not read'
    case 'required_check':
      if (check === '') return entry.reason
      if (kind === 'failed') return `required check ${check} failed`
      if (kind === 'waiting') return `required check ${check} running`
      return `required check ${check} unconfirmed`
    case 'ci':
      if (kind === 'failed') return 'CI failed'
      if (kind === 'waiting') return 'CI running'
      if (kind === 'needs_person') return 'CI: no result'
      return 'CI not read'
    case 'shippable':
      return 'not auto-approved'
    case 'diff_size':
      return 'diff over the size limit'
    case 'blast_radius_read':
      return 'sensitive paths not read'
    case 'sensitive_path':
      return 'sensitive path touched'
    default:
      return entry.reason
  }
}

function openFindingsLabel(counts: Partial<Pick<DecisionInboxItem, 'findings' | 'unverifiedAdditions'>>): string {
  if (counts.findings === null || counts.findings === undefined) return 'open findings'
  const open = counts.findings + (counts.unverifiedAdditions ?? 0)
  if (open <= 0) return 'open findings'
  return `${open} open finding${open === 1 ? '' : 's'}`
}

/** forPersonFindingsLabel labels could_not_read_findings: the row's count of findings a person decides, a label without a number when the row has none to give. */
function forPersonFindingsLabel(counts: Partial<Pick<DecisionInboxItem, 'couldNotReadFindings'>>): string {
  const n = counts.couldNotReadFindings
  if (typeof n !== 'number' || n <= 0) return 'findings for a person'
  return `${n} finding${n === 1 ? '' : 's'} for a person`
}

/** dismissedFindingsLabel labels dismissed_findings (technical plan §26.1): the row's count of dismissed findings a person names to merge, a label without a number when the row sent no list. */
function dismissedFindingsLabel(counts: Partial<Pick<DecisionInboxItem, 'dismissedFindings'>>): string {
  const n = counts.dismissedFindings?.length ?? 0
  if (n <= 0) return 'dismissed findings'
  return `${n} dismissed finding${n === 1 ? '' : 's'}`
}

/**
 * canMergeNamingDismissed reads DecisionInboxItem.dismissedMergeable
 * (technical plan §26.1): the server's own answer that every merge
 * criterion refusing the row is dismissed_findings, so a Merge click that
 * names each dismissed finding would merge it. Like canMergeViaAcceptance,
 * this client never infers it: only the server's own true counts, and an
 * absent or null field reads false.
 */
export function canMergeNamingDismissed(item: Partial<Pick<DecisionInboxItem, 'dismissedMergeable'>>): boolean {
  return item.dismissedMergeable === true
}

/** dismissedMergeButtonText is the confirmation's one button (mockups decision 80): it says how many dismissed findings the merge names. */
export function dismissedMergeButtonText(n: number): string {
  return n === 1 ? 'Merge with this finding dismissed' : `Merge with these ${n} findings dismissed`
}

/**
 * groupUnmetCriteria orders entries by UNMET_KIND_ORDER, keeping the
 * server's order within a kind; an entry of a kind this bundle does not
 * know follows them, and the entries an acceptance waived come last, apart:
 * they no longer refuse, but the row still says a person accepted them.
 */
export function groupUnmetCriteria(entries: readonly MergeCriterion[]): { groups: MergeCriterion[][]; waived: MergeCriterion[] } {
  const standing = entries.filter((entry) => !entry.waived)
  const groups = UNMET_KIND_ORDER.map((kind) => standing.filter((entry) => entry.kind === kind))
  groups.push(standing.filter((entry) => !UNMET_KIND_ORDER.includes(entry.kind)))
  return { groups: groups.filter((group) => group.length > 0), waived: entries.filter((entry) => entry.waived) }
}

/**
 * unmetCriteriaLine is what a pull-request row's line shows: one list of
 * labels per kind, in UNMET_KIND_ORDER, then the waived entries, each
 * labelled "(accepted)". Empty when the row lists nothing (ready to merge)
 * or carries no list (a server that predates it), so the row keeps its
 * height.
 */
export function unmetCriteriaLine(item: Pick<DecisionInboxItem, 'findings' | 'unverifiedAdditions'> & Partial<Pick<DecisionInboxItem, 'unmetCriteria' | 'couldNotReadFindings' | 'dismissedFindings'>>): UnmetCriterionLabel[][] {
  const { groups, waived } = groupUnmetCriteria(item.unmetCriteria ?? [])
  const label = (entry: MergeCriterion) => ({ label: unmetCriterionLabel(entry, item), reason: entry.reason })
  const line = groups.map((group) => group.map(label))
  if (waived.length > 0) {
    line.push(waived.map((entry) => ({ label: `${unmetCriterionLabel(entry, item)} (accepted)`, reason: entry.reason })))
  }
  return line
}

/** unmetCriteriaText is the line as plain text: a kind's labels joined by ", ", the kinds by " · ". */
export function unmetCriteriaText(line: UnmetCriterionLabel[][]): string {
  return line.map((group) => group.map((entry) => entry.label).join(', ')).join(' · ')
}

/**
 * refusedCriteria reads the list a refused Merge carries (the 409's
 * unmetCriteria, beside its error text), or null when it carries none: a
 * server that predates it, or a refusal no assessment made (the pull request
 * no longer open, or no longer assigned to you). An entry of an unexpected
 * shape voids the whole list, so the caller falls back to the error text,
 * which names every criterion, rather than show some of them.
 */
export function refusedCriteria(body: unknown): MergeCriterion[] | null {
  if (typeof body !== 'object' || body === null) return null
  const list = (body as { unmetCriteria?: unknown }).unmetCriteria
  if (!Array.isArray(list) || list.length === 0 || !list.every(isMergeCriterion)) return null
  return list
}

function isMergeCriterion(value: unknown): value is MergeCriterion {
  if (typeof value !== 'object' || value === null) return false
  const entry = value as Record<string, unknown>
  return (
    typeof entry.criterion === 'string' &&
    typeof entry.kind === 'string' &&
    typeof entry.reason === 'string' &&
    typeof entry.waived === 'boolean' &&
    (entry.subject === null || entry.subject === undefined || typeof entry.subject === 'string')
  )
}

/**
 * refusalLines is what a refused Merge lists under its buttons: the reason
 * of every entry that refused, in the row's kind order; the waived entries
 * did not refuse, and the error text leaves them out too. Null when nothing
 * refused, so the caller shows the error text.
 */
export function refusalLines(entries: readonly MergeCriterion[] | null): string[] | null {
  if (entries === null) return null
  const lines = groupUnmetCriteria(entries).groups.flat().map((entry) => entry.reason)
  return lines.length > 0 ? lines : null
}

/**
 * findingCountsText renders a PR row's open findings and, apart from them,
 * its unverified counter-review additions (§26.6's amendment): "2 findings
 * · 1 unverified", the way the Code review view counts them apart. findings
 * already leaves those additions out (DecisionInboxItem.findings), so the
 * two never count the same finding; both still block the merge. '' when
 * there is neither, or when the count is unknown (findings null).
 */
export function findingCountsText(item: Pick<DecisionInboxItem, 'findings' | 'unverifiedAdditions'>): string {
  if (item.findings === null) return ''
  const parts: string[] = []
  if (item.findings > 0) parts.push(`${item.findings} finding${item.findings === 1 ? '' : 's'}`)
  const unverified = item.unverifiedAdditions ?? 0
  if (unverified > 0) parts.push(`${unverified} unverified`)
  return parts.join(' · ')
}

/**
 * acceptedOverrideChipData is the "accepted override" chip itself (finding
 * F5, adversarial review): before this chip existed, an accepted-but-
 * engine-refused PR (§21.1b) rendered on this queue INDISTINGUISHABLY from
 * an ordinary, never-looked-at needs_review row -- the ONLY signal a
 * maintainer had that a human already authorised proceeding was the raw
 * JSON API response, never anything this view rendered. acceptanceId,
 * never acceptanceJustification's own emptiness, is the existence signal
 * (mirrors decisionInboxItemToDTO's own identical correction, server-side,
 * finding F3b).
 *
 * Extracted to its OWN function (round-5 finding V4) so releaseChipData
 * below can push the SAME chip a release-cut row carrying an acceptance
 * now also earns -- before this fix, this logic lived only inside
 * prChipData, which DecisionInboxView.tsx never calls for a release-cut
 * row (rowKind returns 'release', not 'pr', for any row with
 * isRelease=true), so such a row's own real, wire-carried acceptance
 * rendered no trace of it at all: not this chip, not the justification/
 * accepter/blocked-reason text below -- indistinguishable from "no
 * acceptance was ever granted", the exact condition round 4's own T6 fix
 * declared unacceptable for handoff rows.
 */
function acceptedOverrideChipData(item: Pick<DecisionInboxItem, 'acceptanceId'>): DecisionInboxChip[] {
  return hasAcceptedOverride(item) ? [{ tone: 'warn', text: 'accepted override' }] : []
}

/**
 * hasAcceptedOverride reports whether a PR-shaped row carries an active,
 * applicable acceptance (§21.1b) -- the aggregate's own Kind
 * classification stays DELIBERATELY acceptance-blind (an accepted PR
 * still classifies needs_review, never ready_to_merge, because §21.1b's
 * acceptance authorises a human's OWN next Merge click rather than
 * reclassifying the engine's judgment -- decisioninbox.Item.AcceptanceID's
 * own doc comment, server-side), so this is the flag THIS view uses to
 * still offer that Merge click on a needs_review row (DecisionInboxView.
 * tsx), and to render the "accepted override" chip above -- rather than
 * leaving a maintainer who already sees the acceptance's own
 * justification with nothing but an "Open review" link and no way to act
 * on it (finding F5, adversarial review).
 */
export function hasAcceptedOverride(item: Pick<DecisionInboxItem, 'acceptanceId'>): boolean {
  return item.acceptanceId !== null
}

/**
 * canMergeViaAcceptance answers a DIFFERENT question than hasAcceptedOverride
 * above (round 3, finding R1, adversarial review, corrected: a previous
 * version of DecisionInboxView.tsx's own Merge-button gate used
 * hasAcceptedOverride for this too, which is nothing but "does an
 * acceptance row exist" -- true the instant a maintainer+ accepts a
 * verdict, regardless of whether that acceptance can actually unblock a
 * merge). This client never infers mergeability itself: acceptanceMergeable
 * is the SERVER's own answer (decisioninbox.Item.AcceptanceMergeable,
 * computed by re-running the real eligibility engine WITH the acceptance
 * applied, aggregate.go), null whenever acceptanceId is null (the
 * question does not apply) and otherwise true only when every mandatory,
 * never-waived criterion (CI green, no open finding, no changes
 * requested, blast radius known, every freshness check...) ALSO holds --
 * an acceptance row existing says nothing about that on its own. Before
 * this fix, a needs_review row with an open review finding, or one with
 * changes requested (prChipData's own adjacent, mandatory-blocker chips),
 * rendered an enabled Merge button purely because acceptanceId was set --
 * a button RevalidateForMerge would unconditionally 409 on click.
 */
export function canMergeViaAcceptance(item: Pick<DecisionInboxItem, 'acceptanceId' | 'acceptanceMergeable'>): boolean {
  return item.acceptanceId !== null && item.acceptanceMergeable === true
}

/**
 * canMergeIfRequiredChecksPass reads DecisionInboxItem.
 * mergeableIfRequiredChecksPass (technical plan §21.2): with this
 * deployment's GitHub outbound off, the inbox reads no base branch's
 * required checks, so no row is ready_to_merge -- but a row the server
 * says meets every other criterion (its acceptance applied, when it
 * carries one) still offers Merge. The click stays the real gate: the
 * Merge endpoint reads the base's requirements with the person's own
 * GitHub credential and refuses, naming the check, when one is unmet.
 * Like canMergeViaAcceptance, this client never infers it: only the
 * server's own true counts, and an absent or null field (a server that
 * predates it, a row that is not a pull request) reads false.
 */
export function canMergeIfRequiredChecksPass(item: Pick<DecisionInboxItem, 'mergeableIfRequiredChecksPass'>): boolean {
  return item.mergeableIfRequiredChecksPass === true
}

/**
 * releaseChipData builds the mockup's own `.chip` sequence for a release-
 * cut row ("manifest: 3 flags") -- deliberately NOT prChipData's own
 * riskLabel/findings chips, which describe an ordinary code-review
 * verdict a release cut never carries. manifestFindingsCount is §15.2's
 * own mechanical findings only.
 *
 * manifestCoveragePartial is what stops the count from over-claiming.
 * When it is true the manifest scan ran over a TRUNCATED list of
 * constituent PRs (or its persisted findings blob could not be decoded),
 * so the count is a lower bound, not an audit -- and an `ok`-toned
 * "manifest: 0 flags" would assert a clean release the server explicitly
 * disclaims on the very same row. A partial scan therefore NEVER renders
 * `ok`: it says so in the chip text and carries `warn` at worst, `crit`
 * when it did find something. This mirrors what the release-review
 * readout (`coveragePartial`) and the posted manifest comment already do
 * with the identical fact.
 *
 * The second chip (confirmed-major fix) used to be a single, PERMANENT
 * "aggregate review needed" the instant aggregateReviewTriggered was
 * true -- true forever once §15.3's composition pass had a reason to
 * run, even long after it had actually run, found (or not found)
 * something, and been decided (Block/Acknowledge/Unblock). compositionReviewed/
 * compositionDecision (DecisionInboxItem's own doc comments) now let this
 * function tell those apart:
 *
 *   - aggregateReviewTriggered && !compositionReviewed: the pass has not
 *     completed yet -- 'aggregate review needed' stands, unchanged text.
 *   - compositionReviewed && compositionDecision === 'pending': the pass
 *     ran, but nobody has acted on it yet -- a decision is what's
 *     actually needed now, not the review itself.
 *   - compositionReviewed && compositionDecision === 'blocked': the
 *     release was blocked -- `crit`, never rendered as merely "needed".
 *   - compositionReviewed && compositionDecision === 'acknowledged': a
 *     human already accepted the composition finding (or its absence) --
 *     `ok`, no longer anything outstanding for this row to demand.
 *   - any other compositionDecision value (an out-of-enum future member,
 *     a transport bug): falls to the SAME neutral "needs review" branch
 *     'pending' takes, never the risk-accepting 'acknowledged' one --
 *     mirrors ReleaseReviewView.tsx's own identical closed-enum-match
 *     discipline (that file's own compositionDecisionChip/
 *     compositionDecisionSummaryText doc comment).
 */
export function releaseChipData(
  item: Pick<DecisionInboxItem, 'manifestFindingsCount' | 'manifestCoveragePartial' | 'aggregateReviewTriggered' | 'compositionReviewed' | 'compositionDecision' | 'acceptanceId'>,
): DecisionInboxChip[] {
  const chips: DecisionInboxChip[] = []

  if (item.manifestFindingsCount !== null) {
    const count = item.manifestFindingsCount
    const partial = item.manifestCoveragePartial === true
    const text = `manifest: ${count} flag${count === 1 ? '' : 's'}${partial ? ' (partial scan)' : ''}`
    const tone: DecisionInboxChip['tone'] = count > 0 ? 'crit' : partial ? 'warn' : 'ok'
    chips.push({ tone, text })
  }

  if (item.aggregateReviewTriggered === true) {
    if (item.compositionReviewed !== true) {
      chips.push({ tone: 'warn', text: 'aggregate review needed' })
    } else {
      switch (item.compositionDecision) {
        case 'blocked':
          chips.push({ tone: 'crit', text: 'composition: blocked' })
          break
        case 'acknowledged':
          chips.push({ tone: 'ok', text: 'composition: acknowledged' })
          break
        default:
          // 'pending', or an out-of-enum/unset value -- reviewed, but a
          // human decision is what this row is actually waiting on now.
          chips.push({ tone: 'warn', text: 'composition: decision needed' })
      }
    }
  }

  // Round-5 finding V4: a release cut carrying an active, applicable
  // acceptance earns the SAME "accepted override" chip a PR-shaped row
  // does (acceptedOverrideChipData's own doc comment, above) -- §15's
  // manifest check is a separate gate an acceptance says nothing about,
  // but whether one exists at all is a visibility question, not a
  // mergeability one, and this row was previously indistinguishable from
  // one that was never accepted at all.
  chips.push(...acceptedOverrideChipData(item))

  return chips
}

// -- stable React key per row --
//
// DecisionInboxItem carries no single, universal "id" field across every
// kind (a PR-shaped row has none at all -- repoFullName+prNumber together
// ARE its identity; a plan/session/automation/outbox row each carry
// exactly one of planId/sessionId/automationId/outboxId). rowKeyFor picks
// whichever field the schema's own per-kind contract guarantees is set,
// mirroring rowKind's own dispatch order above.

//
// An automation can be auto-paused and held at once (technical plan §45.3:
// a run refused at its first dispatch strikes it to the pause while a
// later invocation is held), and an administrator's queue then lists two
// needs_attention rows with the same automationId: the held one is keyed
// apart, so neither replaces the other.

/** isHeldAutomation reports whether item is a held automation's row (DecisionInboxItem.heldModelId): its launches wait on a model added in Settings, never an auto-pause. */
export function isHeldAutomation(item: Pick<DecisionInboxItem, 'automationId' | 'heldModelId'>): boolean {
  return item.automationId !== null && item.heldModelId !== null
}

/** heldInboxText is a held automation row's line: what is held, on which model, why, and what releases it. */
export function heldInboxText(item: Pick<DecisionInboxItem, 'heldModelId' | 'heldReason'>): string {
  const reason = item.heldReason === null ? 'not active' : inactiveReasonLabel(item.heldReason)
  return `Its launches wait, with no run and no strike, until ${item.heldModelId ?? 'its model'} is active: ${reason}. They start once it is, the oldest first.`
}

export function rowKeyFor(item: DecisionInboxItem): string {
  if (item.repoFullName !== null && item.prNumber !== null) return `pr:${item.repoFullName}#${item.prNumber}`
  if (item.planId !== null) return `plan:${item.planId}`
  if (item.automationId !== null) return isHeldAutomation(item) ? `automation-held:${item.automationId}` : `automation:${item.automationId}`
  if (item.outboxId !== null) return `outbox:${item.outboxId}`
  if (item.sessionId !== null) return `session:${item.sessionId}`
  // Unreachable given DecisionInboxItem's own per-kind field-population
  // contract (every real row matches one of the branches above) -- a
  // stable-enough fallback rather than a thrown error, so one malformed
  // row can never crash the whole queue render.
  return `row:${item.title}:${item.enteredQueueAt}`
}

// reviewFormat.ts -- small, pure formatting/mapping helpers shared by
// CodeReviewView.tsx/ReleaseReviewView.tsx. No I/O, no rendering -- just
// the closed-enum -> chip-tone/label mappings every review-adjacent view
// needs, kept in one place so the two views can't independently drift on
// what "medium risk" or "needs_human" looks like.

export type ChipTone = 'ok' | 'warn' | 'crit' | 'neutral'

export function riskTone(riskLevel: string): ChipTone {
  if (riskLevel === 'high') return 'crit'
  if (riskLevel === 'medium') return 'warn'
  if (riskLevel === 'low') return 'ok'
  return 'neutral'
}

export function shippableTone(shippable: string): ChipTone {
  if (shippable === 'auto') return 'ok'
  if (shippable === 'needs_human') return 'warn'
  if (shippable === 'block') return 'crit'
  return 'neutral'
}

export function shippableLabel(shippable: string): string {
  if (shippable === 'auto') return 'ready to merge'
  if (shippable === 'needs_human') return 'needs human review'
  if (shippable === 'block') return 'blocked'
  return shippable
}

/**
 * shippableInputLabel names one blocker's input (ShippableBlocker.input, an
 * open enum) the way the posted comment names it under its Shippable line
 * (reviewpost.shippableInputLabel on the server), so the screen and the
 * comment read the same. A value this build does not know is shown as it
 * arrives, never dropped.
 */
export function shippableInputLabel(input: string): string {
  switch (input) {
    case 'risk_level':
      return 'risk level'
    case 'tests_coverage':
      return 'test coverage'
    case 'premise':
      return 'premise'
    case 'description_adequacy':
      return 'description adequacy'
    case 'counter_review':
      return 'counter-review'
    case 'open_findings':
      return 'open findings'
    case 'could_not_read':
      return 'findings resting on what the reviewer could not read'
    case 'contested_points':
      return 'contested points'
    default:
      return input
  }
}

/**
 * blockerNote is what the comment adds after a blocker's value, said the
 * same way here: a counter-review the reviewer reported done that the
 * server could not confirm (reviewpost.uncorroboratedCounterReviewNote).
 */
export function blockerNote(input: string, value: string): string {
  if (input === 'counter_review' && value === 'uncorroborated') {
    return "reported done, but the server could not confirm it from this turn's trace when the verdict was posted"
  }
  return ''
}

export function findingStatusTone(status: string): ChipTone {
  if (status === 'open') return 'crit'
  if (status === 'rebutted') return 'neutral'
  if (status === 'fix_merged' || status === 'fix_applied' || status === 'fixed') return 'ok'
  if (status === 'fix_pending' || status === 'fix_open') return 'warn'
  return 'neutral'
}

export function findingStatusLabel(status: string): string {
  switch (status) {
    case 'open':
      return 'open'
    case 'rebutted':
      return 'rebutted'
    case 'fix_pending':
      return 'fix pending'
    case 'fix_open':
      return 'fix open'
    case 'fix_merged':
      return 'fix merged'
    case 'fix_applied':
      return 'fix applied'
    case 'fixed':
      return 'fixed'
    default:
      return status
  }
}

/**
 * findingStatusText is the text of a finding's status chip on the Code
 * review view: for a finding a later whole review confirmed fixed
 * (§22.1.2), "fixed at" the short head of that review, when the server sent it
 * (ReviewReadoutFinding.fixedHeadSha); every other status its label.
 */
export function findingStatusText(finding: { status: string; fixedHeadSha?: string | null }): string {
  if (finding.status === 'fixed' && finding.fixedHeadSha) return `fixed at ${finding.fixedHeadSha.slice(0, 7)}`
  return findingStatusLabel(finding.status)
}

// Technical plan §26.1 (a finding's standing): what a finding holds, as the
// server's one predicate decides it (ReviewReadoutFinding.standing, an open
// enum). The web never derives it from the kind, the severity or the status.

/** A finding as these helpers read it: its standing, absent from a server that predates it, and its status. */
type StandingOf = { standing?: string | null; status: string }

/**
 * holdsForAuthor says whether a finding counts among the author's blocking
 * findings: its standing is `blocking`. A server that predates the standing
 * sends none; such a finding counts by its status, as before.
 */
export function holdsForAuthor(finding: StandingOf): boolean {
  if (finding.standing === undefined || finding.standing === null) return finding.status === 'open'
  return finding.standing === 'blocking'
}

/**
 * findingStandingChip is a finding's standing chip: "optional", "test
 * suggestion", "a person decides" or, for a finding a person rebutted,
 * "dismissed: holds auto-merge" (mockups decision 80). None for `blocking`, which keeps the
 * card's look, nor for `resolved`, which the status chip already says, nor
 * when the server sent no standing. A standing this build does not know is
 * shown as it arrives, never hidden.
 */
export function findingStandingChip(finding: StandingOf): { tone: ChipTone; text: string } | null {
  switch (finding.standing) {
    case undefined:
    case null:
    case '':
    case 'blocking':
    case 'resolved':
      return null
    case 'optional':
      return { tone: 'neutral', text: 'optional' }
    case 'suggestion':
      return { tone: 'neutral', text: 'test suggestion' }
    case 'could_not_read':
      return { tone: 'warn', text: 'a person decides' }
    case 'dismissed':
      return { tone: 'warn', text: 'dismissed: holds auto-merge' }
    default:
      return { tone: 'neutral', text: finding.standing }
  }
}

/** couldNotReadKindLabel names what kind of thing the reviewer could not read (FindingCouldNotRead.kind, an open enum); a kind this build does not know is shown as it arrives. */
export function couldNotReadKindLabel(kind: string): string {
  switch (kind) {
    case 'other_repository':
      return 'another repository'
    case 'dependency_source':
      return "a dependency's source"
    case 'runtime_setting':
      return 'a runtime setting'
    case 'external_service':
      return 'an external service'
    default:
      return kind
  }
}

// Technical plan §26.1 (what a finding says of its own repair): the class of
// what fails, how wide the fix must be, and why the server asks for a
// rethink. The web shows the server's answer (ReviewReadoutFinding.
// repairScope) and never derives it from the rest.

/** defectClassLabel names a finding's defect class (ReviewReadoutFinding.defectClass, an open enum) in the posted comment's words (review.DefectClassLabel on the server); a class this build does not know is shown as it arrives. */
export function defectClassLabel(defectClass: string): string {
  switch (defectClass) {
    case 'input_validation':
      return 'input validation'
    case 'error_path':
      return 'error path'
    case 'concurrency_ordering':
      return 'concurrency and ordering'
    case 'authorization_identity':
      return 'authorization and identity'
    case 'resource_bounds':
      return 'resource bounds'
    case 'data_integrity':
      return 'data integrity'
    case 'contract_compatibility':
      return 'contract and compatibility'
    case 'test_only':
      return 'test only'
    default:
      return defectClass
  }
}

/**
 * askedRepairScope is the repair scope a finding's card shows: none for a
 * finding that is resolved or that a person dismissed, which asks for no
 * repair, and none for `local`, the cited place the card already names. A
 * dismissal is read from the status: a dismissed finding that held nothing
 * keeps its `optional` or `suggestion` standing. A server that predates the
 * standing sends none; such a finding counts by its status.
 */
export function askedRepairScope(finding: StandingOf & { repairScope?: string }): string | null {
  const settled = finding.status === 'rebutted' || (finding.standing === undefined || finding.standing === null ? finding.status !== 'open' : finding.standing === 'resolved')
  if (settled || !finding.repairScope || finding.repairScope === 'local') return null
  return finding.repairScope
}

/** The posted comment's bound on the earlier finding's path (maxNotePathRunes on the server). */
const MAX_NOTE_PATH_CHARS = 160

/** endOfPath is a path as the posted comment's repair note shows it (reviewpost's endOfPath): whole when it fits, and otherwise its end after an ellipsis, since the end names the file. */
export function endOfPath(path: string): string {
  const chars = Array.from(path)
  return chars.length <= MAX_NOTE_PATH_CHARS ? path : `…${chars.slice(-MAX_NOTE_PATH_CHARS).join('')}`
}

export function ciConclusionTone(conclusion: string): ChipTone {
  if (conclusion === 'success') return 'ok'
  if (conclusion === 'failure') return 'crit'
  return 'neutral'
}

export function descriptionAdequacyTone(adequacy: string): ChipTone {
  if (adequacy === 'ok') return 'ok'
  if (adequacy === 'drift') return 'warn'
  if (adequacy === 'misleading') return 'crit'
  return 'neutral'
}

// §12.2 item 2's own "the review readout's four missing fields" -- see
// CodeReviewView.tsx's own top comment for where each of these renders.

/** visualQaTone maps ReviewReadout.visualQa's own raw label suffix (human-authored external text, never Narvi-validated) to a chip tone -- "pass"/"skip"/"skipped" are recognized case-sensitively (the exact vocabulary §8/§12.2 name); anything else (a typo, a future value) renders neutral rather than guessing. */
export function visualQaTone(visualQa: string): ChipTone {
  if (visualQa === 'pass') return 'ok'
  if (visualQa === 'fail') return 'crit'
  if (visualQa === 'skip' || visualQa === 'skipped') return 'neutral'
  return 'neutral'
}

/** sentinelFixTone maps ReviewReadoutSentinelFix.status (sentinel_fixes.status, an unconstrained TEXT column, §17) to a chip tone. */
export function sentinelFixTone(status: string): ChipTone {
  if (status === 'fix_merged') return 'ok'
  if (status === 'abandoned') return 'neutral'
  return 'warn' // pending/spawned/fix_open -- still in flight.
}

/** sentinelFixLabel renders ReviewReadoutSentinelFix.status as the short phrase the rail shows next to the fix-PR link. */
export function sentinelFixLabel(status: string): string {
  switch (status) {
    case 'pending':
      return 'fix pending'
    case 'spawned':
      return 'fix session started'
    case 'fix_open':
      return 'fix open, merges automatically once this PR lands'
    case 'fix_merged':
      return 'fix merged'
    case 'abandoned':
      return 'fix abandoned (this PR closed unmerged)'
    default:
      return status
  }
}

// §26.6's amendment: what the counter-reviewer adds is fact-checked, or
// published marked unverified and counted apart. The server resolves it
// (ReviewReadoutFinding.additionCheck); these helpers only read that
// resolution, and never upgrade an unknown value to "checked".

/** isUnverifiedAddition reports whether a readout finding is a counter-review addition the server could not count as checked. Only 'checked' counts -- null or any value this client does not know is unverified, the server's own fail-conservative rule. A finding with any other source, or none recorded (last published before sources were recorded, or posted without one by a turn rendered before they were), is never one. */
export function isUnverifiedAddition(finding: { source?: string | null; additionCheck?: string | null }): boolean {
  return finding.source === 'counter_review' && finding.additionCheck !== 'checked'
}

/** additionCheckReason says why an addition is unverified, in the posted comment's own words (internal/domain/reviewpost's unverifiedAdditionReason). "Could not be confirmed" never claims what the trace holds. */
export function additionCheckReason(check: string | null | undefined): string {
  switch (check) {
    case 'not_run':
      return 'no fact-check run over it after the counter-review was reported'
    case 'not_found':
      return "a fact-check run over it was reported, but none that started after the counter-review and completed was found in this turn's trace when the verdict was posted"
    case 'unconfirmed':
      return "whether a fact-check ran over it could not be confirmed: this turn's trace could not be read in full when the verdict was posted"
    default:
      return 'no fact-check run over it was confirmed'
  }
}

/** additionsCheckLabel renders ReviewReadoutVerdict.additionsCheck -- the server's resolution of the counter-review additions the verdict published -- for the Sentinels panel; '—' when there was nothing to resolve. */
export function additionsCheckLabel(check: string | null | undefined): string {
  if (check === null || check === undefined || check === '') return '—'
  if (check === 'checked') return 'additions checked'
  if (check === 'unconfirmed') return 'additions unverified (could not be confirmed)'
  return 'additions unverified'
}

/** additionsRunSummary renders the Sentinels panel's second fact-check row: the reviewer's report and kill count, then the server's resolution of the additions the verdict published. A verdict that published none -- its second run removed every addition -- reads 'no addition published', never 'additions unverified': additionsCheck is null exactly then. hasUnsourcedFinding says some published finding has no recorded source, which could have been an addition the server never saw as one; the row then says only that nothing was resolved, never that no addition was published. '—' when there was neither a second run nor an addition. */
export function additionsRunSummary(
  verdict: { additionsFactCheck?: string | null; additionsFactCheckKilled?: number | null; additionsCheck?: string | null } | null | undefined,
  hasUnsourcedFinding = false,
): string {
  const reported = verdict?.additionsFactCheck ?? null
  const check = verdict?.additionsCheck ?? null
  if (!reported && !check) return '—'
  const killed = typeof verdict?.additionsFactCheckKilled === 'number' ? ` (${verdict.additionsFactCheckKilled} killed)` : ''
  let resolution = 'no addition published'
  if (check) resolution = additionsCheckLabel(check)
  else if (hasUnsourcedFinding) resolution = 'not resolved -- a finding has no recorded source'
  return `${reported ?? 'not reported'}${killed} · ${resolution}`
}

/** findingSourceBucketLabel renders ReviewAnalyticsFindingSourceCount.source, the bucket the per-source finding breakdown counts under. */
export function findingSourceBucketLabel(source: string): string {
  switch (source) {
    case 'primary':
      return 'primary reviewer'
    case 'counter_review':
      return 'counter-review, checked'
    case 'counter_review_unverified':
      return 'counter-review, unverified'
    case 'not_recorded':
      return 'source not recorded'
    default:
      return source
  }
}

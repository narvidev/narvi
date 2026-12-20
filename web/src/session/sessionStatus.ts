// sessionStatus.ts -- decision 1 ("Statuses that tell the truth", mockups
// Session view): "cancelled, failed · timeout, booting, completed -- four
// semantic colors, four meanings. No more 'Failed' badge on a session
// that was merely stopped." This module is the ONE place a session's
// status chip is derived, from its activity (deriveActivityChip, in
// decision 1's words as decision 71 amends it), and the boot's progression
// (deriveBootProgress, decision 2). The Session view's header, the
// sidebar's rows and the Sessions list view's rows all take the chip from
// headerChip over a status read (§12.2 item 1): the header's read is GET
// /api/sessions/{sessionID}/status, a row's the activity GET /api/sessions
// serves with it (Session.activity, listedStatusRead), and sessionRowView
// draws every row, so a row and the header given the same inputs can never
// show a different chip. Session.status, derived only when a turn ends,
// takes no part in any of them.
import type { Session, SessionActivity } from '@narvi/contracts/rest-dtos'

export type StatusTone = 'run' | 'ok' | 'warn' | 'crit' | 'neutral'

export interface StatusChip {
  tone: StatusTone
  /** Short label text, e.g. "running", "booting 2/4", "failed · timeout". */
  label: string
}

// BOOT_STAGES -- decision 2 ("Boot is a progression, not a spinner"): the
// FIXED 4-stage progression the rail's own "Sandbox" transitions list
// already draws literally (mockups.html: "spawning -> connecting",
// "connecting -> booting", ..., "booting -> ready") -- reused here as the
// honest denominator for a sessions list row's boot bar (sessionRowView).
//
// This is a real, DELIBERATE approximation, not a wire guarantee: the
// sandbox_status Postgres enum (migrations/000006_sandboxes.up.sql) is
// exactly this fixed set, but the NAMED boot_progress phase a session is
// actually in (e.g. "installing deps") has no total-phase-count anywhere
// on the wire (contracts/sandbox-ws/v1/events.schema.json's own
// BootProgress carries only a `phase: string`, never an index/total --
// phases are dynamic per-repo/per-service, internal/sandboxagent/services'
// own doc comment). "n/m" here therefore reflects the sandbox's own
// coarse LIFECYCLE STAGE (a real, fixed, versioned enum), never the
// fine-grained named phase within it -- both are legitimate progress
// signals, this is the one this codebase can compute honestly today
// without a new persistence mechanism (out of this Step's own scope; see
// this Step's own PR description for the full reasoning).
const BOOT_TOTAL = 4 // spawning, connecting, booting, ready -- the 4 named nodes the rail's own transition chain draws
// 'pending' (sandbox row created, not yet spawned at all) is not one of
// the mockup's own 4 named nodes -- folded into the same "1/4" reading as
// 'spawning' rather than inventing a 5th stage the visual spec never
// draws; both genuinely mean "hasn't left the starting gate yet" from a
// reader's point of view.
const STAGE_INDEX: Record<string, number> = { pending: 1, spawning: 1, connecting: 2, booting: 3 }

/**
 * deriveBootProgress returns {index, total} while sandboxStatus is still
 * on the pre-ready path, or null once ready (or for any status this
 * module does not consider "booting" -- snapshotting/suspect/stopped/
 * failed/null all read as "not a boot-progress state" here; the session's
 * activity is what characterizes those instead, see deriveActivityChip
 * below).
 */
export function deriveBootProgress(sandboxStatus: string | null): { index: number; total: number } | null {
  if (sandboxStatus === null) return null
  const index = STAGE_INDEX[sandboxStatus]
  if (index === undefined) return null
  return { index, total: BOOT_TOTAL }
}

/**
 * isStillBooting reports whether an EMPTY timeline (no turns/warnings/
 * errors folded yet, timelineModel.ts's own hasContent check) should read
 * as "sandbox is booting" rather than a plain "no events yet" -- from the
 * sandbox status the SERVER derives (sandboxSnapshot.ts's snapshot, which
 * follows every change, ws/sessionStream.ts), never from the event log:
 * technical plan §3.2 keeps a sandbox `booting` after the agent's `ready`
 * until its boot has run and a heartbeat reports a null phase, and an
 * agent dials before it clones. True while the session itself can still
 * be booting (created/active) and the server's status is a pre-ready
 * stage (pending, spawning, connecting, booting -- deriveBootProgress's
 * own set), or the server has reported no sandbox yet: the session's
 * first turn spawns one. A completed/cancelled/failed session with zero
 * events has no boot in progress at all (its sandbox is long gone) and
 * must never claim otherwise -- caught live during the original browser
 * verification pass: a seeded 'completed' session with no events
 * rendered "Sandbox is booting…" before this check existed.
 *
 * Rollout compatibility: a control plane older than
 * FetchHistoryResponse.sandbox never sends the page a status after the
 * subscribe reply, so the server's status would stay the subscribe-time
 * one for good. `rollout` says whether the stream's sandbox status is the
 * server's (SessionStreamSnapshot.serverReportsSandbox: from the subscribe
 * reply on, until a fetch_history reply comes back without the row); once
 * it is not, the boot ends at the agent's `ready` (sawAgentReady,
 * timelineModel.ts), as it did before the control plane reported it.
 */
export function isStillBooting(
  sessionStatus: Session['status'],
  sandboxStatus: string | null,
  rollout: { serverReportsSandbox: boolean; sawAgentReady: boolean } = { serverReportsSandbox: true, sawAgentReady: false },
): boolean {
  if (sessionStatus !== 'created' && sessionStatus !== 'active') return false
  if (!rollout.serverReportsSandbox) return !rollout.sawAgentReady
  return sandboxStatus === null || deriveBootProgress(sandboxStatus) !== null
}

/**
 * ActivityChipInputs are the status chip's inputs and nothing else (§12.2
 * item 1; mockups decision 1 as decision 71 amends it): the session's
 * activity, the human gate it awaits, and how its last run
 * ended, with the values and rules of the fields of the same names on
 * GET /api/sessions/{sessionID}/status (SessionActivity, technical plan
 * §43.20). The four fields, not a whole SessionActivity: the list read
 * carries exactly these on every row (Session.activity, SessionListActivity,
 * §43.20), so every row takes this derivation over the same inputs as
 * the header. The sandbox's status takes no part, and neither does
 * Session.status, which is derived only when a turn ends and can read
 * completed while a turn runs.
 */
export interface ActivityChipInputs {
  activity: SessionActivity['activity']
  /** For the open question's chip (§49.2); no chip word comes from it yet. */
  awaiting: { kind: NonNullable<SessionActivity['awaiting']>['kind'] } | null
  lastRun: { outcome: NonNullable<SessionActivity['lastRun']>['outcome']; failureReason: NonNullable<SessionActivity['lastRun']>['failureReason'] } | null
}

/** The chip while the status read has not answered: it claims no state (decision 1). */
export const READING_STATUS_CHIP: StatusChip = { tone: 'neutral', label: 'reading status' }

/** The chip when the status read failed: it claims no state, never finished (decisions 1 and 43). */
export const STATUS_NOT_READ_CHIP: StatusChip = { tone: 'neutral', label: 'status not read' }

/**
 * deriveActivityChip is the ONE derivation of a session's status chip from
 * its activity, in decision 1's words: queued, running, delivering,
 * scheduled, awaiting, idle, and once finished how the last run ended,
 * completed, failed with its reason, cancelled, or finished when no turn
 * ran. The Session view's header and every row of the sessions list use
 * it, through headerChip (§12.2 item 1).
 */
export function deriveActivityChip(inputs: ActivityChipInputs): StatusChip {
  switch (inputs.activity) {
    case 'queued':
      return { tone: 'warn', label: 'queued' }
    case 'running':
      return { tone: 'run', label: 'running' }
    case 'delivering':
      return { tone: 'warn', label: 'delivering' }
    case 'scheduled':
      return { tone: 'neutral', label: 'scheduled' }
    case 'awaiting_approval':
      return { tone: 'warn', label: 'awaiting' }
    case 'idle':
      return { tone: 'neutral', label: 'idle' }
    case 'finished': {
      const last = inputs.lastRun
      if (last === null) return { tone: 'neutral', label: 'finished' }
      if (last.outcome === 'completed') return { tone: 'ok', label: 'completed' }
      if (last.outcome === 'cancelled') return { tone: 'neutral', label: 'cancelled' }
      // An outcome this client predates: said as sent, never read as failed.
      if (last.outcome !== 'failed') return { tone: 'neutral', label: String(last.outcome) }
      const reason = last.failureReason
      return { tone: 'crit', label: reason === null || reason === 'failed' ? 'failed' : `failed · ${reason}` }
    }
    default:
      // A value this client predates: said as the server sent it, never a
      // state guessed for it.
      return { tone: 'neutral', label: String(inputs.activity) }
  }
}

/** What the view knows of the status read: not answered yet, failed, or its answer. */
export type StatusReadState = { state: 'pending' } | { state: 'failed' } | { state: 'answered'; activity: ActivityChipInputs }

/** headerChip is the chip the header and every row of the sessions list show: the activity's once the status read answers, and one that claims no state before that or when the latest read failed. */
export function headerChip(read: StatusReadState): StatusChip {
  if (read.state === 'pending') return READING_STATUS_CHIP
  if (read.state === 'failed') return STATUS_NOT_READ_CHIP
  return deriveActivityChip(read.activity)
}

/**
 * listedStatusRead is a row's status read as GET /api/sessions serves it:
 * Session.activity, the status route's answer for that session at the
 * list's snapshot (§43.20), so as stale as the list's last read. A row
 * without it, served by a binary that predates the list's activity, is a
 * read that failed: the row says status not read, the words decision 1
 * gives a header whose read failed, never Session.status.
 */
export function listedStatusRead(session: Pick<Session, 'activity'>): StatusReadState {
  return session.activity === undefined ? { state: 'failed' } : { state: 'answered', activity: session.activity }
}

/** What a row of the sessions list draws for its session: its chip and, beside it, the boot's progression as the row's bar. */
export interface SessionRowView {
  chip: StatusChip
  /** Decision 2's progression, the row's bar; null when the row draws none. */
  boot: { index: number; total: number } | null
}

/**
 * sessionRowView is the ONE derivation of a row of the sessions list, in
 * the sidebar and in the Sessions list view (§12.2 item 1): its chip is the
 * header's, headerChip over the row's status read, and while that read says
 * queued and the sandbox is on its pre-ready path, decision 2's progression
 * is the row's bar, never the chip's words. A row other than the open
 * session's reads the list (listedStatusRead, with the list's
 * Session.sandboxStatus); the open session's row reads the Session view's
 * own status read (openRowView).
 */
export function sessionRowView(read: StatusReadState, sandboxStatus: string | null): SessionRowView {
  const queued = read.state === 'answered' && read.activity.activity === 'queued'
  return { chip: headerChip(read), boot: queued ? deriveBootProgress(sandboxStatus) : null }
}

/** The Session view's own status read of the open session: the answer carries the sandbox's status beside the chip's inputs (SessionActivity). */
export type ViewStatusRead = { state: 'pending' } | { state: 'failed' } | { state: 'answered'; activity: ActivityChipInputs & Pick<SessionActivity, 'sandboxStatus'> }

/**
 * openRowView is the open session's row: the header's chip and, from the
 * same answer, its sandbox's status for the bar, so the row, the header and
 * the state panel tell one read, read again at each turn's end and after
 * its suggestedDelaySeconds, never mixed with the list's older snapshot.
 */
export function openRowView(read: ViewStatusRead): SessionRowView {
  return sessionRowView(read, read.state === 'answered' ? read.activity.sandboxStatus : null)
}

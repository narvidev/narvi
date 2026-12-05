package sandbox

// A fresh lineage is a sandbox that holds nothing of the session's earlier
// work: a fresh spawn that replaces an earlier gen of a session that had a
// turn dispatched to one (technical plan §35.5). The repository is cloned
// again and the agent runtime opens an empty conversation, so the agent has
// neither its context nor any work that was not pushed. A restore keeps the
// snapshot's filesystem and the runtime's session storage, and a resume
// keeps the provider's own object, so neither starts one. A restore of a
// snapshot a fresh lineage minted before its recap reached it brings back
// that fresh lineage's runtime, which never holds the recap whatever later
// gens received: it is always marked, never announcing the loss again. A
// retirement that discards a gen's context and announces it -- the review
// checkout's, the repository-hooks gate's, the control-plane push gate's,
// and a gen's stop under a turn it interrupts (§35.4) -- marks the gen it
// retires with its own cause, and the spawn that replaces it is marked
// with that cause, announcing nothing more.
//
// DecideFreshLineage is the one place that tells them apart. Its caller is
// the claim that creates the gen, in the claim's own transaction: every
// sandbox the control plane creates is claimed there, so a fresh lineage is
// decided once, by this function, whichever path spawned it.

// LineageClaim is what the claim that creates the new gen does. The zero
// value is no claim at all, and is never marked.
type LineageClaim int

// The three claims.
const (
	// LineageClaimSpawn spawns a new sandbox from the image.
	LineageClaimSpawn LineageClaim = iota + 1
	// LineageClaimRestore creates the sandbox from a recorded snapshot.
	LineageClaimRestore
	// LineageClaimResume resumes the provider's own stopped object.
	LineageClaimResume
)

// LineageRefusal is a restore the same claim refused before it spawned
// fresh instead.
type LineageRefusal int

// The refusals.
const (
	// LineageRefusalNone means the claim refused no restore.
	LineageRefusalNone LineageRefusal = iota
	// LineageRefusalCleared means a restore was refused and its snapshot
	// cleared: on the snapshot's recorded provenance (§35.5b), or across
	// the repository-hooks boundary.
	LineageRefusalCleared
	// LineageRefusalKept means a restore was downgraded to a fresh spawn
	// and its snapshot kept: a session that needs a container daemon
	// (§27.8), or a shadow session (§30.4(3)).
	LineageRefusalKept
)

// LineageCause says why a marked claim started a fresh lineage. Empty when
// the claim is not marked. The values are the ones the metrics and logs
// carry.
type LineageCause string

// The causes, in the order DecideFreshLineage tries them.
const (
	// LineageCauseNone is the cause of a claim that is not marked.
	LineageCauseNone LineageCause = ""
	// LineageCauseUnrecappedSnapshot: a restore of a snapshot minted by a
	// fresh lineage before its recap reached it. Carried when the gen it
	// replaces still owes the recap, marked again otherwise; never
	// announced.
	LineageCauseUnrecappedSnapshot LineageCause = "unrecapped_snapshot"
	// LineageCauseRestoreRefused: a restore refused, its snapshot cleared.
	LineageCauseRestoreRefused LineageCause = "restore_refused"
	// LineageCauseRestoreDowngraded: a restore downgraded, its snapshot kept.
	LineageCauseRestoreDowngraded LineageCause = "restore_downgraded"
	// LineageCauseRotationNoSnapshot: a rotation with no snapshot to
	// restore (§35.3).
	LineageCauseRotationNoSnapshot LineageCause = "rotation_no_snapshot"
	// LineageCauseStuckRespawn: a gen still spawning, connecting, booting
	// or ready, given up on as stuck and spawned fresh, a slow restore
	// among them.
	LineageCauseStuckRespawn LineageCause = "stuck_respawn"
	// LineageCauseNoSnapshot: a dead gen with no snapshot to restore and
	// nothing to resume.
	LineageCauseNoSnapshot LineageCause = "no_snapshot"
	// LineageCauseCheckoutRetired: the review checkout retired the replaced
	// gen (§21.1), and its own warning announced the loss.
	LineageCauseCheckoutRetired LineageCause = "checkout_retired"
	// LineageCauseHooksRetired: the repository-hooks gate retired the
	// replaced gen (§6.4), and its own warning announced the loss.
	LineageCauseHooksRetired LineageCause = "hooks_retired"
	// LineageCausePushRetired: the control-plane push gate retired the
	// replaced gen (§30.4): its agent cannot push through the control
	// plane, and its own warning announced the loss.
	LineageCausePushRetired LineageCause = "push_retired"
	// LineageCauseTurnInterrupted: the replaced gen stopped under a turn
	// in flight, which it interrupted (§35.4), and the interruption's own
	// warning announced the loss.
	LineageCauseTurnInterrupted LineageCause = "turn_interrupted"
)

// IsRetirement reports whether c is the cause a retirement records with
// the mark it sets on the gen it retires. A gen that stopped under a turn
// it interrupted is marked the same way, retired inline or failed at its
// grace.
func (c LineageCause) IsRetirement() bool {
	return c == LineageCauseCheckoutRetired || c == LineageCauseHooksRetired || c == LineageCausePushRetired ||
		c == LineageCauseTurnInterrupted
}

// LineageFacts is what DecideFreshLineage decides on, read in the claim's
// transaction, from the replaced row as it was before the claim's upsert.
type LineageFacts struct {
	// Claim is what the claim does.
	Claim LineageClaim
	// FirstGen is true when the session had no sandbox row before the
	// claim, or one still pending: the session's first spawn.
	FirstGen bool
	// PriorTurnDispatched is true when a turn was dispatched to a gen below
	// the one the claim creates.
	PriorTurnDispatched bool
	// ReplacedMarkPending is true when the replaced row's mark is still
	// pending: its fresh_lineage_gen equals its gen, so the loss of its
	// context was announced and no recap has reached it yet.
	ReplacedMarkPending bool
	// ReplacedMarkRetirement is the cause a retirement recorded with the
	// replaced row's pending mark (sandboxes.fresh_lineage_cause): the
	// retirement's own warning announced the loss of that gen's context,
	// and the gen was never a fresh lineage. LineageCauseNone when a claim
	// set the mark, or none is pending. Read only for a spawn.
	ReplacedMarkRetirement LineageCause
	// Refusal is the restore this claim refused, if any.
	Refusal LineageRefusal
	// Rotating is true when the replaced gen was rotating (§35.3).
	Rotating bool
	// ReplacedLive is true when the replaced gen was spawning, connecting,
	// booting or ready.
	ReplacedLive bool
	// RestoredSnapshotUnrecapped is true, for a restore, when the snapshot
	// it restores was minted by a gen that was a fresh lineage whose recap
	// had not reached it (sandboxes.snapshot_recap_owed_id names it): the
	// restored runtime holds neither the earlier conversation nor the
	// recap.
	RestoredSnapshotUnrecapped bool
}

// LineageDecision is DecideFreshLineage's answer. A mark is announced,
// carried, or neither: for a restore of an unrecapped snapshot over a gen
// that owes nothing, the lineage's loss was announced when it began, and
// the restored gen owes its recap again; for a spawn that replaces a gen a
// retirement marked, the retirement's own warning announced the loss.
type LineageDecision struct {
	// Mark is true when the new gen starts a fresh lineage, or restores
	// one's unrecapped runtime: it is marked, and the first turn
	// dispatched to it carries a recap.
	Mark bool
	// Announce is true when the loss is announced by this claim: a marked
	// fresh spawn whose replaced gen's loss was not already announced.
	Announce bool
	// Carried is true when the mark is carried over from a replaced gen
	// that was itself a fresh lineage whose mark is still pending: its loss
	// was announced once, and no recap reached it. A mark a retirement set
	// is not carried: that loss is a new one, announced by the retirement.
	Carried bool
	// Cause is why the claim is marked; empty when it is not.
	Cause LineageCause
}

// DecideFreshLineage decides whether the claim f describes starts a fresh
// lineage (technical plan §35.5). The first row that matches decides:
//
//  0. a restore of a snapshot minted by a fresh lineage before its recap
//     reached it: marked, unrecapped_snapshot, never announced -- carried
//     when the replaced gen's mark is pending, marked again otherwise;
//  1. a restore: not marked;
//  2. a resume: not marked;
//  3. the session's first gen: not marked, there is nothing to lose;
//  4. no turn was dispatched to an earlier gen: not marked, likewise;
//  5. the replaced gen's mark is pending: marked, not announced again --
//     when a retirement set it, whose own warning announced the loss, with
//     the retirement's cause and not carried; otherwise carried, with the
//     cause rows 6 to 10 give;
//  6. a restore refused, its snapshot cleared: restore_refused;
//  7. a restore downgraded, its snapshot kept: restore_downgraded;
//  8. the replaced gen was rotating: rotation_no_snapshot;
//  9. the replaced gen was live: stuck_respawn;
//  10. otherwise: no_snapshot.
//
// Rows 6 to 10 are marked and announced. A claim that is none of spawn,
// restore and resume is never marked. A restore is marked only by row 0,
// whose snapshot's runtime never holds the recap whatever later gens
// received, and never announces: the loss was announced when the fresh
// lineage began.
func DecideFreshLineage(f LineageFacts) LineageDecision {
	if f.Claim == LineageClaimRestore && f.RestoredSnapshotUnrecapped {
		return LineageDecision{Mark: true, Carried: f.ReplacedMarkPending, Cause: LineageCauseUnrecappedSnapshot}
	}
	if f.Claim != LineageClaimSpawn || f.FirstGen || !f.PriorTurnDispatched {
		return LineageDecision{}
	}
	if f.ReplacedMarkPending && f.ReplacedMarkRetirement.IsRetirement() {
		return LineageDecision{Mark: true, Cause: f.ReplacedMarkRetirement}
	}
	cause := freshLineageCause(f)
	if f.ReplacedMarkPending {
		return LineageDecision{Mark: true, Carried: true, Cause: cause}
	}
	return LineageDecision{Mark: true, Announce: true, Cause: cause}
}

// freshLineageCause is rows 6 to 10 of DecideFreshLineage.
func freshLineageCause(f LineageFacts) LineageCause {
	switch {
	case f.Refusal == LineageRefusalCleared:
		return LineageCauseRestoreRefused
	case f.Refusal == LineageRefusalKept:
		return LineageCauseRestoreDowngraded
	case f.Rotating:
		return LineageCauseRotationNoSnapshot
	case f.ReplacedLive:
		return LineageCauseStuckRespawn
	default:
		return LineageCauseNoSnapshot
	}
}

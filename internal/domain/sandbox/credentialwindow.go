package sandbox

// A build session's sandbox makes credentialed git calls at two moments
// only: its boot, which clones and syncs the session's repositories, and
// the push of a completed turn's branch, which the control plane starts.
// The two predicates below say whether a sandbox is inside one of those
// windows; the scm-credentials endpoint serves the session creator's own
// credential only while one holds, and the read-only installation token
// otherwise (technical plan §30.4).

// BootWindowFacts is what the sandbox row and the session's turns record
// of a gen's boot.
type BootWindowFacts struct {
	// Status is the gen's sandbox status.
	Status State
	// PreSuspectStatus is the state a suspect gen was suspected from
	// (sandboxes.pre_suspect_status); empty when there is none.
	PreSuspectStatus State
	// TurnDispatched is whether any turn has been dispatched to this gen
	// (turns.dispatched_sandbox_gen).
	TurnDispatched bool
}

// BootWindow reports whether a gen is still booting: its status is
// spawning, connecting or booting, or it is suspect and was suspected from
// one of those -- a watchdog can suspect a gen mid-clone, and its clone
// goes on -- and no turn has ever been dispatched to it.
//
// The last condition is what makes the window safe. A turn is normally
// dispatched only to a gen past booting, but not always: a suspect gen is
// dispatched to, and its next frame returns it to the state it was
// suspected from, booting included. So the window does not rest on the
// status alone: a turn dispatched to the gen ends it, for good, and a
// prompt never runs inside it.
//
// The states are an allow-list: any other state, ready, snapshotting and
// a state this function does not know included, is outside the window,
// which fails toward the read-only credential, never toward the
// write-capable one.
func BootWindow(f BootWindowFacts) bool {
	if f.TurnDispatched {
		return false
	}
	return bootState(f.Status) || (f.Status == StateSuspect && bootState(f.PreSuspectStatus))
}

// bootState reports whether s is one of the three states a gen clones and
// syncs in.
func bootState(s State) bool {
	switch s {
	case StateSpawning, StateConnecting, StateBooting:
		return true
	default:
		return false
	}
}

// PushDeliveryFacts is what the sandbox row records of a completed turn's
// push, as completeProcessingTurn wrote it in the transaction that
// completed the turn.
type PushDeliveryFacts struct {
	// SuppressedInShadow is sandboxes.pending_push_suppressed_in_shadow:
	// the egress mode the push resolved, once per turn. Nil means no push
	// decision is outstanding: none was made, or createPRBestEffort has
	// consumed it.
	SuppressedInShadow *bool
	// Cancelled is sandboxes.pending_push_cancelled: a repository demotion
	// cancelled the outstanding push.
	Cancelled bool
	// DeliveryOpen is whether the push's delivery still counts as under
	// way: sandboxes.pr_delivery_started_at is set and less than its bound
	// old, as session.PRDeliveryOpen reads it on the database's clock (the
	// caller's job, so every reader of the stamp applies the one rule).
	// The stamp is cleared when the pull request's creation finishes, on
	// push_error, when the command could not be sent, and by every new
	// gen; the bound ends a delivery that never reports back.
	DeliveryOpen bool
}

// PushDeliveryOpen reports whether the control plane is pushing the
// session's branch: a live push decision is outstanding, it was not
// cancelled, and its delivery is under way. Every other combination is
// closed, an unresolved decision included.
func PushDeliveryOpen(f PushDeliveryFacts) bool {
	return f.SuppressedInShadow != nil && !*f.SuppressedInShadow && !f.Cancelled && f.DeliveryOpen
}

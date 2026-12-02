package sandbox

// A build session's sandbox makes credentialed git calls at two moments
// only: its boot, which clones and syncs the session's repositories, and
// the push of a completed turn's branch, which the control plane starts.
// The two predicates below say whether a sandbox is inside one of those
// windows; the scm-credentials endpoint serves the session creator's own
// credential only while one holds, and the read-only installation token
// otherwise (technical plan §30.4).

// BootWindow reports whether status is one of the boot states in which a
// sandbox clones or syncs its repositories: spawning, connecting or
// booting. A turn is dispatched only past booting, so no prompt reaches a
// sandbox inside this window.
//
// It is an allow-list. Suspect is deliberately outside it, though a
// sandbox can be suspected mid-boot: the window fails toward the
// read-only credential, never toward the write-capable one, and so does a
// state this function does not know.
func BootWindow(status State) bool {
	switch status {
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
	// DeliveryStarted is whether sandboxes.pr_delivery_started_at is set:
	// a push command is being delivered. It is cleared when the pull
	// request's creation finishes, on push_error, when the command could
	// not be sent, and by every new gen.
	DeliveryStarted bool
}

// PushDeliveryOpen reports whether the control plane is pushing the
// session's branch: a live push decision is outstanding, it was not
// cancelled, and its delivery has started and not ended. Every other
// combination is closed, an unresolved decision included.
func PushDeliveryOpen(f PushDeliveryFacts) bool {
	return f.SuppressedInShadow != nil && !*f.SuppressedInShadow && !f.Cancelled && f.DeliveryStarted
}

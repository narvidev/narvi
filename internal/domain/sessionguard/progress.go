package sessionguard

// ProgressKind names the observable progress that opened a session's
// current no-progress window (technical plan §40.3's amendment): the signal
// recorded with the window's start, sessions.progress_observed_at
// (migrations/000199).
//
// Observable means the server verified it itself: a pull request the code
// host confirmed was created or merged, or a person's own act. Nothing an
// agent reports about itself is a kind -- a step outcome, a verdict, a
// completion, a push of commits, a tool call announcing success -- and
// neither is a turn an MCP client drives (the owner, 2026-12-14).
type ProgressKind string

// The kinds, as sessions.progress_observed_kind stores them.
const (
	// ProgressSinceMeasured is a window measured since the budget began to
	// be measured: a session that existed when migration 000199 ran, whose
	// kind is NULL, read as "".
	ProgressSinceMeasured ProgressKind = ""
	// ProgressSessionStarted is the window of a session that has had no
	// observable progress since it was created: the column's default.
	ProgressSessionStarted ProgressKind = "session_started"
	// ProgressPRCreated: a pull request the code host confirmed was opened
	// for the session (the session actor's recordPRArtifact, when it
	// inserts the session's new 'pr' artifact; never a shadow-suppressed
	// synthetic ref, never a pull request recovered on a later turn).
	ProgressPRCreated ProgressKind = "pr_created"
	// ProgressPRMerged: a pull request of the session merged, at the code
	// host's own closed_at (the HMAC-verified `pull_request` webhook,
	// action "closed" with merged true).
	ProgressPRMerged ProgressKind = "pr_merged"
	// ProgressPersonResumed: the session guard admitted a person's act on
	// the session -- a prompt, a plan approval, a workflow decision,
	// through a human surface and not through an MCP grant (OriginPerson).
	ProgressPersonResumed ProgressKind = "person_resumed"
)

// ProgressKinds is every kind a writer stores, in the order §40.3 names
// them; ProgressSinceMeasured, stored as NULL, is not among them.
func ProgressKinds() []ProgressKind {
	return []ProgressKind{ProgressSessionStarted, ProgressPRCreated, ProgressPRMerged, ProgressPersonResumed}
}

// MarksProgress reports whether the guard's admission of a turn of origin
// is a person's resumption of the session: true for OriginPerson alone.
// An automatic producer, a turn an MCP client or a bot-attributed caller
// asked for (OriginAutomatic) and a queued turn's dispatch (OriginDispatch)
// are not, so none of them opens a new window.
func MarksProgress(origin Origin) bool {
	return origin == OriginPerson
}

package turn

// EndMetricReasonNone is the reason a completed turn is counted under on
// turn_end_total (technical plan §51.3): it failed for no reason.
const EndMetricReasonNone = "none"

// endReasonsCounted are the end reasons a turn's end is counted under as
// they are: a turn given up on for a reason of its own never ran, and its
// end is neither a provider's failure nor the agent's, so it is kept apart
// from never_started.
var endReasonsCounted = map[string]bool{
	EndReasonContextMoved: true,
	EndReasonSpendCap:     true,
	EndReasonNoProgress:   true,
}

// EndMetricReason is the reason turn_end_total counts a turn's end under,
// for the machine's edge from from through trig and the turn's end_reason
// (nil when it has none): EndMetricReasonNone for an edge to Completed;
// the turn's end reason when it is one of the closed list (context_moved,
// spend_cap, no_progress); otherwise the FailureReason the edge implies
// (cancelled, failed, timeout, never_started). The values form one closed
// list, never a provider's message. It returns ("", false) for an edge the
// machine does not have or one that ends nothing.
func EndMetricReason(from State, trig Trigger, endReason *string) (string, bool) {
	to, ok := transitions[from][trig]
	if !ok || !IsTerminal(to) {
		return "", false
	}
	if to == StateCompleted {
		return EndMetricReasonNone, true
	}
	if endReason != nil && endReasonsCounted[*endReason] {
		return *endReason, true
	}
	reason, ok := DeriveFailureReason(from, trig)
	if !ok {
		return "", false
	}
	return string(reason), true
}

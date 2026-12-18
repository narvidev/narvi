package reviewpost

import "github.com/narvidev/narvi/internal/domain/review"

// Presence is how a finding stands in one verdict's history (§21.5): the
// verdict reported it, or it did not and the finding still held the pull
// request when the verdict was posted. A finding that is neither has no
// row in that verdict's history: absence, never a "dropped" record, since a
// verdict is told not to restate an open finding.
type Presence string

// The two Presence values.
const (
	// PresenceReported is a finding the verdict's payload carried, new or
	// restated.
	PresenceReported Presence = "reported"
	// PresenceCarriedOver is a stored finding the verdict did not report
	// that held the pull request for anyone (blocking, or resting on what
	// the reviewer could not read) when it was posted: one the verdict's
	// class counted without restating it (FindingsView.CarriedOver).
	PresenceCarriedOver Presence = "carried_over"
)

// VerdictFinding is one row of a verdict's finding history
// (review_verdict_findings, migrations/000207): what that verdict said or
// counted of one finding identity, at the time. The verdict's own row
// carries its head, time, kind, attempt and shadow flag.
type VerdictFinding struct {
	IdentityHash string
	Presence     Presence
	// Severity is the severity this verdict published (reported) or
	// counted (carried over).
	Severity review.RiskLevel
	// Status and Standing are the stored finding's, as the tally read them
	// right after this verdict's upserts; nil when no stored finding backs
	// the row (a delta verdict, §24.8, upserts none).
	Status   *FindingStatus
	Standing *Standing
	// Source and AdditionCheck are a reported finding's, as its payload
	// and the server's resolution gave them; empty on a carried-over row.
	Source        FindingSource
	AdditionCheck AdditionCheck
	// FirstPublication is true when this verdict's upsert created the
	// stored finding. A finding whose history has no such row was first
	// published before the history existed, or by a verdict that recorded
	// none (one with no head): its history is incomplete.
	FirstPublication bool
}

// VerdictFindings builds one verdict's history rows from what the verdict
// endpoint computed in the verdict's transaction: view (BuildFindingsView,
// its Reported and CarriedOver), stored (every stored finding of the pull
// request, read after the verdict's upserts, the rows the tally read) and
// inserted (the identities this verdict's upserts created). It returns one
// row per reported finding, in payload order, then one per carried-over
// finding, in the store's order. An identity reported twice is recorded
// once, as first reported: the payload's identities are distinct once
// validated, and a history write must never fail a verdict that posted.
func VerdictFindings(view FindingsView, stored []StoredFinding, inserted map[string]bool) []VerdictFinding {
	byHash := make(map[string]StoredFinding, len(stored))
	for _, s := range stored {
		byHash[s.IdentityHash] = s
	}
	out := make([]VerdictFinding, 0, len(view.Reported)+len(view.CarriedOver))
	seen := make(map[string]bool, len(view.Reported)+len(view.CarriedOver))
	for _, f := range view.Reported {
		if seen[f.IdentityHash] {
			continue
		}
		seen[f.IdentityHash] = true
		row := VerdictFinding{
			IdentityHash:     f.IdentityHash,
			Presence:         PresenceReported,
			Severity:         f.Severity,
			Source:           f.Source,
			AdditionCheck:    f.AdditionCheck,
			FirstPublication: inserted[f.IdentityHash],
		}
		if s, ok := byHash[f.IdentityHash]; ok {
			status, standing := s.Status, s.Standing()
			row.Status, row.Standing = &status, &standing
		}
		out = append(out, row)
	}
	for _, s := range view.CarriedOver {
		if seen[s.IdentityHash] {
			continue
		}
		seen[s.IdentityHash] = true
		status, standing := s.Status, s.Standing()
		out = append(out, VerdictFinding{
			IdentityHash: s.IdentityHash,
			Presence:     PresenceCarriedOver,
			Severity:     s.Severity,
			Status:       &status,
			Standing:     &standing,
		})
	}
	return out
}

package reviewpost

import "github.com/narvidev/narvi/internal/domain/review"

// Presence is how a finding stands in one verdict's history (§21.5): the
// verdict reported it; it did not and the finding still held the pull
// request when the verdict was posted; or it did neither and stated an
// outcome for it (§22.1.2's amendment). A finding that is none of these has
// no row in that verdict's history: absence, never a "dropped" record, since
// a verdict is told not to restate an open finding.
type Presence string

// The three Presence values.
const (
	// PresenceReported is a finding the verdict's payload carried, new or
	// restated.
	PresenceReported Presence = "reported"
	// PresenceCarriedOver is a stored finding the verdict did not report
	// that held the pull request for anyone (blocking, or resting on what
	// the reviewer could not read) when it was posted: one the verdict's
	// class counted without restating it (FindingsView.CarriedOver).
	PresenceCarriedOver Presence = "carried_over"
	// PresenceAnswered is a finding the verdict's turn was given in its
	// already-answered block, that the verdict neither reported nor
	// carried over, and for which it stated an outcome
	// (PostReviewVerdictRequest.findingOutcomes, matched by MatchOutcomes).
	PresenceAnswered Presence = "answered"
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
	// Outcome is what this verdict stated about the finding, matched
	// against the set its turn was given (MatchOutcomes); "" when it stated
	// none. It records what the verdict said, on a row of any presence,
	// whether or not anything acts on it: nothing does yet.
	Outcome Outcome
	// DefectClass, DefectClassVersion and RepairScope (§26.1) are what
	// fails, the class list it was named under and how wide the fix must
	// be: as this verdict reported them on a reported row, as the stored
	// publication holds them on a carried-over or answered one. "" and 0
	// when none was named.
	DefectClass        review.DefectClass
	DefectClassVersion int
	RepairScope        review.RepairScope
	// RethinkEscalated is whether the server asked for a rethink of a
	// reported finding (EscalateRepairScopes), whatever RepairScope says:
	// true or false on every reported row of a verdict that judges
	// (RethinkInput.Judges), nil on every other row, which the rule did not
	// judge.
	RethinkEscalated *bool
}

// VerdictFindings builds one verdict's history rows from what the verdict
// endpoint computed in the verdict's transaction: view (BuildFindingsView,
// its Reported and CarriedOver), stored (every stored finding of the pull
// request, read after the verdict's upserts, the rows the tally read),
// inserted (the identities this verdict's upserts created), judged (whether
// each reported finding was judged for a rethink, RethinkInput.Judges, whose
// answer is its stored row's) and outcomes
// (the verdict's stated outcomes, matched against the set its turn was
// given, MatchOutcomes). It returns one row per reported finding, in
// payload order, then one per carried-over finding, in the store's order,
// then one answered row per matched outcome whose finding has neither, in
// outcomes' order, with the stored finding's severity, status and
// standing. An outcome is recorded on its finding's row whatever the row's
// presence. A matched outcome with no stored finding behind it writes no
// row: it has no severity to record, and the store never deletes a
// finding, so the endpoint never meets one. An identity reported twice is
// recorded once, as first reported: the payload's identities are distinct
// once validated, and a history write must never fail a verdict that
// posted.
func VerdictFindings(view FindingsView, stored []StoredFinding, inserted map[string]bool, judged bool, outcomes []MatchedOutcome) []VerdictFinding {
	byHash := make(map[string]StoredFinding, len(stored))
	for _, s := range stored {
		byHash[s.IdentityHash] = s
	}
	outcomeOf := make(map[string]Outcome, len(outcomes))
	for _, o := range outcomes {
		if _, dup := outcomeOf[o.IdentityHash]; !dup {
			outcomeOf[o.IdentityHash] = o.Outcome
		}
	}
	out := make([]VerdictFinding, 0, len(view.Reported)+len(view.CarriedOver)+len(outcomes))
	seen := make(map[string]bool, len(view.Reported)+len(view.CarriedOver)+len(outcomes))
	for _, f := range view.Reported {
		if seen[f.IdentityHash] {
			continue
		}
		seen[f.IdentityHash] = true
		row := VerdictFinding{
			IdentityHash:       f.IdentityHash,
			Presence:           PresenceReported,
			Severity:           f.Severity,
			Source:             f.Source,
			AdditionCheck:      f.AdditionCheck,
			FirstPublication:   inserted[f.IdentityHash],
			Outcome:            outcomeOf[f.IdentityHash],
			DefectClass:        f.DefectClass,
			DefectClassVersion: f.DefectClassVersion,
			RepairScope:        f.RepairScope,
		}
		if s, ok := byHash[f.IdentityHash]; ok {
			status, standing := s.Status, s.Standing()
			row.Status, row.Standing = &status, &standing
		}
		if judged {
			escalated := byHash[f.IdentityHash].RethinkAfterIdentity != ""
			row.RethinkEscalated = &escalated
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
			IdentityHash:       s.IdentityHash,
			Presence:           PresenceCarriedOver,
			Severity:           s.Severity,
			Status:             &status,
			Standing:           &standing,
			Outcome:            outcomeOf[s.IdentityHash],
			DefectClass:        s.DefectClass,
			DefectClassVersion: s.DefectClassVersion,
			RepairScope:        s.RepairScope,
		})
	}
	for _, o := range outcomes {
		if seen[o.IdentityHash] {
			continue
		}
		s, ok := byHash[o.IdentityHash]
		if !ok {
			continue
		}
		seen[o.IdentityHash] = true
		status, standing := s.Status, s.Standing()
		out = append(out, VerdictFinding{
			IdentityHash:       s.IdentityHash,
			Presence:           PresenceAnswered,
			Severity:           s.Severity,
			Status:             &status,
			Standing:           &standing,
			Outcome:            o.Outcome,
			DefectClass:        s.DefectClass,
			DefectClassVersion: s.DefectClassVersion,
			RepairScope:        s.RepairScope,
		})
	}
	return out
}

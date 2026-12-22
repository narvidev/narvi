package reviewpost

import (
	"fmt"

	"github.com/narvidev/narvi/internal/domain/review"
)

// This file decides when a defect class that comes back after a fix asks
// for a rethink (technical plan §26.1): a whole verdict reports a finding
// of the class of another finding of the same pull request whose fix
// already reached the head, so fixing one more place is not what the author
// is asked for. It is pure: the verdict endpoint reads the stored rows and
// writes each escalation beside the reviewer's own scope, which stays as
// reported. Nothing here, and nothing that reads its result, decides a
// severity, a standing, a count, the verdict's class or a merge.

// RepairEscalation is one reported finding whose repair scope the server
// raises to rethink, and why.
type RepairEscalation struct {
	// IdentityHash is the reported finding.
	IdentityHash string
	// AfterIdentityHash is the earlier finding the comment names: the
	// first raised of those that matched.
	AfterIdentityHash string
	// AfterHeadSHA is the head that finding's fix reached
	// (StoredFinding.FixedHeadSHA), "" when none is recorded.
	AfterHeadSHA string
	// OthersMatched is how many more fixed findings matched.
	OthersMatched int
}

// EscalateRepairScopes returns the escalations of one verdict, in
// reported's order. whole is whether the verdict is whole (§21.1b's one
// rule); any other verdict escalates nothing. reported is the verdict's own
// findings; stored is every finding of the pull request as stored after the
// verdict's upserts and its status decisions (DecideFindingStatuses), so a
// fix this verdict confirms counts and one it ends does not.
//
// A reported finding escalates when it is medium or high, names a class,
// does not rest on what the reviewer could not read and is not an
// unverified counter-review addition, and another stored finding
//
//   - has a fix that reached the head (fixReachedHead),
//   - names the same class, compared as the current list names both
//     (review.CanonicalDefectClass), and
//   - was last raised before the reported one was first raised: two
//     findings raised together, one of them fixed since, are not a class
//     that came back.
func EscalateRepairScopes(whole bool, reported []Finding, stored []StoredFinding) []RepairEscalation {
	return escalateRepairScopes(whole, reported, stored, review.CanonicalDefectClass)
}

// escalateRepairScopes is EscalateRepairScopes over a given reading of a
// class under the current list, so a test can describe a list version this
// build does not render.
func escalateRepairScopes(whole bool, reported []Finding, stored []StoredFinding, canonical func(int, review.DefectClass) (review.DefectClass, bool)) []RepairEscalation {
	if !whole {
		return nil
	}
	byHash := make(map[string]StoredFinding, len(stored))
	for _, s := range stored {
		byHash[s.IdentityHash] = s
	}
	var out []RepairEscalation
	for _, f := range reported {
		if !mediumOrHigh(f.Severity) || f.CouldNotRead != nil || f.UnverifiedAddition() {
			continue
		}
		class, ok := canonical(f.DefectClassVersion, f.DefectClass)
		if !ok {
			continue
		}
		raised := byHash[f.IdentityHash].FirstSeenAt
		var first StoredFinding
		matched := 0
		for _, s := range stored {
			if s.IdentityHash == f.IdentityHash || !fixReachedHead(s.Status) || !s.LastSeenAt.Before(raised) {
				continue
			}
			if c, ok := canonical(s.DefectClassVersion, s.DefectClass); !ok || c != class {
				continue
			}
			if matched == 0 || raisedBefore(s, first) {
				first = s
			}
			matched++
		}
		if matched == 0 {
			continue
		}
		out = append(out, RepairEscalation{
			IdentityHash:      f.IdentityHash,
			AfterIdentityHash: first.IdentityHash,
			AfterHeadSHA:      first.FixedHeadSHA,
			OthersMatched:     matched - 1,
		})
	}
	return out
}

// raisedBefore orders two findings by when each was first raised, then by
// identity: findings one verdict first published share one timestamp, which
// the store returns in no fixed order.
func raisedBefore(a, b StoredFinding) bool {
	if !a.FirstSeenAt.Equal(b.FirstSeenAt) {
		return a.FirstSeenAt.Before(b.FirstSeenAt)
	}
	return a.IdentityHash < b.IdentityHash
}

// RethinkCause is what the comment says of the earlier finding behind an
// escalation.
type RethinkCause struct {
	// IdentityHash is the earlier finding, and HeadSHA the head its fix
	// reached, "" when none is recorded.
	IdentityHash string
	HeadSHA      string
	// FilePath is the earlier finding's file, "" when it is not shown:
	// reviewer text no live verdict published, on a live delivery
	// (FindingsView.ForLiveDelivery).
	FilePath string
	// LiveReported is the earlier finding's (StoredFinding.LiveReported).
	LiveReported bool
	// OthersMatched is how many more fixed findings matched, known only
	// to the verdict that made the escalation: 0 for one an earlier
	// verdict made.
	OthersMatched int
}

// RethinkCauses is the cause of every escalation stored holds, by the
// escalated finding's identity hash; nil when it holds none. made is this
// verdict's own escalations, whose counts the store does not keep.
func RethinkCauses(stored []StoredFinding, made []RepairEscalation) map[string]RethinkCause {
	byHash := make(map[string]StoredFinding, len(stored))
	for _, s := range stored {
		byHash[s.IdentityHash] = s
	}
	others := make(map[string]int, len(made))
	for _, e := range made {
		others[e.IdentityHash] = e.OthersMatched
	}
	var causes map[string]RethinkCause
	for _, s := range stored {
		if s.RethinkAfterIdentity == "" {
			continue
		}
		if causes == nil {
			causes = make(map[string]RethinkCause)
		}
		earlier := byHash[s.RethinkAfterIdentity]
		causes[s.IdentityHash] = RethinkCause{
			IdentityHash:  s.RethinkAfterIdentity,
			HeadSHA:       s.RethinkAfterHeadSHA,
			FilePath:      earlier.FilePath,
			LiveReported:  earlier.LiveReported,
			OthersMatched: others[s.IdentityHash],
		}
	}
	return causes
}

// rethinkNote is the comment's note on an escalated finding: that the
// approach is what to reconsider, the class that came back, the earlier
// finding and the head its fix reached, and what the review itself said.
// The path and the locator are reviewer text, each in a code span nothing
// in it can close; the rest is server text.
func rethinkNote(f Finding, c RethinkCause) string {
	earlier := "finding `" + escapeFilePathForCodeSpan(shortIdentity(c.IdentityHash)) + "`"
	if c.FilePath != "" {
		earlier += " (`" + escapeFilePathForCodeSpan(c.FilePath) + "`)"
	}
	fixed := "was fixed (head not recorded)"
	if c.HeadSHA != "" {
		fixed = "was fixed at `" + escapeFilePathForCodeSpan(shortIdentity(c.HeadSHA)) + "`"
	}
	switch {
	case c.OthersMatched == 1:
		fixed += ", and 1 other finding of this class was fixed too"
	case c.OthersMatched > 1:
		fixed += fmt.Sprintf(", and %d other findings of this class were fixed too", c.OthersMatched)
	}
	said := ""
	switch {
	case f.RepairScope == review.RepairScopePattern:
		said = "; the review said pattern: `" + storedTextInCodeSpan(f.RepairLocator) + "`"
	case f.RepairScope != "":
		said = "; the review said " + string(f.RepairScope)
	}
	return " _(repair: rethink the approach, not this place; its class, " + review.DefectClassLabel(f.DefectClass) + ", came back after " + earlier + " " + fixed + said + ")_"
}

package reviewpost

import (
	"fmt"
	"time"

	"github.com/narvidev/narvi/internal/domain/review"
)

// This file decides when a defect class that comes back after a fix asks
// for a rethink (technical plan §26.1): a whole verdict raises a finding of
// the class of another finding of the same pull request whose fix the
// review had before it, so fixing one more place is not what the author is
// asked for. It is pure: the verdict endpoint reads the stored rows and
// writes each escalation beside the reviewer's own scope, which stays as
// reported. Nothing here, and nothing that reads its result, decides a
// severity, a standing, a count, the verdict's class or a merge.

// RethinkInput is what EscalateRepairScopes reads of one verdict post.
type RethinkInput struct {
	// Whole is true when the verdict is whole (§21.1b's one rule), and
	// Newest when its attempt is the pull request's newest, as
	// FindingStatusInput.Newest reads it. Only a verdict that is both
	// judges its findings; any other neither escalates one nor ends an
	// escalation.
	Whole  bool
	Newest bool
	// AttemptCreatedAt is when the verdict's attempt was created. Its head
	// is read before that, then its diff and its prompt composed, so a fix
	// recorded in between reads as one the review had, which it did not
	// (technical plan §26.1 names the window).
	AttemptCreatedAt time.Time
	// Head is the verdict's head, "" when its turn recorded none.
	Head string
	// Reported is the verdict's own findings, and New the identities of
	// those no earlier verdict had published.
	Reported []Finding
	New      map[string]bool
	// Stored is every finding of the pull request as stored after the
	// verdict's upserts and its status decisions (DecideFindingStatuses),
	// so a fix this verdict confirms counts and one it ends does not.
	Stored []StoredFinding
}

// Judges reports whether the verdict judges its findings for a rethink.
func (in RethinkInput) Judges() bool { return in.Whole && in.Newest }

// hadFix reports whether the reviewed code held s's fix: the fix reached
// the very head reviewed (this verdict's own confirmation included), or was
// recorded before the attempt was created. A fix with no date, recorded by
// a binary that kept none, is not known to have been there.
func (in RethinkInput) hadFix(s StoredFinding) bool {
	if in.Head != "" && s.FixedHeadSHA == in.Head {
		return true
	}
	return !s.FixedAt.IsZero() && s.FixedAt.Before(in.AttemptCreatedAt)
}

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
	// OthersMatched is how many more fixed findings matched; 0 for an
	// escalation a restatement keeps.
	OthersMatched int
}

// EscalateRepairScopes returns the escalations that stand after one
// verdict on the findings it reported, in their order. A verdict that does
// not judge (RethinkInput.Judges) returns none, and its caller leaves the
// stored ones as they are.
//
// Only a finding that may ask for one (mayAskRethink) escalates. One the
// verdict raises for the first time escalates when another stored finding
//
//   - has a fix that reached the head (fixReachedHead), which the reviewed
//     code held (RethinkInput.hadFix), and
//   - names the same class (sameReturningClass).
//
// One an earlier verdict had already published did not come back now: it
// keeps the escalation it has while that still reads true (rethinkHolds),
// and gains none. So neither two findings raised
// together, one of them fixed since, nor one a review raised before it
// could see the fix, ever read as a class that came back.
func EscalateRepairScopes(in RethinkInput) []RepairEscalation {
	return escalateRepairScopes(in, review.CanonicalDefectClass)
}

// canonicalClass reads a class of a list version under the current list
// (review.CanonicalDefectClass).
type canonicalClass func(int, review.DefectClass) (review.DefectClass, bool)

// escalateRepairScopes is EscalateRepairScopes over a given reading of a
// class under the current list, so a test can describe a list version this
// build does not render.
func escalateRepairScopes(in RethinkInput, canonical canonicalClass) []RepairEscalation {
	if !in.Judges() {
		return nil
	}
	byHash := make(map[string]StoredFinding, len(in.Stored))
	for _, s := range in.Stored {
		byHash[s.IdentityHash] = s
	}
	var out []RepairEscalation
	for _, f := range in.Reported {
		row := byHash[f.IdentityHash]
		if !in.New[f.IdentityHash] {
			if rethinkHolds(row, byHash[row.RethinkAfterIdentity], canonical) {
				out = append(out, RepairEscalation{IdentityHash: f.IdentityHash, AfterIdentityHash: row.RethinkAfterIdentity, AfterHeadSHA: row.RethinkAfterHeadSHA})
			}
			continue
		}
		if !mayAskRethink(row) {
			continue
		}
		var first StoredFinding
		matched := 0
		for _, s := range in.Stored {
			if s.IdentityHash == f.IdentityHash || !fixReachedHead(s.Status) || !in.hadFix(s) || !sameReturningClass(f, s.Finding, canonical) {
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

// mayAskRethink reports whether s is a finding a rethink can be asked of:
// medium or high, not dismissed by a person, not resting on what the
// reviewer could not read, and not an unverified counter-review addition.
func mayAskRethink(s StoredFinding) bool {
	return mediumOrHigh(s.Severity) && s.Status != FindingStatusRebutted && s.CouldNotRead == nil && !s.UnverifiedAddition()
}

// rethinkHolds reports whether the escalation row holds, made after
// earlier's fix, still reads true: row may still ask for a rethink, that very
// fix still holds, and the two are still of one class. earlier fixed again,
// at another head, is another fix: the one row's class came back after did
// not hold, and row was raised before the new one.
func rethinkHolds(row, earlier StoredFinding, canonical canonicalClass) bool {
	return mayAskRethink(row) && fixReachedHead(earlier.Status) && earlier.FixedHeadSHA == row.RethinkAfterHeadSHA &&
		sameReturningClass(row.Finding, earlier.Finding, canonical)
}

// sameReturningClass reports whether a and b name one defect class, as
// canonical reads both under the current list. A finding whose kind implies
// its class (review.ImpliedDefectClass: a sentinel's) matches nothing: the
// reviewer never chose that class, so two of them say what kind of finding
// each is, not that one cause came back.
func sameReturningClass(a, b Finding, canonical canonicalClass) bool {
	for _, f := range []Finding{a, b} {
		if f.SentinelKind == nil {
			continue
		}
		if _, implied := review.ImpliedDefectClass(string(*f.SentinelKind)); implied {
			return false
		}
	}
	classA, okA := canonical(a.DefectClassVersion, a.DefectClass)
	classB, okB := canonical(b.DefectClassVersion, b.DefectClass)
	return okA && okB && classA == classB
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

// RethinkCauses is the cause of every escalation stored holds that still
// reads true, by the escalated finding's identity hash; nil when there is
// none. A finding's escalation outlives what happens between the verdicts
// that judge it, so the comment leaves out one the next of them would end
// (rethinkHolds). made is this verdict's own escalations, whose counts the store does
// not keep.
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
		earlier := byHash[s.RethinkAfterIdentity]
		if s.RethinkAfterIdentity == "" || !rethinkHolds(s, earlier, review.CanonicalDefectClass) {
			continue
		}
		if causes == nil {
			causes = make(map[string]RethinkCause)
		}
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

// maxNotePathRunes bounds the earlier finding's path in a note: every
// escalated finding repeats it, and no payload bounds a path's length.
const maxNotePathRunes = 160

// endOfPath is path when it fits a note, and its end after an ellipsis when
// it does not: the end names the file.
func endOfPath(path string) string {
	runes := []rune(path)
	if len(runes) <= maxNotePathRunes {
		return path
	}
	return "…" + string(runes[len(runes)-maxNotePathRunes:])
}

// rethinkNote is the comment's note on an escalated finding: that the
// approach is what to reconsider, the class that came back, the earlier
// finding and the head its fix reached, and what the review itself said.
// The path and the locator are reviewer text, each in a code span nothing
// in it can close; the rest is server text.
func rethinkNote(f Finding, c RethinkCause) string {
	earlier := "finding `" + escapeFilePathForCodeSpan(shortIdentity(c.IdentityHash)) + "`"
	if c.FilePath != "" {
		earlier += " (`" + escapeFilePathForCodeSpan(endOfPath(c.FilePath)) + "`)"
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

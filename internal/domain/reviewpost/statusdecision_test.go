package reviewpost_test

import (
	"reflect"
	"testing"

	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestJudgeCodeChange pins how a finding's code change is judged, per file,
// by blob (§22.1.2's amendment): changed only when, against every baseline,
// the blob differs or the file is gone at the verdict's head; anything that
// cannot be told reads unread, which never confirms.
func TestJudgeCodeChange(t *testing.T) {
	at := func(blob string) reviewpost.FileRead {
		return reviewpost.FileRead{Read: true, Exists: true, BlobSHA: blob}
	}
	gone := reviewpost.FileRead{Read: true}
	unread := reviewpost.FileRead{}
	for _, tc := range []struct {
		name      string
		head      reviewpost.FileRead
		baselines []reviewpost.FileRead
		want      reviewpost.CodeChange
	}{
		{"the blob differs", at("b2"), []reviewpost.FileRead{at("b1")}, reviewpost.CodeChanged},
		{"the same blob", at("b1"), []reviewpost.FileRead{at("b1")}, reviewpost.CodeUnchanged},
		{"the file gone at the head", gone, []reviewpost.FileRead{at("b1")}, reviewpost.CodeChanged},
		{"the head not read", unread, []reviewpost.FileRead{at("b1")}, reviewpost.CodeChangeUnread},
		{"a baseline not read (a failed read, a timeout, no head recorded)", at("b2"), []reviewpost.FileRead{unread}, reviewpost.CodeChangeUnread},
		{"the file absent where it was raised", at("b2"), []reviewpost.FileRead{gone}, reviewpost.CodeChangeUnread},
		{"absent at both", gone, []reviewpost.FileRead{gone}, reviewpost.CodeChangeUnread},
		{"no baseline", at("b2"), nil, reviewpost.CodeChangeUnread},
		{"a rebutted finding, changed against both", at("b3"), []reviewpost.FileRead{at("b1"), at("b2")}, reviewpost.CodeChanged},
		{"a rebutted finding, unchanged since the rebuttal", at("b2"), []reviewpost.FileRead{at("b1"), at("b2")}, reviewpost.CodeUnchanged},
		{"a rebutted finding, unchanged since it was raised", at("b1"), []reviewpost.FileRead{at("b1"), at("b2")}, reviewpost.CodeUnchanged},
		{"a rebutted finding whose rebuttal head is not read", at("b3"), []reviewpost.FileRead{at("b1"), unread}, reviewpost.CodeChangeUnread},
		{"a new commit back to the code of an earlier stated head (a revert)", at("b1"), []reviewpost.FileRead{at("b1"), at("b2"), at("b3")}, reviewpost.CodeUnchanged},
		{"changed against every stated head", at("b4"), []reviewpost.FileRead{at("b1"), at("b2"), at("b3")}, reviewpost.CodeChanged},
		{"one stated head not read", at("b4"), []reviewpost.FileRead{at("b1"), unread, at("b3")}, reviewpost.CodeChangeUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := reviewpost.JudgeCodeChange(tc.head, tc.baselines); got != tc.want {
				t.Errorf("JudgeCodeChange = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestDecideFindingStatuses is the one table for a confirmation and its
// lapse (§22.1.2's amendment). A finding is confirmed fixed only when every
// guard holds -- a whole verdict, the outcome fixed (so its turn was given
// it), not reported by the same verdict, a status that holds or a person
// answered, its code changed, its history complete, a known head where it
// was never stated -- and each guard failing alone leaves it as it is.
// Rule (a): a finding whose fix was confirmed, applied or merged returns to
// open at a head where it was stated, whatever the verdict's kind; at an
// unstated head, and for a finding whose fix has not landed, nothing moves.
// A verdict that is not its pull request's newest decides nothing, and one
// whose attempt is not the newest created confirms nothing but still ends a
// fix at a head where the finding was stated.
func TestDecideFindingStatuses(t *testing.T) {
	const head, earlier = "sha-head", "sha-earlier"
	confirmable := func() reviewpost.FindingStatusFacts {
		return reviewpost.FindingStatusFacts{
			IdentityHash: "f", Status: reviewpost.FindingStatusOpen, Outcome: reviewpost.OutcomeFixed,
			CodeChange: reviewpost.CodeChanged, StatedHeads: []string{earlier}, HistoryComplete: true,
		}
	}
	with := func(edit func(*reviewpost.FindingStatusFacts)) reviewpost.FindingStatusFacts {
		f := confirmable()
		edit(&f)
		return f
	}
	to := func(from, to reviewpost.FindingStatus) []reviewpost.StatusChange {
		return []reviewpost.StatusChange{{IdentityHash: "f", From: from, To: to}}
	}
	for _, tc := range []struct {
		name  string
		whole bool
		head  string
		facts reviewpost.FindingStatusFacts
		want  []reviewpost.StatusChange
	}{
		{"every guard holds: confirmed from open", true, head, confirmable(), to(reviewpost.FindingStatusOpen, reviewpost.FindingStatusFixed)},
		{"every guard holds: confirmed from rebutted", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.Status = reviewpost.FindingStatusRebutted }), to(reviewpost.FindingStatusRebutted, reviewpost.FindingStatusFixed)},
		{"every guard holds: confirmed from fix_recorded", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.Status = reviewpost.FindingStatusFixRecorded }), to(reviewpost.FindingStatusFixRecorded, reviewpost.FindingStatusFixed)},
		{"not whole (unknown, NULL)", false, head, confirmable(), nil},
		{"no head", true, "", confirmable(), nil},
		{"no outcome: the verdict was silent", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.Outcome = "" }), nil},
		{"reported by the same verdict", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.Reported = true }), nil},
		{"a fix pending", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.Status = reviewpost.FindingStatusFixPending }), nil},
		{"a fix pull request open", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.Status = reviewpost.FindingStatusFixOpen }), nil},
		{"already fixed, stated fixed again", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.Status = reviewpost.FindingStatusFixed }), nil},
		{"a suggestion applied", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.Status = reviewpost.FindingStatusFixApplied }), nil},
		{"code unchanged", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.CodeChange = reviewpost.CodeUnchanged }), nil},
		{"code unread", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.CodeChange = reviewpost.CodeChangeUnread }), nil},
		{"history incomplete", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.HistoryComplete = false }), nil},
		{"a head where it was stated", true, head, with(func(f *reviewpost.FindingStatusFacts) { f.StatedHeads = []string{earlier, head} }), nil},
		{"rule (a): fixed at a stated head reopens", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixed, StatedHeads: []string{head}}, to(reviewpost.FindingStatusFixed, reviewpost.FindingStatusOpen)},
		{"rule (a): fix_applied at a stated head reopens", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixApplied, StatedHeads: []string{head}}, to(reviewpost.FindingStatusFixApplied, reviewpost.FindingStatusOpen)},
		{"rule (a): fix_merged at a stated head reopens", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixMerged, StatedHeads: []string{head}}, to(reviewpost.FindingStatusFixMerged, reviewpost.FindingStatusOpen)},
		{"rule (a) holds for any kind", false, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixed, StatedHeads: []string{head}}, to(reviewpost.FindingStatusFixed, reviewpost.FindingStatusOpen)},
		{"rule (a), even stated fixed again", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixed, Outcome: reviewpost.OutcomeFixed, CodeChange: reviewpost.CodeChanged, HistoryComplete: true, StatedHeads: []string{head}}, to(reviewpost.FindingStatusFixed, reviewpost.FindingStatusOpen)},
		{"fixed at an unstated head stays", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixed, StatedHeads: []string{earlier}}, nil},
		{"fixed, no head", true, "", reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixed, StatedHeads: []string{""}}, nil},
		{"fixed and reported: the upsert's", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixed, Reported: true, StatedHeads: []string{head}}, nil},
		{"a fix pending at a stated head stays", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixPending, StatedHeads: []string{head}}, nil},
		{"open at a stated head stays", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusOpen, StatedHeads: []string{head}}, nil},
		{"rebutted at a stated head stays", true, head, reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusRebutted, StatedHeads: []string{head}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := reviewpost.DecideFindingStatuses(reviewpost.FindingStatusInput{Whole: tc.whole, Newest: true, NewestCreated: true, Head: tc.head, Findings: []reviewpost.FindingStatusFacts{tc.facts}})
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("DecideFindingStatuses = %+v, want %+v", got, tc.want)
			}
		})
	}

	// An older attempt's verdict, posted after a newer one was recorded,
	// moves nothing: neither the confirmation every other guard allows, nor
	// the lapse at a head where the finding was stated.
	for _, tc := range []struct {
		name  string
		facts reviewpost.FindingStatusFacts
	}{
		{"a confirmation", confirmable()},
		{"the lapse of a confirmed fix", reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixed, StatedHeads: []string{head}}},
		{"the lapse of an applied suggestion", reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixApplied, StatedHeads: []string{head}}},
	} {
		t.Run("not the newest: "+tc.name, func(t *testing.T) {
			if got := reviewpost.DecideFindingStatuses(reviewpost.FindingStatusInput{Whole: true, NewestCreated: true, Head: head, Findings: []reviewpost.FindingStatusFacts{tc.facts}}); got != nil {
				t.Errorf("DecideFindingStatuses = %+v, want nothing", got)
			}
		})
	}

	// A review attempt created since the verdict's was given the finding
	// as it stood then: the verdict confirms nothing, every other guard
	// holding, and still ends a fix at a head where the finding was stated.
	t.Run("an attempt created since: no confirmation", func(t *testing.T) {
		if got := reviewpost.DecideFindingStatuses(reviewpost.FindingStatusInput{Whole: true, Newest: true, Head: head, Findings: []reviewpost.FindingStatusFacts{confirmable()}}); got != nil {
			t.Errorf("DecideFindingStatuses = %+v, want nothing", got)
		}
	})
	t.Run("an attempt created since: the lapse still holds", func(t *testing.T) {
		lapse := reviewpost.FindingStatusFacts{IdentityHash: "f", Status: reviewpost.FindingStatusFixed, StatedHeads: []string{head}}
		if got, want := reviewpost.DecideFindingStatuses(reviewpost.FindingStatusInput{Whole: true, Newest: true, Head: head, Findings: []reviewpost.FindingStatusFacts{lapse}}), to(reviewpost.FindingStatusFixed, reviewpost.FindingStatusOpen); !reflect.DeepEqual(got, want) {
			t.Errorf("DecideFindingStatuses = %+v, want %+v", got, want)
		}
	})

	// Several findings: each decided alone, in the input's order.
	got := reviewpost.DecideFindingStatuses(reviewpost.FindingStatusInput{Whole: true, Newest: true, NewestCreated: true, Head: head, Findings: []reviewpost.FindingStatusFacts{
		{IdentityHash: "lapses", Status: reviewpost.FindingStatusFixApplied, StatedHeads: []string{head}},
		{IdentityHash: "silent", Status: reviewpost.FindingStatusOpen, CodeChange: reviewpost.CodeChanged, HistoryComplete: true},
		{IdentityHash: "confirmed", Status: reviewpost.FindingStatusOpen, Outcome: reviewpost.OutcomeFixed, CodeChange: reviewpost.CodeChanged, HistoryComplete: true},
	}})
	want := []reviewpost.StatusChange{
		{IdentityHash: "lapses", From: reviewpost.FindingStatusFixApplied, To: reviewpost.FindingStatusOpen},
		{IdentityHash: "confirmed", From: reviewpost.FindingStatusOpen, To: reviewpost.FindingStatusFixed},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("DecideFindingStatuses over three findings = %+v, want %+v", got, want)
	}
}

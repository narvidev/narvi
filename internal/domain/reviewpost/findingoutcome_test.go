package reviewpost_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// outcomes returns n fixed outcomes with distinct, well-formed ids.
func outcomes(n int) []reviewpost.FindingOutcome {
	out := make([]reviewpost.FindingOutcome, n)
	for i := range out {
		out[i] = reviewpost.FindingOutcome{ID: fmt.Sprintf("%012x", i), Outcome: reviewpost.OutcomeFixed}
	}
	return out
}

// TestValidateVerdictInput_FindingOutcomes pins what a verdict's
// findingOutcomes may hold (§22.1.2's amendment): refused only when
// malformed -- an id that is not 12 lowercase hexadecimal characters, an
// outcome other than fixed, an id named twice, more than 200 entries --
// and never for being absent or empty.
func TestValidateVerdictInput_FindingOutcomes(t *testing.T) {
	fixed := reviewpost.OutcomeFixed
	tests := []struct {
		name     string
		outcomes []reviewpost.FindingOutcome
		wantErr  error
	}{
		{"absent", nil, nil},
		{"empty", []reviewpost.FindingOutcome{}, nil},
		{"one fixed", []reviewpost.FindingOutcome{{ID: "0123456789ab", Outcome: fixed}}, nil},
		{"200 entries", outcomes(200), nil},
		{"201 entries", outcomes(201), reviewpost.ErrTooManyFindingOutcomes},
		{"an empty id", []reviewpost.FindingOutcome{{ID: "", Outcome: fixed}}, reviewpost.ErrInvalidFindingOutcomeID},
		{"an id of 11 characters", []reviewpost.FindingOutcome{{ID: "0123456789a", Outcome: fixed}}, reviewpost.ErrInvalidFindingOutcomeID},
		{"an id of 13 characters", []reviewpost.FindingOutcome{{ID: "0123456789abc", Outcome: fixed}}, reviewpost.ErrInvalidFindingOutcomeID},
		{"a full identity hash", []reviewpost.FindingOutcome{{ID: strings.Repeat("0123456789abcdef", 4), Outcome: fixed}}, reviewpost.ErrInvalidFindingOutcomeID},
		{"an uppercase id", []reviewpost.FindingOutcome{{ID: "0123456789AB", Outcome: fixed}}, reviewpost.ErrInvalidFindingOutcomeID},
		{"an id that is not hexadecimal", []reviewpost.FindingOutcome{{ID: "0123456789ag", Outcome: fixed}}, reviewpost.ErrInvalidFindingOutcomeID},
		{"an id with a character before 0", []reviewpost.FindingOutcome{{ID: "0123456789a/", Outcome: fixed}}, reviewpost.ErrInvalidFindingOutcomeID},
		{"an id with a character after f", []reviewpost.FindingOutcome{{ID: "0123456789a{", Outcome: fixed}}, reviewpost.ErrInvalidFindingOutcomeID},
		{"a missing outcome", []reviewpost.FindingOutcome{{ID: "0123456789ab"}}, reviewpost.ErrInvalidFindingOutcome},
		{"an unknown outcome", []reviewpost.FindingOutcome{{ID: "0123456789ab", Outcome: "still_present"}}, reviewpost.ErrInvalidFindingOutcome},
		{"an outcome in capitals", []reviewpost.FindingOutcome{{ID: "0123456789ab", Outcome: "FIXED"}}, reviewpost.ErrInvalidFindingOutcome},
		{"an id named twice", []reviewpost.FindingOutcome{{ID: "0123456789ab", Outcome: fixed}, {ID: "ba9876543210", Outcome: fixed}, {ID: "0123456789ab", Outcome: fixed}}, reviewpost.ErrDuplicateFindingOutcome},
		{"a well-formed entry after a malformed one", []reviewpost.FindingOutcome{{ID: "bad", Outcome: fixed}, {ID: "0123456789ab", Outcome: "nope"}}, reviewpost.ErrInvalidFindingOutcomeID},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			in.FindingOutcomes = tc.outcomes
			err := reviewpost.ValidateVerdictInput(in)
			if tc.wantErr == nil {
				if err != nil {
					t.Errorf("ValidateVerdictInput() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, tc.wantErr) {
				t.Errorf("ValidateVerdictInput() = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestValidateVerdictInput_FindingOutcomesCheckedLast proves the outcome
// checks were appended to the end of the fixed order: a payload that
// already fails an earlier check keeps reporting that error.
func TestValidateVerdictInput_FindingOutcomesCheckedLast(t *testing.T) {
	in := validInput()
	in.AdditionsFactCheck = "garbled"
	in.FindingOutcomes = []reviewpost.FindingOutcome{{ID: "bad", Outcome: "nope"}}
	if err := reviewpost.ValidateVerdictInput(in); !errors.Is(err, reviewpost.ErrInvalidAdditionsFactCheck) {
		t.Errorf("ValidateVerdictInput() = %v, want %v (the earlier check first)", err, reviewpost.ErrInvalidAdditionsFactCheck)
	}
}

// TestMatchOutcomes pins how a posted outcome is resolved against the set
// its turn was given (§22.1.2's amendment): an id matches the one given
// identity it is the 12-character leading part of; an id that names none,
// one that names two, one of another length and a second entry for a
// finding already matched are ignored and returned, in payload order; the
// matches come back in the given set's order; a turn given nothing matches
// nothing.
func TestMatchOutcomes(t *testing.T) {
	const (
		h1 = "0123456789ab" + "0000000000000000000000000000000000000000000000000000"
		h2 = "0123456789ab" + "ffffffffffffffffffffffffffffffffffffffffffffffffffff"
		h3 = "aaaaaaaaaaaa" + "1111111111111111111111111111111111111111111111111111"
		h4 = "bbbbbbbbbbbb" + "2222222222222222222222222222222222222222222222222222"
	)
	fixed := reviewpost.OutcomeFixed
	of := func(ids ...string) []reviewpost.FindingOutcome {
		out := make([]reviewpost.FindingOutcome, len(ids))
		for i, id := range ids {
			out[i] = reviewpost.FindingOutcome{ID: id, Outcome: fixed}
		}
		return out
	}
	match := func(hashes ...string) []reviewpost.MatchedOutcome {
		out := make([]reviewpost.MatchedOutcome, len(hashes))
		for i, h := range hashes {
			out[i] = reviewpost.MatchedOutcome{IdentityHash: h, Outcome: fixed}
		}
		return out
	}
	tests := []struct {
		name        string
		outcomes    []reviewpost.FindingOutcome
		given       []string
		wantMatched []reviewpost.MatchedOutcome
		wantIgnored []string
	}{
		{"no outcome", nil, []string{h3}, nil, nil},
		{"one match", of("aaaaaaaaaaaa"), []string{h3, h4}, match(h3), nil},
		{"matches in the given set's order", of("bbbbbbbbbbbb", "aaaaaaaaaaaa"), []string{h3, h4}, match(h3, h4), nil},
		{"an id naming no given finding", of("cccccccccccc", "aaaaaaaaaaaa"), []string{h3}, match(h3), []string{"cccccccccccc"}},
		{"an id naming two given findings", of("0123456789ab", "aaaaaaaaaaaa"), []string{h1, h2, h3}, match(h3), []string{"0123456789ab"}},
		{"a shorter leading part", of("aaaaaaaaaaa"), []string{h3}, nil, []string{"aaaaaaaaaaa"}},
		{"a longer leading part", of("aaaaaaaaaaaa1"), []string{h3}, nil, []string{"aaaaaaaaaaaa1"}},
		{"the full identity hash", of(h3), []string{h3}, nil, []string{h3}},
		{"the same id twice", of("aaaaaaaaaaaa", "aaaaaaaaaaaa"), []string{h3}, match(h3), []string{"aaaaaaaaaaaa"}},
		{"a given identity listed twice", of("aaaaaaaaaaaa"), []string{h3, h3}, match(h3), nil},
		{"a turn given nothing (NULL)", of("aaaaaaaaaaaa"), nil, nil, []string{"aaaaaaaaaaaa"}},
		{"a turn given nothing (empty)", of("aaaaaaaaaaaa"), []string{}, nil, []string{"aaaaaaaaaaaa"}},
		{"a given identity shorter than an id", of("abc"), []string{"abc"}, nil, []string{"abc"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			matched, ignored := reviewpost.MatchOutcomes(tc.outcomes, tc.given)
			if !reflect.DeepEqual(matched, tc.wantMatched) {
				t.Errorf("matched = %+v, want %+v", matched, tc.wantMatched)
			}
			if !reflect.DeepEqual(ignored, tc.wantIgnored) {
				t.Errorf("ignored = %v, want %v", ignored, tc.wantIgnored)
			}
		})
	}
}

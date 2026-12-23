package reviewengine_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

func TestPreflight(t *testing.T) {
	tests := []struct {
		name   string
		light  bool
		head   string // the bundle's head; head when ""
		mutate func(t *testing.T, rec *reviewengine.RunRecord, in *reviewpost.VerdictInput)
		err    error  // nil for a record the preflight passes
		field  string // for ErrRunRecordInvalid, the field the refusal names
	}{
		{name: "deep, every pass ran"},
		{name: "light", light: true},
		{name: "any engine digest of the right shape: the host knows no expected one", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			r.EngineDigest = digest2
		}},
		{name: "another head", head: other, err: reviewengine.ErrRunRecordCommit},
		{name: "the head in upper case", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			r.CheckedOutCommit = strings.ToUpper(head)
		}, err: reviewengine.ErrRunRecordCommit},
		{name: "the head and one character more", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			r.CheckedOutCommit = head + "0"
		}, err: reviewengine.ErrRunRecordCommit},
		{name: "a bundle with no head refuses every record", head: "-", err: reviewengine.ErrRunRecordCommit},
		{name: "the structure", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			dropPass(r, reviewengine.PassPrimary)
		}, err: reviewengine.ErrRunRecordInvalid, field: "passes"},
		{name: "a disagreement with the payload", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.FactCheckKilled = 2
		}, err: reviewengine.ErrRunRecordInvalid, field: "factCheckKilled"},
		{name: "the commit before the structure", head: other, mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			dropPass(r, reviewengine.PassPrimary)
		}, err: reviewengine.ErrRunRecordCommit},
		{name: "the structure before the agreement", mutate: func(t *testing.T, r *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			pass(t, r, reviewengine.PassSynthesis).Reason = ptr("budget")
			in.FactCheckKilled = 2
		}, err: reviewengine.ErrRunRecordInvalid, field: "synthesis"},
		{name: "the payload's depth sets the rules: a deep record read light", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			*in = lightInput()
			in.FactCheckKilled = 1
		}, err: reviewengine.ErrRunRecordInvalid, field: "architecture_recap"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, in := deepRecord(), deepInput()
			if tt.light {
				rec, in = lightRecord(), lightInput()
			}
			h := head
			switch tt.head {
			case "":
			case "-":
				h = ""
			default:
				h = tt.head
			}
			if tt.mutate != nil {
				tt.mutate(t, &rec, &in)
			}
			err := reviewengine.Preflight(rec, in, h)
			switch {
			case tt.err == nil && err != nil:
				t.Fatalf("got %v, want the record passed", err)
			case tt.err != nil && !errors.Is(err, tt.err):
				t.Fatalf("got %v, want %v", err, tt.err)
			case tt.field != "":
				wantInvalid(t, err, tt.field)
			}
		})
	}
}

// TestPreflight_AgreesWithTheIngest: for every record the ingest refuses
// on its commit, structure or agreement, the preflight refuses it with the
// same error, so a host never posts what its own check could have caught.
func TestPreflight_AgreesWithTheIngest(t *testing.T) {
	mutations := map[string]func(t *testing.T, r *reviewengine.RunRecord, in *reviewpost.VerdictInput){
		"another commit": func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) { r.CheckedOutCommit = other },
		"a malformed commit": func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			r.CheckedOutCommit = head[:39]
		},
		"no primary": func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			dropPass(r, reviewengine.PassPrimary)
		},
		"a negative count": func(t *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			pass(t, r, reviewengine.PassFactCheck).Killed = ptr(-1)
		},
		"a kill count apart": func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.AdditionsFactCheckKilled = 0
		},
		"counter-review half": func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.CounterReview = "skipped"
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			rec, in := deepRecord(), deepInput()
			mutate(t, &rec, &in)
			_, ingest := reviewengine.ReadRunRecord(rec, in, reviewengine.AttemptFacts{Head: head}, everyPassRelayed())
			pre := reviewengine.Preflight(rec, in, head)
			if ingest == nil || pre == nil || ingest.Error() != pre.Error() {
				t.Fatalf("ingest %v, preflight %v: want the same refusal", ingest, pre)
			}
		})
	}
}

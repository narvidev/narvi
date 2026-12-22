package reviewengine_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

func ptr[T any](v T) *T { return &v }

const (
	head    = "0123456789abcdef0123456789abcdef01234567"
	other   = "89abcdef0123456789abcdef0123456789abcdef"
	hex64   = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	digest  = "sha256:" + hex64
	digest2 = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
)

// deepRecord is a deep run where every pass ran.
func deepRecord() reviewengine.RunRecord {
	return reviewengine.RunRecord{
		CheckedOutCommit: head,
		EngineDigest:     digest,
		PromptHashes:     map[string]string{"instruction-deep": digest, "already-answered": digest2},
		Passes: []reviewengine.PassRecord{
			{Pass: reviewengine.PassPrimary, Status: reviewengine.StatusRan, Model: ptr("claude-opus-5"), InputSha256: ptr(hex64)},
			{Pass: reviewengine.PassFactCheck, Status: reviewengine.StatusRan, InputFindings: ptr(4), Killed: ptr(1)},
			{Pass: reviewengine.PassArchitectureRecap, Status: reviewengine.StatusRan},
			{Pass: reviewengine.PassCounterReview, Status: reviewengine.StatusRan, Model: ptr("gpt-5.5"), InputFindings: ptr(3), Killed: ptr(1), Added: ptr(2)},
			{Pass: reviewengine.PassAdditionsFactCheck, Status: reviewengine.StatusRan, InputFindings: ptr(2), Killed: ptr(1)},
			{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusRan},
		},
	}
}

func deepInput() reviewpost.VerdictInput {
	return reviewpost.VerdictInput{
		ReviewDepth:              reviewtriage.DepthDeep,
		FactCheck:                reviewpost.FactCheckDone,
		FactCheckKilled:          1,
		CounterReview:            review.CounterReviewDone,
		AdditionsFactCheck:       reviewpost.FactCheckDone,
		AdditionsFactCheckKilled: 1,
	}
}

// lightRecord is a light run: the deep-path passes listed skipped with
// light_path, the additions' fact-check left out.
func lightRecord() reviewengine.RunRecord {
	return reviewengine.RunRecord{
		CheckedOutCommit: head,
		EngineDigest:     digest,
		PromptHashes:     map[string]string{},
		Passes: []reviewengine.PassRecord{
			{Pass: reviewengine.PassPrimary, Status: reviewengine.StatusRan},
			{Pass: reviewengine.PassFactCheck, Status: reviewengine.StatusRan, InputFindings: ptr(2), Killed: ptr(0)},
			{Pass: reviewengine.PassArchitectureRecap, Status: reviewengine.StatusSkipped, Reason: ptr("light_path")},
			{Pass: reviewengine.PassCounterReview, Status: reviewengine.StatusSkipped, Reason: ptr("light_path")},
			{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusRan},
		},
	}
}

func lightInput() reviewpost.VerdictInput {
	return reviewpost.VerdictInput{ReviewDepth: reviewtriage.DepthLight, FactCheck: reviewpost.FactCheckDone}
}

func everyPassRelayed() reviewengine.RelayLedger {
	calls := map[reviewengine.Pass]int{}
	for _, p := range reviewengine.Passes() {
		calls[p] = 1
	}
	return reviewengine.RelayLedger{Read: true, Calls: calls}
}

// pass returns a pointer to the record's entry for p, failing when absent.
func pass(t *testing.T, rec *reviewengine.RunRecord, p reviewengine.Pass) *reviewengine.PassRecord {
	t.Helper()
	for i := range rec.Passes {
		if rec.Passes[i].Pass == p {
			return &rec.Passes[i]
		}
	}
	t.Fatalf("no %s pass in the fixture", p)
	return nil
}

func dropPass(rec *reviewengine.RunRecord, p reviewengine.Pass) {
	kept := rec.Passes[:0]
	for _, q := range rec.Passes {
		if q.Pass != p {
			kept = append(kept, q)
		}
	}
	rec.Passes = kept
}

// wantInvalid checks err wraps ErrRunRecordInvalid and names field.
func wantInvalid(t *testing.T, err error, field string) {
	t.Helper()
	if !errors.Is(err, reviewengine.ErrRunRecordInvalid) {
		t.Fatalf("got %v, want ErrRunRecordInvalid naming %q", err, field)
	}
	if !strings.Contains(err.Error(), field) {
		t.Fatalf("got %q, want it to name %q", err, field)
	}
}

func TestValidateRunRecord(t *testing.T) {
	tests := []struct {
		name   string
		light  bool
		depth  reviewtriage.ReviewDepth // overrides the fixture's depth when set
		mutate func(t *testing.T, rec *reviewengine.RunRecord)
		field  string // "" for a valid record
	}{
		{name: "deep, every pass ran"},
		{name: "light, deep passes skipped with light_path", light: true},
		{name: "light, deep passes absent", light: true, mutate: func(_ *testing.T, r *reviewengine.RunRecord) {
			dropPass(r, reviewengine.PassArchitectureRecap)
			dropPass(r, reviewengine.PassCounterReview)
		}},
		{name: "only the primary", mutate: func(_ *testing.T, r *reviewengine.RunRecord) {
			r.Passes = r.Passes[:1]
		}},
		{name: "a skipped pass may state its input", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassAdditionsFactCheck) = reviewengine.PassRecord{Pass: reviewengine.PassAdditionsFactCheck, Status: reviewengine.StatusSkipped, Reason: ptr("budget"), InputFindings: ptr(2)}
		}},
		{name: "a failed pass with its reason", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassSynthesis) = reviewengine.PassRecord{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusFailed, Reason: ptr("model_error")}
		}},
		{name: "engine digest without sha256:", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { r.EngineDigest = hex64 }, field: "engineDigest"},
		{name: "engine digest upper case", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { r.EngineDigest = strings.ToUpper(digest) }, field: "engineDigest"},
		{name: "prompt unit name upper case", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { r.PromptHashes["Primary"] = digest }, field: "promptHashes, unit 0 in name order: name"},
		{name: "prompt unit name starting with a hyphen", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { r.PromptHashes["-x"] = digest }, field: "promptHashes"},
		{name: "prompt unit name of 64 bytes", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { r.PromptHashes[strings.Repeat("a", 64)] = digest }},
		{name: "prompt unit name of 65 bytes", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { r.PromptHashes[strings.Repeat("a", 65)] = digest }, field: "promptHashes"},
		{name: "prompt hash malformed", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { r.PromptHashes["primary"] = "sha256:abc" }, field: "promptHashes, unit 2 in name order: hash"},
		{name: "64 prompt units", mutate: func(_ *testing.T, r *reviewengine.RunRecord) {
			r.PromptHashes = map[string]string{}
			for i := range 64 {
				r.PromptHashes[fmt.Sprintf("unit-%d", i)] = digest
			}
		}},
		{name: "65 prompt units", mutate: func(_ *testing.T, r *reviewengine.RunRecord) {
			r.PromptHashes = map[string]string{}
			for i := range 65 {
				r.PromptHashes[fmt.Sprintf("unit-%d", i)] = digest
			}
		}, field: "promptHashes"},
		{name: "no pass", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { r.Passes = nil }, field: "passes"},
		{name: "an unknown pass", mutate: func(_ *testing.T, r *reviewengine.RunRecord) {
			r.Passes = append(r.Passes, reviewengine.PassRecord{Pass: "lint", Status: reviewengine.StatusRan})
		}, field: "passes[6].pass"},
		{name: "a pass listed twice", mutate: func(_ *testing.T, r *reviewengine.RunRecord) {
			r.Passes = append(r.Passes, r.Passes[1])
		}, field: "passes[6] (fact_check)"},
		{name: "no primary", mutate: func(_ *testing.T, r *reviewengine.RunRecord) { dropPass(r, reviewengine.PassPrimary) }, field: "no primary"},
		{name: "primary skipped", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassPrimary) = reviewengine.PassRecord{Pass: reviewengine.PassPrimary, Status: reviewengine.StatusSkipped, Reason: ptr("budget")}
		}, field: "passes[0] (primary).status"},
		{name: "primary failed", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassPrimary) = reviewengine.PassRecord{Pass: reviewengine.PassPrimary, Status: reviewengine.StatusFailed, Reason: ptr("deadline")}
		}, field: "passes[0] (primary).status"},
		{name: "not_run posted by a host", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassSynthesis).Status = reviewengine.NotRun
		}, field: "passes[5] (synthesis).status"},
		{name: "an empty status", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassSynthesis).Status = ""
		}, field: "passes[5] (synthesis).status"},
		{name: "skipped without a reason", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassSynthesis) = reviewengine.PassRecord{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusSkipped}
		}, field: "passes[5] (synthesis).reason"},
		{name: "failed without a reason", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassSynthesis) = reviewengine.PassRecord{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusFailed}
		}, field: "passes[5] (synthesis).reason"},
		{name: "ran with a reason", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassSynthesis).Reason = ptr("budget")
		}, field: "passes[5] (synthesis).reason"},
		{name: "an unknown reason", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassSynthesis) = reviewengine.PassRecord{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusSkipped, Reason: ptr("tired")}
		}, field: "passes[5] (synthesis).reason"},
		{name: "an empty reason", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassSynthesis) = reviewengine.PassRecord{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusSkipped, Reason: ptr("")}
		}, field: "passes[5] (synthesis).reason"},
		{name: "a deep pass ran on light", light: true, mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassCounterReview) = reviewengine.PassRecord{Pass: reviewengine.PassCounterReview, Status: reviewengine.StatusRan, InputFindings: ptr(1), Killed: ptr(0), Added: ptr(0)}
		}, field: "passes[3] (counter_review)"},
		{name: "a deep pass skipped for budget on light", light: true, mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassArchitectureRecap).Reason = ptr("budget")
		}, field: "passes[2] (architecture_recap)"},
		{name: "the additions' fact-check ran on light", light: true, mutate: func(_ *testing.T, r *reviewengine.RunRecord) {
			r.Passes = append(r.Passes, reviewengine.PassRecord{Pass: reviewengine.PassAdditionsFactCheck, Status: reviewengine.StatusRan, InputFindings: ptr(0), Killed: ptr(0)})
		}, field: "passes[5] (additions_fact_check)"},
		{name: "light_path on the deep path", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassArchitectureRecap) = reviewengine.PassRecord{Pass: reviewengine.PassArchitectureRecap, Status: reviewengine.StatusSkipped, Reason: ptr("light_path")}
		}, field: "light_path on the deep path"},
		{name: "light_path at an unknown depth is the deep path", depth: "x", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassArchitectureRecap) = reviewengine.PassRecord{Pass: reviewengine.PassArchitectureRecap, Status: reviewengine.StatusSkipped, Reason: ptr("light_path")}
		}, field: "light_path on the deep path"},
		{name: "light_path on a pass the light path runs", light: true, mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassFactCheck) = reviewengine.PassRecord{Pass: reviewengine.PassFactCheck, Status: reviewengine.StatusSkipped, Reason: ptr("light_path")}
		}, field: "passes[1] (fact_check).reason"},
		{name: "light_path on a failed pass", light: true, mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassCounterReview).Status = reviewengine.StatusFailed
		}, field: "passes[3] (counter_review).reason"},
		{name: "an empty model", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).Model = ptr("")
		}, field: "passes[0] (primary).model"},
		{name: "a model of 200 bytes", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).Model = ptr(strings.Repeat("\u00e9", 100))
		}},
		{name: "a model of 201 bytes", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).Model = ptr(strings.Repeat("\u00e9", 100) + "m")
		}, field: "passes[0] (primary).model"},
		{name: "a model with a line break", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).Model = ptr("claude\nopus")
		}, field: "passes[0] (primary).model"},
		{name: "a model with a zero-width space", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).Model = ptr("claude\u200bopus")
		}, field: "passes[0] (primary).model"},
		{name: "a model with a no-break space", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).Model = ptr("claude\u00a0opus")
		}, field: "passes[0] (primary).model"},
		{name: "a model that is not UTF-8", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).Model = ptr("claude\xff")
		}, field: "passes[0] (primary).model"},
		{name: "a model in printable non-ASCII text", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).Model = ptr("modèle 5")
		}},
		{name: "an input hash in upper case", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).InputSha256 = ptr(strings.ToUpper(hex64))
		}, field: "passes[0] (primary).inputSha256"},
		{name: "an input hash of 63 characters", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).InputSha256 = ptr(hex64[1:])
		}, field: "passes[0] (primary).inputSha256"},
		{name: "negative inputFindings", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassFactCheck).InputFindings = ptr(-1)
		}, field: "passes[1] (fact_check).inputFindings"},
		{name: "negative killed", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassFactCheck).Killed = ptr(-1)
		}, field: "passes[1] (fact_check).killed"},
		{name: "negative added", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassCounterReview).Added = ptr(-1)
		}, field: "passes[3] (counter_review).added"},
		{name: "killed over inputFindings", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassFactCheck).Killed = ptr(5)
		}, field: "passes[1] (fact_check).killed"},
		{name: "killed equal to inputFindings", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassFactCheck).Killed = ptr(4)
		}},
		{name: "added outside the counter-review", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassFactCheck).Added = ptr(1)
		}, field: "passes[1] (fact_check).added"},
		{name: "killed on a pass that checks no findings", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassSynthesis).Killed = ptr(0)
		}, field: "passes[5] (synthesis).killed"},
		{name: "inputFindings on the primary", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassPrimary).InputFindings = ptr(0)
		}, field: "passes[0] (primary).inputFindings"},
		{name: "a fact-check that ran without inputFindings", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassFactCheck).InputFindings = nil
		}, field: "passes[1] (fact_check).inputFindings"},
		{name: "a fact-check that ran without killed", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassFactCheck).Killed = nil
		}, field: "passes[1] (fact_check).killed"},
		{name: "a counter-review that ran without added", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			pass(t, r, reviewengine.PassCounterReview).Added = nil
		}, field: "passes[3] (counter_review).added"},
		{name: "killed on a pass that did not run", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassAdditionsFactCheck) = reviewengine.PassRecord{Pass: reviewengine.PassAdditionsFactCheck, Status: reviewengine.StatusSkipped, Reason: ptr("budget"), InputFindings: ptr(2), Killed: ptr(0)}
		}, field: "passes[4] (additions_fact_check).killed"},
		{name: "added on a counter-review that did not run", mutate: func(t *testing.T, r *reviewengine.RunRecord) {
			*pass(t, r, reviewengine.PassCounterReview) = reviewengine.PassRecord{Pass: reviewengine.PassCounterReview, Status: reviewengine.StatusSkipped, Reason: ptr("budget"), Added: ptr(0)}
		}, field: "passes[3] (counter_review).added"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, depth := deepRecord(), reviewtriage.DepthDeep
			if tt.light {
				rec, depth = lightRecord(), reviewtriage.DepthLight
			}
			if tt.depth != "" {
				depth = tt.depth
			}
			if tt.mutate != nil {
				tt.mutate(t, &rec)
			}
			err := reviewengine.ValidateRunRecord(rec, depth)
			if tt.field == "" {
				if err != nil {
					t.Fatalf("got %v, want a valid record", err)
				}
				return
			}
			wantInvalid(t, err, tt.field)
		})
	}
}

func TestCheckAgreement(t *testing.T) {
	tests := []struct {
		name   string
		light  bool
		mutate func(t *testing.T, rec *reviewengine.RunRecord, in *reviewpost.VerdictInput)
		field  string
	}{
		{name: "deep, both say every pass ran"},
		{name: "light, both say the fact-check ran", light: true},
		{name: "fact-check done, pass skipped", mutate: func(t *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			*pass(t, r, reviewengine.PassFactCheck) = reviewengine.PassRecord{Pass: reviewengine.PassFactCheck, Status: reviewengine.StatusSkipped, Reason: ptr("no_input")}
		}, field: "passes (fact_check)"},
		{name: "fact-check done, pass absent", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			dropPass(r, reviewengine.PassFactCheck)
		}, field: "passes (fact_check)"},
		{name: "fact-check skipped, pass ran", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.FactCheck, in.FactCheckKilled = reviewpost.FactCheckSkipped, 0
		}, field: "passes (fact_check)"},
		{name: "both say the fact-check skipped", mutate: func(t *testing.T, r *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.FactCheck, in.FactCheckKilled = reviewpost.FactCheckSkipped, 0
			*pass(t, r, reviewengine.PassFactCheck) = reviewengine.PassRecord{Pass: reviewengine.PassFactCheck, Status: reviewengine.StatusSkipped, Reason: ptr("no_input")}
		}},
		{name: "factCheckKilled differs from the pass", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.FactCheckKilled = 2
		}, field: "passes (fact_check).killed"},
		{name: "factCheckKilled under the pass's killed", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.FactCheckKilled = 0
		}, field: "passes (fact_check).killed"},
		{name: "counter-review done, pass skipped", mutate: func(t *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			*pass(t, r, reviewengine.PassCounterReview) = reviewengine.PassRecord{Pass: reviewengine.PassCounterReview, Status: reviewengine.StatusSkipped, Reason: ptr("budget")}
		}, field: "passes (counter_review)"},
		{name: "counter-review skipped, pass ran", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.CounterReview = review.CounterReviewSkipped
		}, field: "passes (counter_review)"},
		{name: "light: counterReview is not compared", light: true, mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.CounterReview = review.CounterReviewDone
		}},
		{name: "an unknown depth: counterReview is compared", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.ReviewDepth = ""
			in.CounterReview = review.CounterReviewSkipped
		}, field: "passes (counter_review)"},
		{name: "additions done, pass absent", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput) {
			dropPass(r, reviewengine.PassAdditionsFactCheck)
		}, field: "passes (additions_fact_check)"},
		{name: "additions absent, pass ran", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.AdditionsFactCheck, in.AdditionsFactCheckKilled = "", 0
		}, field: "passes (additions_fact_check)"},
		{name: "additionsFactCheckKilled differs from the pass", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.AdditionsFactCheckKilled = 0
		}, field: "passes (additions_fact_check).killed"},
		{name: "additionsFactCheckKilled over the pass's killed", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput) {
			in.AdditionsFactCheckKilled = 2
		}, field: "passes (additions_fact_check).killed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, in := deepRecord(), deepInput()
			if tt.light {
				rec, in = lightRecord(), lightInput()
			}
			if tt.mutate != nil {
				tt.mutate(t, &rec, &in)
			}
			err := reviewengine.CheckAgreement(rec, in)
			if tt.field == "" {
				if err != nil {
					t.Fatalf("got %v, want agreement", err)
				}
				return
			}
			wantInvalid(t, err, tt.field)
		})
	}
}

func TestReadRunRecord(t *testing.T) {
	tests := []struct {
		name   string
		light  bool
		mutate func(t *testing.T, rec *reviewengine.RunRecord, in *reviewpost.VerdictInput, at *reviewengine.AttemptFacts, ledger *reviewengine.RelayLedger)
		err    error
		errHas []string
		check  func(t *testing.T, r reviewengine.Reading)
	}{
		{name: "deep, every pass relayed", check: func(t *testing.T, r reviewengine.Reading) {
			if len(r.Passes) != 6 {
				t.Fatalf("got %d passes, want 6", len(r.Passes))
			}
			for _, p := range r.Passes {
				if p.Claimed != reviewengine.StatusRan || p.Read != reviewengine.StatusRan || p.Calls != 1 {
					t.Fatalf("%s: got %+v, want claimed and read ran with 1 call", p.Pass, p)
				}
			}
			if !r.CounterReviewCorroborated || r.AdditionsTrace != reviewpost.AdditionsTraceRunFound || r.FactCheckCorroborated == nil || !*r.FactCheckCorroborated {
				t.Fatalf("got slots %v %q %v, want every one confirmed", r.CounterReviewCorroborated, r.AdditionsTrace, r.FactCheckCorroborated)
			}
		}},
		{name: "another commit", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			r.CheckedOutCommit = other
		}, err: reviewengine.ErrRunRecordCommit, errHas: []string{other, head}},
		{name: "the commit in upper case", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			r.CheckedOutCommit = strings.ToUpper(head)
		}, err: reviewengine.ErrRunRecordCommit, errHas: []string{head}},
		{name: "a 39-character prefix of the head", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			r.CheckedOutCommit = head[:39]
		}, err: reviewengine.ErrRunRecordCommit},
		{name: "an attempt with no head", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, at *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			at.Head = ""
			r.CheckedOutCommit = ""
		}, err: reviewengine.ErrRunRecordCommit},
		{name: "the commit is checked before the structure", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			r.CheckedOutCommit = other
			r.Passes = nil
		}, err: reviewengine.ErrRunRecordCommit},
		{name: "another engine than the expected one", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, _ *reviewpost.VerdictInput, at *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			at.ExpectedDigest = digest2
		}, err: reviewengine.ErrRunRecordEngine, errHas: []string{digest, digest2}},
		{name: "the expected engine", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, _ *reviewpost.VerdictInput, at *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			at.ExpectedDigest = digest
		}},
		{name: "no expected engine: the digest is not compared", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, at *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			at.ExpectedDigest = ""
			r.EngineDigest = digest2
		}},
		{name: "the engine is checked before the structure", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, at *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			at.ExpectedDigest = digest2
			r.Passes = nil
		}, err: reviewengine.ErrRunRecordEngine},
		{name: "an invalid structure", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			dropPass(r, reviewengine.PassPrimary)
		}, err: reviewengine.ErrRunRecordInvalid},
		{name: "a disagreement with the payload", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			in.FactCheckKilled = 3
		}, err: reviewengine.ErrRunRecordInvalid},
		{name: "the structure is read at the payload's depth", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			in.ReviewDepth = reviewtriage.DepthLight
		}, err: reviewengine.ErrRunRecordInvalid},
		{name: "the relay's ledger unread", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			l.Read = false
		}, err: reviewengine.ErrRelayUnread},
		{name: "the structure is checked before the ledger", mutate: func(_ *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			l.Read = false
			dropPass(r, reviewengine.PassPrimary)
		}, err: reviewengine.ErrRunRecordInvalid},
		{name: "the agreement is checked before the ledger", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, in *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			l.Read = false
			in.FactCheckKilled = 3
		}, err: reviewengine.ErrRunRecordInvalid},
		{name: "the primary with no relayed call", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			l.Calls[reviewengine.PassPrimary] = 0
		}, err: reviewengine.ErrPrimaryNotRelayed},
		{name: "the fact-check claimed run with no relayed call", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			delete(l.Calls, reviewengine.PassFactCheck)
		}, check: func(t *testing.T, r reviewengine.Reading) {
			if got := readOf(t, r, reviewengine.PassFactCheck); got.Read != reviewengine.NotRun || got.Claimed != reviewengine.StatusRan {
				t.Fatalf("got %+v, want claimed ran, read not_run", got)
			}
			if r.FactCheckCorroborated == nil || *r.FactCheckCorroborated {
				t.Fatalf("got FactCheckCorroborated %v, want false", r.FactCheckCorroborated)
			}
			if !r.CounterReviewCorroborated {
				t.Fatal("the counter-review was relayed: want it corroborated")
			}
		}},
		{name: "the counter-review claimed run with no relayed call", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			l.Calls[reviewengine.PassCounterReview] = 0
		}, check: func(t *testing.T, r reviewengine.Reading) {
			if got := readOf(t, r, reviewengine.PassCounterReview); got.Read != reviewengine.NotRun {
				t.Fatalf("got %+v, want read not_run", got)
			}
			if r.CounterReviewCorroborated {
				t.Fatal("got CounterReviewCorroborated, want false")
			}
			if r.AdditionsTrace != reviewpost.AdditionsTraceNoRunFound {
				t.Fatalf("got AdditionsTrace %q, want no_run_found: the additions follow a counter-review that did not run", r.AdditionsTrace)
			}
		}},
		{name: "the additions' fact-check with no relayed call", mutate: func(_ *testing.T, _ *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			l.Calls[reviewengine.PassAdditionsFactCheck] = 0
		}, check: func(t *testing.T, r reviewengine.Reading) {
			if r.AdditionsTrace != reviewpost.AdditionsTraceNoRunFound {
				t.Fatalf("got AdditionsTrace %q, want no_run_found", r.AdditionsTrace)
			}
			if !r.CounterReviewCorroborated {
				t.Fatal("the counter-review was relayed: want it corroborated")
			}
		}},
		{name: "a pass claimed skipped with relayed calls stays skipped", mutate: func(t *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			*pass(t, r, reviewengine.PassArchitectureRecap) = reviewengine.PassRecord{Pass: reviewengine.PassArchitectureRecap, Status: reviewengine.StatusSkipped, Reason: ptr("budget")}
			l.Calls[reviewengine.PassArchitectureRecap] = 3
		}, check: func(t *testing.T, r reviewengine.Reading) {
			if got := readOf(t, r, reviewengine.PassArchitectureRecap); got.Read != reviewengine.StatusSkipped || got.Calls != 3 {
				t.Fatalf("got %+v, want read skipped with 3 calls", got)
			}
		}},
		{name: "a pass claimed skipped or failed with no call keeps its claim", mutate: func(t *testing.T, r *reviewengine.RunRecord, _ *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, l *reviewengine.RelayLedger) {
			*pass(t, r, reviewengine.PassArchitectureRecap) = reviewengine.PassRecord{Pass: reviewengine.PassArchitectureRecap, Status: reviewengine.StatusSkipped, Reason: ptr("budget")}
			*pass(t, r, reviewengine.PassSynthesis) = reviewengine.PassRecord{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusFailed, Reason: ptr("model_error")}
			delete(l.Calls, reviewengine.PassArchitectureRecap)
			l.Calls[reviewengine.PassSynthesis] = 0
		}, check: func(t *testing.T, r reviewengine.Reading) {
			if got := readOf(t, r, reviewengine.PassArchitectureRecap); got.Read != reviewengine.StatusSkipped || got.Calls != 0 {
				t.Fatalf("got %+v, want read skipped with no call", got)
			}
			if got := readOf(t, r, reviewengine.PassSynthesis); got.Read != reviewengine.StatusFailed || got.Calls != 0 {
				t.Fatalf("got %+v, want read failed with no call", got)
			}
		}},
		{name: "fact-check skipped: no measurement", mutate: func(t *testing.T, r *reviewengine.RunRecord, in *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			in.FactCheck, in.FactCheckKilled = reviewpost.FactCheckSkipped, 0
			*pass(t, r, reviewengine.PassFactCheck) = reviewengine.PassRecord{Pass: reviewengine.PassFactCheck, Status: reviewengine.StatusSkipped, Reason: ptr("no_input")}
		}, check: func(t *testing.T, r reviewengine.Reading) {
			if r.FactCheckCorroborated != nil {
				t.Fatalf("got FactCheckCorroborated %v, want nil", *r.FactCheckCorroborated)
			}
		}},
		{name: "counter-review skipped: not corroborated, additions unread", mutate: func(t *testing.T, r *reviewengine.RunRecord, in *reviewpost.VerdictInput, _ *reviewengine.AttemptFacts, _ *reviewengine.RelayLedger) {
			in.CounterReview = review.CounterReviewSkipped
			in.AdditionsFactCheck, in.AdditionsFactCheckKilled = "", 0
			*pass(t, r, reviewengine.PassCounterReview) = reviewengine.PassRecord{Pass: reviewengine.PassCounterReview, Status: reviewengine.StatusSkipped, Reason: ptr("budget")}
			dropPass(r, reviewengine.PassAdditionsFactCheck)
		}, check: func(t *testing.T, r reviewengine.Reading) {
			if r.CounterReviewCorroborated || r.AdditionsTrace != reviewpost.AdditionsTraceUnread {
				t.Fatalf("got %v %q, want false and unread", r.CounterReviewCorroborated, r.AdditionsTrace)
			}
		}},
		{name: "light: the deep-path slots stay at their zero values", light: true, check: func(t *testing.T, r reviewengine.Reading) {
			if r.CounterReviewCorroborated || r.AdditionsTrace != reviewpost.AdditionsTraceUnread {
				t.Fatalf("got %v %q, want false and unread", r.CounterReviewCorroborated, r.AdditionsTrace)
			}
			if r.FactCheckCorroborated == nil || !*r.FactCheckCorroborated {
				t.Fatalf("got FactCheckCorroborated %v, want true", r.FactCheckCorroborated)
			}
			if got := readOf(t, r, reviewengine.PassCounterReview); got.Read != reviewengine.StatusSkipped {
				t.Fatalf("got %+v, want read skipped", got)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, in := deepRecord(), deepInput()
			if tt.light {
				rec, in = lightRecord(), lightInput()
			}
			at := reviewengine.AttemptFacts{Head: head}
			ledger := everyPassRelayed()
			if tt.mutate != nil {
				tt.mutate(t, &rec, &in, &at, &ledger)
			}
			got, err := reviewengine.ReadRunRecord(rec, in, at, ledger)
			if tt.err != nil {
				if !errors.Is(err, tt.err) {
					t.Fatalf("got %v, want %v", err, tt.err)
				}
				for _, s := range tt.errHas {
					if !strings.Contains(err.Error(), s) {
						t.Fatalf("got %q, want it to name %s", err, s)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("got %v, want a reading", err)
			}
			if tt.check != nil {
				tt.check(t, got)
			}
		})
	}
}

func readOf(t *testing.T, r reviewengine.Reading, p reviewengine.Pass) reviewengine.PassReading {
	t.Helper()
	for _, pr := range r.Passes {
		if pr.Pass == p {
			return pr
		}
	}
	t.Fatalf("no reading for %s", p)
	return reviewengine.PassReading{}
}

// TestReadRunRecord_NotRelayedCounterReviewFloorsTheClass pins that a
// counter-review claimed run with no relayed call floors the class through
// BuildVerdict's own substitution, unchanged: the same payload reads auto
// when the counter-review was relayed and needs_human when it was not.
func TestReadRunRecord_NotRelayedCounterReviewFloorsTheClass(t *testing.T) {
	in := deepInput()
	in.RiskLevel = review.RiskLevelLow
	in.Premise = review.PremiseStateOK
	in.TestsCoverage = review.TestsCoverageStateAdequate
	in.DocsDrift = review.DocsDriftStateNone
	in.ProposedShippable = review.ProposedShippableAuto
	in.Digest = reviewpost.Digest{DescriptionAdequacy: review.DescriptionAdequacyOK}
	in.OpenFindings = review.OpenFindings{Known: true}

	class := func(t *testing.T, ledger reviewengine.RelayLedger) review.Shippable {
		t.Helper()
		reading, err := reviewengine.ReadRunRecord(deepRecord(), in, reviewengine.AttemptFacts{Head: head}, ledger)
		if err != nil {
			t.Fatal(err)
		}
		withSlots := in
		withSlots.CounterReviewCorroborated = reading.CounterReviewCorroborated
		withSlots.AdditionsTrace = reading.AdditionsTrace
		v, _ := reviewpost.BuildVerdict(withSlots)
		return v.Shippable
	}

	if got := class(t, everyPassRelayed()); got != review.ShippableAuto {
		t.Fatalf("relayed counter-review: got %q, want auto (the fixture must otherwise pass every floor)", got)
	}
	notRelayed := everyPassRelayed()
	notRelayed.Calls[reviewengine.PassCounterReview] = 0
	if got := class(t, notRelayed); got != review.ShippableNeedsHuman {
		t.Fatalf("counter-review not relayed: got %q, want needs_human", got)
	}
}

// TestReadRunRecord_ErrorsNeverQuoteHostText pins that a refusal names a
// field, never what the host wrote in it: a marker planted in every free
// text a record carries never appears in an error.
func TestReadRunRecord_ErrorsNeverQuoteHostText(t *testing.T) {
	const marker = "MARKER-7f3a"
	mutations := map[string]func(r *reviewengine.RunRecord){
		"reason": func(r *reviewengine.RunRecord) {
			r.Passes[5] = reviewengine.PassRecord{Pass: reviewengine.PassSynthesis, Status: reviewengine.StatusSkipped, Reason: ptr(marker)}
		},
		"pass":             func(r *reviewengine.RunRecord) { r.Passes[5].Pass = marker },
		"status":           func(r *reviewengine.RunRecord) { r.Passes[5].Status = marker },
		"inputSha256":      func(r *reviewengine.RunRecord) { r.Passes[0].InputSha256 = ptr(marker) },
		"prompt unit name": func(r *reviewengine.RunRecord) { r.PromptHashes[marker] = digest },
		"prompt hash":      func(r *reviewengine.RunRecord) { r.PromptHashes["primary"] = marker },
		// A lowercase marker passes the name's pattern, so the hash's
		// refusal is the one that could quote it.
		"prompt unit name with a bad hash": func(r *reviewengine.RunRecord) { r.PromptHashes[strings.ToLower(marker)] = "sha256:abc" },
		"engine digest":                    func(r *reviewengine.RunRecord) { r.EngineDigest = marker },
		"commit":                           func(r *reviewengine.RunRecord) { r.CheckedOutCommit = marker },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			rec := deepRecord()
			mutate(&rec)
			for _, expected := range []string{"", digest2} {
				_, err := reviewengine.ReadRunRecord(rec, deepInput(), reviewengine.AttemptFacts{Head: head, ExpectedDigest: expected}, everyPassRelayed())
				if err == nil {
					t.Fatal("got no error, want a refusal")
				}
				if strings.Contains(strings.ToLower(err.Error()), strings.ToLower(marker)) {
					t.Fatalf("the error quotes the host's text: %q", err)
				}
			}
		})
	}
}

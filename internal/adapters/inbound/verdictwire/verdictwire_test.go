package verdictwire_test

import (
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

func ptr[T any](v T) *T { return &v }

// happyBody is httpapi's validVerdictRequestJSON fixture, verbatim.
const happyBody = `{
		"riskLevel": "low",
		"premise": "ok",
		"blastRadius": [],
		"filesChanged": 3,
		"testsCoverage": "adequate",
		"docsDrift": "none",
		"proposedShippable": "auto",
		"summary": "Looks good overall, one minor nit below.",
		"digest": {
			"summary": "Adds a retry helper around the flaky upstream call and swaps every existing call site onto it.",
			"descriptionAdequacy": "ok",
			"adequacyExplanation": "The PR body accurately describes the retry helper this diff adds."
		},
		"factCheck": "done",
		"factCheckKilled": 0
	}`

// fullBody sets every field the wire carries, so a field the conversion
// dropped or misrouted shows up as a difference.
const fullBody = `{
	"riskLevel": "high", "premise": "questionable",
	"blastRadius": ["auth", "secrets", "data_layer"],
	"filesChanged": 9, "testsCoverage": "insufficient", "docsDrift": "found",
	"proposedShippable": "block", "summary": "s",
	"digest": {
		"summary": "d", "descriptionAdequacy": "misleading", "adequacyExplanation": "e",
		"stackRisks": "sr", "unverifiedLimits": "ul", "proposedBody": "pb", "contestedPoints": "cp",
		"archDecisions": [
			{"decision": "a", "rejectedAlternative": "b", "conventionConformance": "c"},
			{"decision": null},
			{}
		]
	},
	"counterReview": "done", "factCheck": "done", "factCheckKilled": 2,
	"additionsFactCheck": "done", "additionsFactCheckKilled": 1,
	"findings": [
		{"severity": "high", "filePath": "a/b.go", "line": 12, "description": "x", "suggestedFix": "diff", "source": "primary"},
		{"severity": "low", "filePath": "c.go", "description": "y", "sentinelKind": "coverage", "source": "counter_review"},
		{"severity": "medium", "filePath": "d.go", "line": 0, "description": "z"}
	],
	"findingOutcomes": [
		{"id": "0123456789ab", "outcome": "fixed"},
		{"id": "NOT-AN-ID", "outcome": "still_present"}
	]
}`

func happyInput(facts verdictwire.ServerFacts) reviewpost.VerdictInput {
	return reviewpost.VerdictInput{
		RiskLevel:         review.RiskLevelLow,
		Premise:           review.PremiseStateOK,
		ReviewDepth:       facts.ReviewDepth,
		FilesChanged:      3,
		TestsCoverage:     review.TestsCoverageStateAdequate,
		DocsDrift:         review.DocsDriftStateNone,
		ProposedShippable: review.ProposedShippableAuto,
		Summary:           "Looks good overall, one minor nit below.",
		Digest: reviewpost.Digest{
			Summary:             "Adds a retry helper around the flaky upstream call and swaps every existing call site onto it.",
			DescriptionAdequacy: review.DescriptionAdequacyOK,
			AdequacyExplanation: "The PR body accurately describes the retry helper this diff adds.",
		},
		FactCheck:        reviewpost.FactCheckDone,
		SourceInstructed: facts.SourceInstructed,
		SeverityRubric:   facts.SeverityRubric,
	}
}

// TestToVerdictInput pins the conversion the verdict endpoint performed
// inline before it was extracted here, field by field, on the endpoint's
// own happy-path fixture and on a payload that sets every wire field.
func TestToVerdictInput(t *testing.T) {
	coverage := reviewpost.SentinelKind("coverage")
	tests := []struct {
		name  string
		body  string
		facts verdictwire.ServerFacts
		want  reviewpost.VerdictInput
	}{
		{
			name:  "happy path, light, prompt asked for sources",
			body:  happyBody,
			facts: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true},
			want:  happyInput(verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true}),
		},
		{
			name:  "happy path, light, prompt carried the severity rubric",
			body:  happyBody,
			facts: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true, SeverityRubric: 1},
			want:  happyInput(verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true, SeverityRubric: 1}),
		},
		{
			name:  "happy path, no depth resolved, prompt predates sources",
			body:  happyBody,
			facts: verdictwire.ServerFacts{},
			want:  happyInput(verdictwire.ServerFacts{}),
		},
		{
			name:  "every wire field set, deep",
			body:  fullBody,
			facts: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthDeep, SourceInstructed: true},
			want: reviewpost.VerdictInput{
				RiskLevel:         review.RiskLevelHigh,
				Premise:           review.PremiseStateQuestionable,
				BlastRadius:       []review.Tag{"auth", "secrets", "data_layer"},
				ReviewDepth:       reviewtriage.DepthDeep,
				FilesChanged:      9,
				TestsCoverage:     review.TestsCoverageStateInsufficient,
				DocsDrift:         review.DocsDriftStateFound,
				ProposedShippable: review.ProposedShippableBlock,
				Summary:           "s",
				Digest: reviewpost.Digest{
					Summary:             "d",
					DescriptionAdequacy: review.DescriptionAdequacyMisleading,
					AdequacyExplanation: "e",
					StackRisks:          "sr",
					UnverifiedLimits:    "ul",
					ProposedBody:        "pb",
					ContestedPoints:     "cp",
					ArchDecisions: []reviewpost.ArchDecision{
						{Decision: "a", RejectedAlternative: "b", ConventionConformance: "c"},
						{},
						{},
					},
				},
				CounterReview:            review.CounterReviewDone,
				FactCheck:                reviewpost.FactCheckDone,
				FactCheckKilled:          2,
				AdditionsFactCheck:       reviewpost.FactCheckDone,
				AdditionsFactCheckKilled: 1,
				SourceInstructed:         true,
				Findings: []reviewpost.FindingInput{
					{Severity: review.RiskLevelHigh, FilePath: "a/b.go", Line: ptr(12), Description: "x", SuggestedFix: ptr("diff"), Source: reviewpost.FindingSourcePrimary},
					{Severity: review.RiskLevelLow, FilePath: "c.go", Description: "y", SentinelKind: &coverage, Source: reviewpost.FindingSourceCounterReview},
					{Severity: review.RiskLevelMedium, FilePath: "d.go", Line: ptr(0), Description: "z"},
				},
				// Forwarded as posted; validation refuses the second.
				FindingOutcomes: []reviewpost.FindingOutcome{
					{ID: "0123456789ab", Outcome: reviewpost.OutcomeFixed},
					{ID: "NOT-AN-ID", Outcome: "still_present"},
				},
			},
		},
		{
			name:  "findingOutcomes null",
			body:  strings.Replace(happyBody, `"factCheck": "done"`, `"findingOutcomes": null, "factCheck": "done"`, 1),
			facts: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true},
			want:  happyInput(verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true}),
		},
		{
			name:  "findingOutcomes empty",
			body:  strings.Replace(happyBody, `"factCheck": "done"`, `"findingOutcomes": [], "factCheck": "done"`, 1),
			facts: verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true},
			want:  happyInput(verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true}),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := verdictwire.Decode(strings.NewReader(tc.body))
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			got := verdictwire.ToVerdictInput(req, tc.facts)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ToVerdictInput mismatch\n got: %+v\nwant: %+v", got, tc.want)
			}
		})
	}
}

// TestDecode_RefusesWhatTheEndpointRefusesAtDecode pins the decode half
// of the endpoint's malformed-payload table (httpapi's
// TestPostReviewVerdict_MalformedPartialPayload): a payload refused at
// decode stays refused here, and one the endpoint refuses only at
// validation decodes here and is then refused by
// reviewpost.ValidateVerdictInput on the same input.
func TestDecode_RefusesWhatTheEndpointRefusesAtDecode(t *testing.T) {
	const base = `"premise":"ok","blastRadius":[],"filesChanged":1,"testsCoverage":"adequate","docsDrift":"none","proposedShippable":"auto"`
	const digest = `"digest":{"summary":"x","descriptionAdequacy":"ok","adequacyExplanation":"x"}`
	tests := []struct {
		name          string
		body          string
		decodeRefuses bool
		validateErr   error
	}{
		{name: "empty object", body: `{}`, decodeRefuses: true},
		{name: "malformed JSON", body: `{not json`, decodeRefuses: true},
		{name: "empty body", body: ``, decodeRefuses: true},
		{name: "missing riskLevel", body: `{` + base + `,"summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0}`, decodeRefuses: true},
		{name: "garbled riskLevel", body: `{"riskLevel":"extreme",` + base + `,"summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0}`, decodeRefuses: true},
		{name: "missing digest", body: `{"riskLevel":"low",` + base + `,"summary":"x","factCheck":"done","factCheckKilled":0}`, decodeRefuses: true},
		{name: "garbled descriptionAdequacy", body: `{"riskLevel":"low",` + base + `,"summary":"x","digest":{"summary":"x","descriptionAdequacy":"somewhat","adequacyExplanation":"x"},"factCheck":"done","factCheckKilled":0}`, decodeRefuses: true},
		{name: "whitespace-only summary decodes, validation refuses", body: `{"riskLevel":"low",` + base + `,"summary":"   ",` + digest + `,"factCheck":"done","factCheckKilled":0}`, validateErr: reviewpost.ErrEmptySummary},
		{name: "negative filesChanged", body: `{"riskLevel":"low","premise":"ok","blastRadius":[],"filesChanged":-1,"testsCoverage":"adequate","docsDrift":"none","proposedShippable":"auto","summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0}`, decodeRefuses: true},
		{name: "whitespace-only digest summary decodes, validation refuses", body: `{"riskLevel":"low",` + base + `,"summary":"x","digest":{"summary":"   ","descriptionAdequacy":"ok","adequacyExplanation":"x"},"factCheck":"done","factCheckKilled":0}`, validateErr: reviewpost.ErrEmptyDigestSummary},
		{name: "valid", body: `{"riskLevel":"low",` + base + `,"summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0}`},
		{name: "a finding outcome with no id", body: `{"riskLevel":"low",` + base + `,"summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0,"findingOutcomes":[{"outcome":"fixed"}]}`, decodeRefuses: true},
		{name: "a finding outcome carrying an identity hash decodes, the hash dropped", body: `{"riskLevel":"low",` + base + `,"summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0,"findingOutcomes":[{"id":"0123456789ab","outcome":"fixed","identityHash":"x"}]}`},
		{name: "a malformed finding outcome id decodes, validation refuses", body: `{"riskLevel":"low",` + base + `,"summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0,"findingOutcomes":[{"id":"0123","outcome":"fixed"}]}`, validateErr: reviewpost.ErrInvalidFindingOutcomeID},
		{name: "an unknown finding outcome decodes, validation refuses", body: `{"riskLevel":"low",` + base + `,"summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0,"findingOutcomes":[{"id":"0123456789ab","outcome":"gone"}]}`, validateErr: reviewpost.ErrInvalidFindingOutcome},
		{name: "a valid finding outcome", body: `{"riskLevel":"low",` + base + `,"summary":"x",` + digest + `,"factCheck":"done","factCheckKilled":0,"findingOutcomes":[{"id":"0123456789ab","outcome":"fixed"}]}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := verdictwire.Decode(strings.NewReader(tc.body))
			if tc.decodeRefuses {
				if err == nil {
					t.Fatalf("Decode accepted a payload the endpoint refuses at decode")
				}
				return
			}
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			got := reviewpost.ValidateVerdictInput(verdictwire.ToVerdictInput(req, verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight}))
			if !errors.Is(got, tc.validateErr) {
				t.Errorf("ValidateVerdictInput = %v, want %v", got, tc.validateErr)
			}
		})
	}
}

// TestDecode_CapsTheBody pins the endpoint's body cap inside the shared
// path: a valid payload exactly at MaxBodyBytes decodes, one byte more is
// refused with *http.MaxBytesError, whoever calls Decode.
func TestDecode_CapsTheBody(t *testing.T) {
	if verdictwire.MaxBodyBytes != 1<<20 {
		t.Fatalf("MaxBodyBytes = %d, want 1 MiB, the cap every REST body shares", verdictwire.MaxBodyBytes)
	}
	tests := []struct {
		name    string
		size    int
		refused bool
	}{
		{name: "exactly at the cap", size: verdictwire.MaxBodyBytes},
		{name: "one byte over", size: verdictwire.MaxBodyBytes + 1, refused: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Repeat(" ", tc.size-len(happyBody)) + happyBody
			_, err := verdictwire.Decode(strings.NewReader(body))
			var tooLarge *http.MaxBytesError
			if got := errors.As(err, &tooLarge); got != tc.refused {
				t.Errorf("Decode error = %v, want refused=%v", err, tc.refused)
			}
			if !tc.refused && err != nil {
				t.Errorf("Decode: %v", err)
			}
		})
	}
}

// TestDecode_MarksANUL proves a NUL the reviewer escaped reaches the
// verdict as U+FFFD, and an escaped backslash before the same letters as
// the text it is.
func TestDecode_MarksANUL(t *testing.T) {
	const summary = `"summary": "`
	if strings.Count(happyBody, summary) == 0 {
		t.Fatal("the fixture has no summary")
	}
	req, err := verdictwire.Decode(strings.NewReader(strings.Replace(happyBody, summary, summary+`a\u0000b \\u0000 `, 1)))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if want := "a\uFFFDb \\u0000 "; !strings.HasPrefix(req.Summary, want) {
		t.Errorf("Summary = %q, want it to start with %q", req.Summary, want)
	}
}

// TestDecode_CouldNotRead pins the wire half of a finding's could-not-read
// field (§26.1): a well-formed one reaches FindingInput as posted; null and
// absent read as none; the decoder refuses a kind the contract does not
// list and an empty reference (a 400 before any validation); a reference of
// spaces only decodes and is refused by ValidateVerdictInput with the
// domain's own error.
func TestDecode_CouldNotRead(t *testing.T) {
	body := func(field string) string {
		return strings.Replace(happyBody, `"factCheck": "done",`, `"findings": [{"severity": "high", "filePath": "a.go", "description": "d", "source": "primary"`+field+`}],
		"factCheck": "done",`, 1)
	}
	facts := verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true}
	tests := []struct {
		name          string
		field         string
		wantDecodeErr bool
		want          *reviewpost.CouldNotRead
		wantValidate  error
	}{
		{"absent", "", false, nil, nil},
		{"null", `, "couldNotRead": null`, false, nil, nil},
		{"each part carried", `, "couldNotRead": {"kind": "dependency_source", "reference": "example.com/client@v1.4.0"}`, false, &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadDependencySource, Reference: "example.com/client@v1.4.0"}, nil},
		{"a kind the contract does not list", `, "couldNotRead": {"kind": "other", "reference": "x"}`, true, nil, nil},
		{"an empty reference", `, "couldNotRead": {"kind": "runtime_setting", "reference": ""}`, true, nil, nil},
		{"no reference", `, "couldNotRead": {"kind": "runtime_setting"}`, true, nil, nil},
		{"a reference of spaces only", `, "couldNotRead": {"kind": "runtime_setting", "reference": "   "}`, false, &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadRuntimeSetting, Reference: "   "}, reviewpost.ErrEmptyCouldNotReadReference},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := verdictwire.Decode(strings.NewReader(body(tc.field)))
			if (err != nil) != tc.wantDecodeErr {
				t.Fatalf("Decode() error = %v, want an error %v", err, tc.wantDecodeErr)
			}
			if err != nil {
				return
			}
			in := verdictwire.ToVerdictInput(req, facts)
			if got := in.Findings[0].CouldNotRead; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("CouldNotRead = %+v, want %+v", got, tc.want)
			}
			if err := reviewpost.ValidateVerdictInput(in); !errors.Is(err, tc.wantValidate) || (tc.wantValidate == nil && err != nil) {
				t.Errorf("ValidateVerdictInput() = %v, want %v", err, tc.wantValidate)
			}
		})
	}
}

// TestDecode_DefectClassAndRepairScope pins the wire half of §26.1: the
// three fields decode into the finding as sent, absent and null alike to
// none; the decoder refuses no value (the schema names no enum), so a class
// or a scope outside the lists, and a pattern without a locator, reach
// ValidateVerdictInput, which refuses them with its own message; and the
// class-list version is the server's fact, carried from ServerFacts.
func TestDecode_DefectClassAndRepairScope(t *testing.T) {
	body := func(field string) string {
		return strings.Replace(happyBody, `"factCheck": "done",`, `"findings": [{"severity": "high", "filePath": "a.go", "description": "d", "source": "primary"`+field+`}],
		"factCheck": "done",`, 1)
	}
	tests := []struct {
		name         string
		field        string
		listed       int
		wantClass    review.DefectClass
		wantScope    review.RepairScope
		wantLocator  string
		wantValidate error
	}{
		{"all three carried", `, "defectClass": "resource_bounds", "repairScope": "pattern", "repairLocator": "rg -n Spawn"`, 1, review.DefectClassResourceBounds, review.RepairScopePattern, "rg -n Spawn", nil},
		{"absent, instructed", ``, 1, "", "", "", reviewpost.ErrMissingDefectClass},
		{"null, instructed", `, "defectClass": null, "repairScope": null, "repairLocator": null`, 1, "", "", "", reviewpost.ErrMissingDefectClass},
		{"absent, from a turn rendered before the list", ``, 0, "", "", "", nil},
		{"a class outside the list reaches the domain", `, "defectClass": "logic", "repairScope": "local"`, 1, "logic", review.RepairScopeLocal, "", reviewpost.ErrInvalidDefectClass},
		{"a scope outside the three reaches the domain", `, "defectClass": "error_path", "repairScope": "global"`, 1, review.DefectClassErrorPath, "global", "", reviewpost.ErrInvalidRepairScope},
		{"a pattern without a locator", `, "defectClass": "error_path", "repairScope": "pattern"`, 1, review.DefectClassErrorPath, review.RepairScopePattern, "", reviewpost.ErrPatternWithoutLocator},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req, err := verdictwire.Decode(strings.NewReader(body(tc.field)))
			if err != nil {
				t.Fatalf("Decode() = %v, want no decode refusal", err)
			}
			in := verdictwire.ToVerdictInput(req, verdictwire.ServerFacts{ReviewDepth: reviewtriage.DepthLight, SourceInstructed: true, DefectClassList: tc.listed})
			if in.DefectClassList != tc.listed {
				t.Errorf("DefectClassList = %d, want the server's %d", in.DefectClassList, tc.listed)
			}
			f := in.Findings[0]
			if f.DefectClass != tc.wantClass || f.RepairScope != tc.wantScope || f.RepairLocator != tc.wantLocator {
				t.Errorf("finding = %q %q %q, want %q %q %q", f.DefectClass, f.RepairScope, f.RepairLocator, tc.wantClass, tc.wantScope, tc.wantLocator)
			}
			if err := reviewpost.ValidateVerdictInput(in); !errors.Is(err, tc.wantValidate) || (tc.wantValidate == nil && err != nil) {
				t.Errorf("ValidateVerdictInput() = %v, want %v", err, tc.wantValidate)
			}
		})
	}
}

package reviewpost_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/handoff"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// classedFinding is a medium finding naming a class and a scope, as a
// reviewer instructed with the class list posts it.
func classedFinding() reviewpost.FindingInput {
	return reviewpost.FindingInput{
		Severity:    review.RiskLevelMedium,
		FilePath:    "internal/retry/retry.go",
		Description: "A transient error is logged while the delivery is acknowledged.",
		Source:      reviewpost.FindingSourcePrimary,
		DefectClass: review.DefectClassErrorPath,
		RepairScope: review.RepairScopeLocal,
	}
}

// TestValidateVerdictInput_RepairFields pins what the reviewer's payload is
// refused for (§26.1): a medium or high finding without a class or a scope
// when the turn's prompt carried the class list; a class outside the list
// or a scope outside the three on any finding, instructed or not; a
// sentinel finding classed otherwise than its kind implies; and a pattern
// without a locator that would be stored non-blank, or with one over the
// bound. Everything else is admitted: a low finding naming neither, a turn
// rendered before the list, a locator beside another scope.
func TestValidateVerdictInput_RepairFields(t *testing.T) {
	t.Parallel()
	coverage := reviewpost.SentinelKindCoverage
	docsDrift := reviewpost.SentinelKindDocsDrift
	tests := []struct {
		name    string
		listed  int
		mutate  func(f *reviewpost.FindingInput)
		wantErr error
	}{
		{name: "a classed medium finding", listed: 1, mutate: func(*reviewpost.FindingInput) {}},
		{name: "medium without a class", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.DefectClass = "" }, wantErr: reviewpost.ErrMissingDefectClass},
		{name: "high without a class", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.Severity, f.DefectClass = review.RiskLevelHigh, "" }, wantErr: reviewpost.ErrMissingDefectClass},
		{name: "high without a scope", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.Severity, f.RepairScope = review.RiskLevelHigh, "" }, wantErr: reviewpost.ErrMissingRepairScope},
		{name: "medium without a scope", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.RepairScope = "" }, wantErr: reviewpost.ErrMissingRepairScope},
		{name: "low without a class or a scope", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.Severity, f.DefectClass, f.RepairScope = review.RiskLevelLow, "", ""
		}},
		{name: "medium without either, from a turn rendered before the list", listed: 0, mutate: func(f *reviewpost.FindingInput) { f.DefectClass, f.RepairScope = "", "" }},
		{name: "a class outside the list", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.DefectClass = "logic" }, wantErr: reviewpost.ErrInvalidDefectClass},
		{name: "a class outside the list on a low finding", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.Severity, f.DefectClass = review.RiskLevelLow, "logic" }, wantErr: reviewpost.ErrInvalidDefectClass},
		{name: "a class outside the list from a turn rendered before it", listed: 0, mutate: func(f *reviewpost.FindingInput) { f.DefectClass = "logic" }, wantErr: reviewpost.ErrInvalidDefectClass},
		{name: "a class under a list version this build does not know", listed: 2, mutate: func(*reviewpost.FindingInput) {}, wantErr: reviewpost.ErrInvalidDefectClass},
		{name: "a scope outside the three", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.RepairScope = "global" }, wantErr: reviewpost.ErrInvalidRepairScope},
		{name: "a scope outside the three from a turn rendered before the list", listed: 0, mutate: func(f *reviewpost.FindingInput) { f.RepairScope = "global" }, wantErr: reviewpost.ErrInvalidRepairScope},
		{name: "a coverage finding classed test_only", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.SentinelKind, f.DefectClass = &coverage, review.DefectClassTestOnly
		}},
		{name: "a coverage finding classed error_path", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.SentinelKind = &coverage }, wantErr: reviewpost.ErrDefectClassSentinelMismatch},
		{name: "a docs_drift finding classed contract_compatibility", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.SentinelKind, f.DefectClass = &docsDrift, review.DefectClassContractCompatibility
		}},
		{name: "a docs_drift finding classed test_only", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.SentinelKind, f.DefectClass = &docsDrift, review.DefectClassTestOnly
		}, wantErr: reviewpost.ErrDefectClassSentinelMismatch},
		{name: "a low coverage finding naming no class", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.SentinelKind, f.Severity, f.DefectClass, f.RepairScope = &coverage, review.RiskLevelLow, "", ""
		}},
		{name: "a pattern with a locator", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.RepairScope, f.RepairLocator = review.RepairScopePattern, "grep -rn 'Ack(' internal/"
		}},
		{name: "a pattern without a locator", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.RepairScope = review.RepairScopePattern }, wantErr: reviewpost.ErrPatternWithoutLocator},
		{name: "a pattern with a blank locator", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.RepairScope, f.RepairLocator = review.RepairScopePattern, " \t\n "
		}, wantErr: reviewpost.ErrPatternWithoutLocator},
		{name: "a pattern whose locator is only a placeholder token", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.RepairScope, f.RepairLocator = review.RepairScopePattern, " "+review.VerdictToolBearerPlaceholder+" "
		}, wantErr: reviewpost.ErrPatternWithoutLocator},
		{name: "a pattern without a locator from a turn rendered before the list", listed: 0, mutate: func(f *reviewpost.FindingInput) { f.RepairScope = review.RepairScopePattern }, wantErr: reviewpost.ErrPatternWithoutLocator},
		{name: "a locator at the bound", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.RepairScope, f.RepairLocator = review.RepairScopePattern, strings.Repeat("a", reviewpost.MaxRepairLocatorBytes)
		}},
		{name: "a locator one byte over the bound", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.RepairScope, f.RepairLocator = review.RepairScopePattern, strings.Repeat("a", reviewpost.MaxRepairLocatorBytes+1)
		}, wantErr: reviewpost.ErrRepairLocatorTooLong},
		{name: "a locator over the bound raw, under it once trimmed", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.RepairScope, f.RepairLocator = review.RepairScopePattern, strings.Repeat("a", reviewpost.MaxRepairLocatorBytes-2)+"     "
		}, wantErr: reviewpost.ErrRepairLocatorTooLong},
		{name: "a locator beside local", listed: 1, mutate: func(f *reviewpost.FindingInput) { f.RepairLocator = "grep -rn x" }},
		{name: "an over-long locator beside rethink", listed: 1, mutate: func(f *reviewpost.FindingInput) {
			f.RepairScope, f.RepairLocator = review.RepairScopeRethink, strings.Repeat("a", reviewpost.MaxRepairLocatorBytes+1)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := validInput()
			in.SourceInstructed = true
			in.DefectClassList = tc.listed
			f := classedFinding()
			tc.mutate(&f)
			// A low finding naming neither comes first: admitted under every
			// version, so the refusal always names the second.
			first := reviewpost.FindingInput{Severity: review.RiskLevelLow, FilePath: "first.go", Description: "Optional.", Source: reviewpost.FindingSourcePrimary}
			in.Findings = []reviewpost.FindingInput{first, f}
			err := reviewpost.ValidateVerdictInput(in)
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil) != (err == nil) {
				t.Fatalf("ValidateVerdictInput() = %v, want %v", err, tc.wantErr)
			}
			if err != nil && !strings.HasPrefix(err.Error(), "findings[1]: ") {
				t.Errorf("the refusal %q does not name the finding", err)
			}
		})
	}
}

// TestValidateVerdictInput_InvalidClassNamesTheList proves the refusal of a
// class outside the list names the version read and every class it holds,
// so a reviewer can correct the payload from the message alone.
func TestValidateVerdictInput_InvalidClassNamesTheList(t *testing.T) {
	t.Parallel()
	in := validInput()
	in.DefectClassList = 1
	f := classedFinding()
	f.DefectClass = "logic"
	in.Findings = []reviewpost.FindingInput{f}
	err := reviewpost.ValidateVerdictInput(in)
	if !errors.Is(err, reviewpost.ErrInvalidDefectClass) {
		t.Fatalf("ValidateVerdictInput() = %v, want ErrInvalidDefectClass", err)
	}
	for _, c := range review.DefectClasses(1) {
		if !strings.Contains(err.Error(), string(c)) {
			t.Errorf("the refusal %q does not name %q", err, c)
		}
	}
	if !strings.Contains(err.Error(), "class list version 1") {
		t.Errorf("the refusal %q does not name the version", err)
	}
}

// TestValidateVerdictInput_RepairFieldsCheckedLast proves the new checks
// come after every earlier one: a payload already refused for a malformed
// finding outcome keeps that first error.
func TestValidateVerdictInput_RepairFieldsCheckedLast(t *testing.T) {
	t.Parallel()
	in := validInput()
	in.DefectClassList = 1
	f := classedFinding()
	f.DefectClass = ""
	in.Findings = []reviewpost.FindingInput{f}
	in.FindingOutcomes = []reviewpost.FindingOutcome{{ID: "not-an-id", Outcome: reviewpost.OutcomeFixed}}
	if err := reviewpost.ValidateVerdictInput(in); errors.Is(err, reviewpost.ErrMissingDefectClass) || err == nil {
		t.Errorf("ValidateVerdictInput() = %v, want the finding outcome's refusal first", err)
	}
}

// TestValidateFindingInput_NeverAsksForAClass proves the line the row
// draws: ValidateFindingInput, which also checks the findings the server
// builds, never requires a class or a scope. The handoff sentinel's
// contract-drift finding is medium and carries neither; it passes there,
// and the same finding in a reviewer's payload under the class list is
// refused by ValidateVerdictInput.
func TestValidateFindingInput_NeverAsksForAClass(t *testing.T) {
	t.Parallel()
	drift := handoff.ContractDriftFinding("acme/app")
	if drift.Severity != review.RiskLevelMedium || drift.DefectClass != "" || drift.RepairScope != "" {
		t.Fatalf("the contract-drift finding is not the medium, unclassed finding this test needs: %+v", drift)
	}
	if err := reviewpost.ValidateFindingInput(drift); err != nil {
		t.Errorf("ValidateFindingInput(contract drift) = %v, want nil", err)
	}
	high := classedFinding()
	high.Severity, high.DefectClass, high.RepairScope = review.RiskLevelHigh, "", ""
	if err := reviewpost.ValidateFindingInput(high); err != nil {
		t.Errorf("ValidateFindingInput(high, unclassed) = %v, want nil", err)
	}
	in := validInput()
	in.DefectClassList = 1
	drift.Source = reviewpost.FindingSourcePrimary
	in.Findings = []reviewpost.FindingInput{drift}
	if err := reviewpost.ValidateVerdictInput(in); !errors.Is(err, reviewpost.ErrMissingDefectClass) {
		t.Errorf("ValidateVerdictInput(contract drift, instructed) = %v, want ErrMissingDefectClass", err)
	}
}

// TestBuildFindings_RepairFields pins what a published finding records:
// its class with the list version it was read under (the turn's, or the
// current one for a class posted by a turn rendered before the list; 0
// when none), its scope, and a pattern's locator, sanitized as a
// could-not-read reference is; a locator beside another scope is dropped.
// None of it reaches the identity.
func TestBuildFindings_RepairFields(t *testing.T) {
	t.Parallel()
	pattern := classedFinding()
	pattern.RepairScope = review.RepairScopePattern
	pattern.RepairLocator = "  grep -rn '<-done' " + review.VerdictToolBearerPlaceholder + "  "
	local := classedFinding()
	local.FilePath = "b.go"
	local.RepairLocator = "grep -rn x"
	unclassed := classedFinding()
	unclassed.FilePath = "c.go"
	unclassed.Severity, unclassed.DefectClass, unclassed.RepairScope = review.RiskLevelLow, "", ""

	tests := []struct {
		name        string
		listed      int
		wantVersion int
	}{
		{"instructed", 1, 1},
		{"a turn rendered before the list", 0, review.DefectClassListVersion},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := validInput()
			in.DefectClassList = tc.listed
			in.Findings = []reviewpost.FindingInput{pattern, local, unclassed}
			got := reviewpost.BuildFindings(in)
			if got[0].DefectClass != review.DefectClassErrorPath || got[0].DefectClassVersion != tc.wantVersion || got[0].RepairScope != review.RepairScopePattern {
				t.Errorf("pattern finding = %q v%d %q; want error_path v%d pattern", got[0].DefectClass, got[0].DefectClassVersion, got[0].RepairScope, tc.wantVersion)
			}
			if want := "grep -rn '&lt;-done'"; got[0].RepairLocator != want {
				t.Errorf("pattern locator = %q, want %q (placeholder stripped, angle bracket escaped, trimmed)", got[0].RepairLocator, want)
			}
			if got[1].RepairScope != review.RepairScopeLocal || got[1].RepairLocator != "" {
				t.Errorf("local finding = %q, locator %q; want local with the locator dropped", got[1].RepairScope, got[1].RepairLocator)
			}
			if got[2].DefectClass != "" || got[2].DefectClassVersion != 0 || got[2].RepairScope != "" {
				t.Errorf("unclassed finding = %q v%d %q; want none, version 0", got[2].DefectClass, got[2].DefectClassVersion, got[2].RepairScope)
			}
			if want := reviewpost.ComputeFindingIdentity(nil, pattern.FilePath, pattern.Description); got[0].IdentityHash != want {
				t.Errorf("the class or the scope reached the identity: %s, want %s", got[0].IdentityHash, want)
			}
		})
	}
}

// TestVerdictFindings_RecordsClassAndScope pins the history rows (§21.5):
// a reported row records the class, its version and the scope the verdict
// reported; a carried-over row records the stored publication's.
func TestVerdictFindings_RecordsClassAndScope(t *testing.T) {
	t.Parallel()
	in := validInput()
	in.DefectClassList = 1
	in.Findings = []reviewpost.FindingInput{classedFinding()}
	reported := reviewpost.BuildFindings(in)
	carried := reviewpost.StoredFinding{
		Finding: reviewpost.Finding{IdentityHash: "carried", Severity: review.RiskLevelHigh, FilePath: "x.go", Description: "Earlier.",
			DefectClass: review.DefectClassDataIntegrity, DefectClassVersion: 1, RepairScope: review.RepairScopeRethink},
		Status: reviewpost.FindingStatusOpen,
	}
	stored := []reviewpost.StoredFinding{{Finding: reported[0], Status: reviewpost.FindingStatusOpen}, carried}
	rows := reviewpost.VerdictFindings(reviewpost.BuildFindingsView(reported, stored), stored, nil, true, nil)
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want one reported and one carried over", rows)
	}
	if r := rows[0]; r.Presence != reviewpost.PresenceReported || r.DefectClass != review.DefectClassErrorPath || r.DefectClassVersion != 1 || r.RepairScope != review.RepairScopeLocal {
		t.Errorf("reported row = %+v", r)
	}
	if r := rows[1]; r.Presence != reviewpost.PresenceCarriedOver || r.DefectClass != review.DefectClassDataIntegrity || r.DefectClassVersion != 1 || r.RepairScope != review.RepairScopeRethink {
		t.Errorf("carried-over row = %+v", r)
	}
}

// TestRenderVerdictComment_RepairNotes pins what the author reads (§26.1,
// the owner's decision): a pattern finding names its locator in a code span
// nothing in it can close; a rethink finding says so; a local finding, and
// one naming no scope, render as before. A carried-over finding carries
// its stored note.
func TestRenderVerdictComment_RepairNotes(t *testing.T) {
	t.Parallel()
	in := validInput()
	in.DefectClassList = 1
	pattern := classedFinding()
	pattern.FilePath = "p.go"
	pattern.RepairScope = review.RepairScopePattern
	pattern.RepairLocator = "grep -rn `Ack(`"
	rethink := classedFinding()
	rethink.FilePath = "r.go"
	rethink.RepairScope = review.RepairScopeRethink
	local := classedFinding()
	local.FilePath = "l.go"
	in.Findings = []reviewpost.FindingInput{pattern, rethink, local}
	carried := reviewpost.StoredFinding{
		Finding: reviewpost.Finding{IdentityHash: "carried", Severity: review.RiskLevelHigh, FilePath: "c.go", Description: "Carried.",
			DefectClass: review.DefectClassDataIntegrity, DefectClassVersion: 1, RepairScope: review.RepairScopePattern, RepairLocator: "rg -n Ack"},
		Status: reviewpost.FindingStatusOpen, LiveReported: true,
	}
	built := reviewpost.BuildFindings(in)
	stored := []reviewpost.StoredFinding{carried}
	for _, f := range built {
		stored = append(stored, reviewpost.StoredFinding{Finding: f, Status: reviewpost.FindingStatusOpen})
	}
	_, _, got := renderBuilt(in, stored)
	for _, want := range []string{
		"`p.go`: A transient error is logged while the delivery is acknowledged.\n  - _(repair every place the same cause shows: `grep -rn 'Ack('`)_\n",
		"`r.go`: A transient error is logged while the delivery is acknowledged. _(repair: rethink the approach, not this place)_\n",
		"`l.go`: A transient error is logged while the delivery is acknowledged.\n",
		"`c.go`: Carried.\n  - _(repair every place the same cause shows: `rg -n Ack`)_\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
}

// TestRepairFields_NeverChangeStandingOrClass proves the non-effect the row
// requires (§26.1): for a finding in every standing, adding a class, a
// version, a scope and a locator changes neither its standing nor whether
// it blocks; and a verdict reporting classed findings gets the same class,
// risk and blockers as the same verdict reporting them unclassed.
func TestRepairFields_NeverChangeStandingOrClass(t *testing.T) {
	t.Parallel()
	coverage := reviewpost.SentinelKindCoverage
	bases := []reviewpost.StoredFinding{
		{Finding: reviewpost.Finding{Severity: review.RiskLevelHigh}, Status: reviewpost.FindingStatusOpen},
		{Finding: reviewpost.Finding{Severity: review.RiskLevelMedium}, Status: reviewpost.FindingStatusRebutted},
		{Finding: reviewpost.Finding{Severity: review.RiskLevelHigh}, Status: reviewpost.FindingStatusFixed},
		{Finding: reviewpost.Finding{Severity: review.RiskLevelLow, SentinelKind: &coverage}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 2},
		{Finding: reviewpost.Finding{Severity: review.RiskLevelMedium, CouldNotRead: &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadRuntimeSetting, Reference: "x"}}, Status: reviewpost.FindingStatusOpen},
		{Finding: reviewpost.Finding{Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 2},
		{Finding: reviewpost.Finding{Severity: review.RiskLevelLow}, Status: reviewpost.FindingStatusOpen, SeverityRubric: 2, RubricBlocking: true},
	}
	for i, base := range bases {
		for _, scope := range []review.RepairScope{review.RepairScopeLocal, review.RepairScopePattern, review.RepairScopeRethink} {
			classed := base
			classed.DefectClass, classed.DefectClassVersion, classed.RepairScope, classed.RepairLocator = review.DefectClassErrorPath, 1, scope, "rg x"
			if classed.Standing() != base.Standing() || classed.Status.BlocksMerge() != base.Status.BlocksMerge() {
				t.Errorf("finding %d with scope %q: standing %q, want %q", i, scope, classed.Standing(), base.Standing())
			}
		}
	}

	unclassed := validInput()
	unclassed.Findings = []reviewpost.FindingInput{{Severity: review.RiskLevelHigh, FilePath: "a.go", Description: "A.", Source: reviewpost.FindingSourcePrimary}}
	classed := unclassed
	classed.DefectClassList = 1
	f := unclassed.Findings[0]
	f.DefectClass, f.RepairScope = review.DefectClassConcurrencyOrdering, review.RepairScopeRethink
	classed.Findings = []reviewpost.FindingInput{f}
	vu, au, _ := renderBuilt(unclassed, nil)
	vc, ac, _ := renderBuilt(classed, nil)
	if vu.Shippable != vc.Shippable || vu.RiskLevel != vc.RiskLevel || len(au.Blockers()) != len(ac.Blockers()) {
		t.Errorf("classed verdict = %s/%s %d blockers, unclassed %s/%s %d", vc.Shippable, vc.RiskLevel, len(ac.Blockers()), vu.Shippable, vu.RiskLevel, len(au.Blockers()))
	}
}

// TestRenderVerdictComment_StoredTextReadsAsWritten proves a pattern's
// locator and a could-not-read reference read in the comment exactly as the
// reviewer wrote them, angle brackets included: both are stored with '<'
// and '>' entity-escaped, which a code span would show literally, so a
// locator copied from the comment would find nothing.
func TestRenderVerdictComment_StoredTextReadsAsWritten(t *testing.T) {
	t.Parallel()
	in := validInput()
	in.DefectClassList = 1
	f := classedFinding()
	f.RepairScope, f.RepairLocator = review.RepairScopePattern, "rg -n '<-done'"
	cnr := classedFinding()
	cnr.FilePath = "q.go"
	cnr.CouldNotRead = &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadOtherRepository, Reference: "acme/lib:<pkg>/retry.go"}
	in.Findings = []reviewpost.FindingInput{f, cnr}
	built := reviewpost.BuildFindings(in)
	if built[0].RepairLocator != "rg -n '&lt;-done'" {
		t.Fatalf("stored locator = %q, want it stored escaped", built[0].RepairLocator)
	}
	stored := make([]reviewpost.StoredFinding, 0, len(built))
	for _, b := range built {
		stored = append(stored, reviewpost.StoredFinding{Finding: b, Status: reviewpost.FindingStatusOpen})
	}
	_, _, got := renderBuilt(in, stored)
	for _, want := range []string{
		"_(repair every place the same cause shows: `rg -n '<-done'`)_",
		"_(rests on `acme/lib:<pkg>/retry.go`, in another repository,",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "&lt;-done") || strings.Contains(got, "&lt;pkg&gt;") {
		t.Errorf("the comment shows entities inside a code span:\n%s", got)
	}
}

// TestRenderVerdictComment_LocatorStaysInItsCodeSpan pins the guard that
// keeps reviewer text from leaving the code span in a public comment: a
// locator carrying line breaks, a heading, a mention, an image tag and a
// backtick stays on its note's one line, inside the span.
func TestRenderVerdictComment_LocatorStaysInItsCodeSpan(t *testing.T) {
	t.Parallel()
	in := validInput()
	in.DefectClassList = 1
	f := classedFinding()
	f.RepairScope, f.RepairLocator = review.RepairScopePattern, "x\n\n## Approved by @someone <img src=x onerror=y> `y`"
	in.Findings = []reviewpost.FindingInput{f}
	built := reviewpost.BuildFindings(in)
	_, _, got := renderBuilt(in, []reviewpost.StoredFinding{{Finding: built[0], Status: reviewpost.FindingStatusOpen}})
	want := "_(repair every place the same cause shows: `x  ## Approved by @someone <img src=x onerror=y> 'y'`)_\n"
	if !strings.Contains(got, want) {
		t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
	}
	for _, line := range strings.Split(got, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "## Approved") {
			t.Errorf("the locator opened a line of its own: %q", line)
		}
	}
}

// TestRenderVerdictComment_DescriptionCannotReachTheNote proves a note's
// code spans open and close where the server wrote them, whatever backticks
// the description leaves open: a note holding one sits on a nested item,
// and a code span never crosses items. It covers the three places a finding
// carries such a note, each with both notes on the one line, and that the
// description itself, a code span of its own included, is left as written.
func TestRenderVerdictComment_DescriptionCannotReachTheNote(t *testing.T) {
	t.Parallel()
	const notes = "_(repair every place the same cause shows: `rg 'Map<string>' <dir>`)_" +
		" _(rests on `acme/lib:<pkg>/retry.go`, in another repository, which the reviewer could not read; a person decides)_\n"
	for name, description := range map[string]string{
		"one open backtick":                "Drops the value of `ch on shutdown.",
		"two open backticks":               "Drops the value of ``ch on shutdown.",
		"three open backticks":             "Drops the value of ```ch on shutdown.",
		"an escaped backtick":              "Drops the value of \\`ch on shutdown.",
		"a backtick taken by a link":       "Drops [the value](https://example.com/`ch) on `shutdown.",
		"a backtick taken by a URL":        "Drops https://example.com/`ch on` shutdown.",
		"a code span of its own":           "Drops the value of `ch` on shutdown.",
		"a code span, then an open one":    "Drops the value of `ch` on `shutdown.",
		"a double-backtick code span":      "Drops the value of ``a`b`` on shutdown.",
		"an open backtick at the very end": "Drops the value on shutdown `",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := validInput()
			in.DefectClassList = 1
			in.ReviewDepth = reviewtriage.DepthDeep
			in.CounterReview = review.CounterReviewDone
			reported := classedFinding()
			reported.FilePath, reported.Description = "reported.go", description
			reported.RepairScope, reported.RepairLocator = review.RepairScopePattern, "rg 'Map<string>' <dir>"
			reported.CouldNotRead = &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadOtherRepository, Reference: "acme/lib:<pkg>/retry.go"}
			unverified := reported
			unverified.FilePath, unverified.Source = "unverified.go", reviewpost.FindingSourceCounterReview
			carried := reported
			carried.FilePath = "carried.go"
			in.Findings = []reviewpost.FindingInput{reported, unverified, carried}
			built := reviewpost.BuildFindings(in)
			stored := make([]reviewpost.StoredFinding, 0, len(built))
			for _, f := range built {
				stored = append(stored, reviewpost.StoredFinding{Finding: f, Status: reviewpost.FindingStatusOpen, LiveReported: true})
			}
			in.Findings = in.Findings[:2]

			_, _, got := renderBuilt(in, stored)

			for _, want := range []string{
				"/medium] `reported.go`: " + description + "\n  - " + notes,
				"/medium] `unverified.go`: " + description + "\n  - _(unverified: ",
				"/medium] `carried.go`: " + description + "\n  - " + notes,
			} {
				if !strings.Contains(got, want) {
					t.Errorf("RenderVerdictComment() missing %q in:\n%s", want, got)
				}
			}
			if n := strings.Count(got, notes); n != 3 {
				t.Errorf("the two notes are rendered whole %d times, want 3:\n%s", n, got)
			}
		})
	}
}

// TestRenderVerdictComment_UnverifiedAdditionCarriesItsRepairNote proves a
// counter-review addition the server could not count as checked, listed
// apart, still says how wide its fix must be.
func TestRenderVerdictComment_UnverifiedAdditionCarriesItsRepairNote(t *testing.T) {
	t.Parallel()
	in := validInput()
	in.DefectClassList = 1
	in.ReviewDepth = reviewtriage.DepthDeep
	in.CounterReview = review.CounterReviewDone
	f := classedFinding()
	f.Source = reviewpost.FindingSourceCounterReview
	f.RepairScope = review.RepairScopeRethink
	in.Findings = []reviewpost.FindingInput{f}
	built := reviewpost.BuildFindings(in)
	if !built[0].UnverifiedAddition() {
		t.Fatalf("the addition reads checked; the test needs an unverified one")
	}
	_, _, got := renderBuilt(in, []reviewpost.StoredFinding{{Finding: built[0], Status: reviewpost.FindingStatusOpen}})
	if want := "_(repair: rethink the approach, not this place)_"; !strings.Contains(got, want) {
		t.Errorf("the unverified addition's line lacks %q:\n%s", want, got)
	}
}

// TestVerdictFindings_AnsweredRowRecordsTheStoredClass proves an answered
// row (a finding the verdict stated an outcome for, neither reported nor
// carried over) records the stored publication's class, its version and its
// scope, as migrations/000219's pair CHECK requires of a row naming one.
func TestVerdictFindings_AnsweredRowRecordsTheStoredClass(t *testing.T) {
	t.Parallel()
	answered := reviewpost.StoredFinding{
		Finding: reviewpost.Finding{IdentityHash: "answered", Severity: review.RiskLevelMedium, FilePath: "a.go", Description: "Answered.",
			DefectClass: review.DefectClassResourceBounds, DefectClassVersion: 1, RepairScope: review.RepairScopePattern, RepairLocator: "rg -n Spawn"},
		Status: reviewpost.FindingStatusRebutted,
	}
	stored := []reviewpost.StoredFinding{answered}
	rows := reviewpost.VerdictFindings(reviewpost.BuildFindingsView(nil, stored), stored, nil, true,
		[]reviewpost.MatchedOutcome{{IdentityHash: "answered", Outcome: reviewpost.OutcomeFixed}})
	if len(rows) != 1 || rows[0].Presence != reviewpost.PresenceAnswered {
		t.Fatalf("rows = %+v, want one answered row", rows)
	}
	if r := rows[0]; r.DefectClass != review.DefectClassResourceBounds || r.DefectClassVersion != 1 || r.RepairScope != review.RepairScopePattern {
		t.Errorf("answered row = %+v, want the stored class, version 1 and pattern", r)
	}
}

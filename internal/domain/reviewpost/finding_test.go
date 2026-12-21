package reviewpost_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

func coverageKind() *reviewpost.SentinelKind {
	k := reviewpost.SentinelKindCoverage
	return &k
}

func docsDriftKind() *reviewpost.SentinelKind {
	k := reviewpost.SentinelKindDocsDrift
	return &k
}

func intPtr(n int) *int { return &n }

// TestComputeFindingIdentity_SurvivesLineShift is §8.2's own explicitly
// required test: a finding re-reported at a SHIFTED line number must hash
// identically -- Line is deliberately excluded from identity (finding.go's
// own doc comment).
func TestComputeFindingIdentity_SurvivesLineShift(t *testing.T) {
	kind := coverageKind()
	a := reviewpost.ComputeFindingIdentity(kind, "internal/foo/bar.go", "Missing test coverage for the error path.")
	b := reviewpost.ComputeFindingIdentity(kind, "internal/foo/bar.go", "Missing test coverage for the error path.")

	if a != b {
		t.Fatalf("ComputeFindingIdentity() not stable for identical (kind, path, description): %q != %q", a, b)
	}

	// The whole point: Line is not even a parameter of this function, so a
	// caller re-reporting the SAME finding at a shifted line number (the
	// caller's own FindingInput.Line differs) computes the SAME identity,
	// by construction -- there is no way to make this function's own
	// output differ by varying only a line number, since it never
	// receives one.
}

func TestComputeFindingIdentity_TableDriven(t *testing.T) {
	tests := []struct {
		name      string
		kindA     *reviewpost.SentinelKind
		pathA     string
		descA     string
		kindB     *reviewpost.SentinelKind
		pathB     string
		descB     string
		wantEqual bool
	}{
		{
			name:  "identical inputs match",
			kindA: coverageKind(), pathA: "a/b.go", descA: "missing coverage",
			kindB: coverageKind(), pathB: "a/b.go", descB: "missing coverage",
			wantEqual: true,
		},
		{
			name:  "different kind does not match",
			kindA: coverageKind(), pathA: "a/b.go", descA: "missing coverage",
			kindB: docsDriftKind(), pathB: "a/b.go", descB: "missing coverage",
			wantEqual: false,
		},
		{
			name:  "nil kind vs non-nil kind does not match",
			kindA: nil, pathA: "a/b.go", descA: "missing coverage",
			kindB: coverageKind(), pathB: "a/b.go", descB: "missing coverage",
			wantEqual: false,
		},
		{
			name:  "different file path does not match (rejects file-path-independent scheme)",
			kindA: coverageKind(), pathA: "a/b.go", descA: "missing error-path test",
			kindB: coverageKind(), pathB: "c/d.go", descB: "missing error-path test",
			wantEqual: false,
		},
		{
			name:  "different description does not match",
			kindA: coverageKind(), pathA: "a/b.go", descA: "missing coverage for X",
			kindB: coverageKind(), pathB: "a/b.go", descB: "missing coverage for Y",
			wantEqual: false,
		},
		{
			name:  "leading ./ and cleaned path normalize identically",
			kindA: coverageKind(), pathA: "./a/b.go", descA: "missing coverage",
			kindB: coverageKind(), pathB: "a/b.go", descB: "missing coverage",
			wantEqual: true,
		},
		{
			name:  "double slash normalizes identically",
			kindA: coverageKind(), pathA: "a//b.go", descA: "missing coverage",
			kindB: coverageKind(), pathB: "a/b.go", descB: "missing coverage",
			wantEqual: true,
		},
		{
			name:  "description whitespace/case normalizes identically",
			kindA: coverageKind(), pathA: "a/b.go", descA: "  Missing   Coverage  ",
			kindB: coverageKind(), pathB: "a/b.go", descB: "missing coverage",
			wantEqual: true,
		},
		{
			name:  "description trailing punctuation is NOT stripped (whitespace-level, not paraphrase-level, an accepted residual)",
			kindA: coverageKind(), pathA: "a/b.go", descA: "missing coverage.",
			kindB: coverageKind(), pathB: "a/b.go", descB: "missing coverage",
			wantEqual: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := reviewpost.ComputeFindingIdentity(tt.kindA, tt.pathA, tt.descA)
			b := reviewpost.ComputeFindingIdentity(tt.kindB, tt.pathB, tt.descB)
			if (a == b) != tt.wantEqual {
				t.Errorf("ComputeFindingIdentity(%v,%q,%q)=%q vs (%v,%q,%q)=%q: equal=%v, want %v",
					tt.kindA, tt.pathA, tt.descA, a, tt.kindB, tt.pathB, tt.descB, b, a == b, tt.wantEqual)
			}
		})
	}
}

func TestComputeFindingIdentity_DeterministicHexShape(t *testing.T) {
	got := reviewpost.ComputeFindingIdentity(nil, "a.go", "x")
	if len(got) != 64 {
		t.Fatalf("ComputeFindingIdentity() = %q, want a 64-char hex sha256 digest, got len %d", got, len(got))
	}
	for _, c := range got {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			t.Fatalf("ComputeFindingIdentity() = %q, contains non-hex-lowercase char %q", got, c)
		}
	}
}

func TestValidateFindingInput(t *testing.T) {
	valid := reviewpost.FindingInput{
		SentinelKind: coverageKind(),
		Severity:     review.RiskLevelMedium,
		FilePath:     "internal/foo/bar.go",
		Line:         intPtr(42),
		Description:  "Missing coverage for the error path.",
	}

	tests := []struct {
		name    string
		mutate  func(reviewpost.FindingInput) reviewpost.FindingInput
		wantErr error
	}{
		{
			name:    "valid input passes",
			mutate:  func(f reviewpost.FindingInput) reviewpost.FindingInput { return f },
			wantErr: nil,
		},
		{
			name: "nil sentinel kind is legal (ordinary risk-map finding)",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				f.SentinelKind = nil
				return f
			},
			wantErr: nil,
		},
		{
			name: "nil line is legal (file-level finding)",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				f.Line = nil
				return f
			},
			wantErr: nil,
		},
		{
			name: "unrecognized sentinel kind rejected",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				bogus := reviewpost.SentinelKind("bogus")
				f.SentinelKind = &bogus
				return f
			},
			wantErr: reviewpost.ErrInvalidSentinelKind,
		},
		{
			name: "unrecognized severity rejected",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				f.Severity = review.RiskLevel("bogus")
				return f
			},
			wantErr: reviewpost.ErrInvalidFindingSeverity,
		},
		{
			name: "zero-value severity rejected (fail-conservative: absent field == garbled field)",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				f.Severity = ""
				return f
			},
			wantErr: reviewpost.ErrInvalidFindingSeverity,
		},
		{
			name: "empty file path rejected",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				f.FilePath = "   "
				return f
			},
			wantErr: reviewpost.ErrEmptyFindingFilePath,
		},
		{
			name: "empty description rejected",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				f.Description = ""
				return f
			},
			wantErr: reviewpost.ErrEmptyFindingDescription,
		},
		{
			name: "zero line rejected (1-based)",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				f.Line = intPtr(0)
				return f
			},
			wantErr: reviewpost.ErrInvalidFindingLine,
		},
		{
			name: "negative line rejected",
			mutate: func(f reviewpost.FindingInput) reviewpost.FindingInput {
				f.Line = intPtr(-1)
				return f
			},
			wantErr: reviewpost.ErrInvalidFindingLine,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := reviewpost.ValidateFindingInput(tt.mutate(valid))
			if err != tt.wantErr {
				t.Errorf("ValidateFindingInput() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestBuildFinding_IdentityMatchesComputeFindingIdentity(t *testing.T) {
	in := reviewpost.FindingInput{
		SentinelKind: docsDriftKind(),
		Severity:     review.RiskLevelLow,
		FilePath:     "docs/README.md",
		Line:         intPtr(3),
		Description:  "Stale example.",
	}

	f := reviewpost.BuildFinding(in)

	want := reviewpost.ComputeFindingIdentity(in.SentinelKind, in.FilePath, in.Description)
	if f.IdentityHash != want {
		t.Errorf("BuildFinding().IdentityHash = %q, want %q", f.IdentityHash, want)
	}
	if f.FilePath != in.FilePath || f.Description != in.Description || f.Severity != in.Severity {
		t.Errorf("BuildFinding() did not carry every field verbatim: got %+v, from %+v", f, in)
	}
}

func TestBuildFindings_NilForEmptyInput(t *testing.T) {
	if got := reviewpost.BuildFindings(reviewpost.VerdictInput{}); got != nil {
		t.Errorf("BuildFindings(no findings) = %v, want nil", got)
	}
}

// TestBuildFindings_DistinctLinesSameContentGetDistinctIdentities is the
// confirmed-finding regression test: two DIFFERENT findings in the same
// verdict submission, same file, same (post-normalization) description,
// but different lines -- the exact "a coverage sentinel reports two real
// gaps in the same file with the same boilerplate wording" scenario the
// finding names -- must never collapse onto the same IdentityHash. Before
// this fix, ComputeFindingIdentity(kind, path, description) alone (Line
// deliberately excluded) made both hash identically, so the second
// finding was silently lost (UpsertReviewFinding's own ON CONFLICT clause
// only refreshes last_seen_at on a re-post of an already-known identity).
func TestBuildFindings_DistinctLinesSameContentGetDistinctIdentities(t *testing.T) {
	in := reviewpost.VerdictInput{
		Findings: []reviewpost.FindingInput{
			{SentinelKind: coverageKind(), Severity: review.RiskLevelMedium, FilePath: "internal/foo/bar.go", Line: intPtr(10), Description: "Missing test coverage for this function"},
			{SentinelKind: coverageKind(), Severity: review.RiskLevelMedium, FilePath: "internal/foo/bar.go", Line: intPtr(80), Description: "Missing test coverage for this function"},
		},
	}

	got := reviewpost.BuildFindings(in)
	if len(got) != 2 {
		t.Fatalf("BuildFindings() returned %d findings, want 2", len(got))
	}
	if got[0].IdentityHash == got[1].IdentityHash {
		t.Errorf("BuildFindings() gave both findings the SAME IdentityHash %q -- two distinct findings at different lines silently collapsed onto one review_findings row", got[0].IdentityHash)
	}
	// Every other field still carries through untouched -- only IdentityHash
	// is affected by the disambiguation.
	if got[0].Line == nil || *got[0].Line != 10 || got[1].Line == nil || *got[1].Line != 80 {
		t.Errorf("BuildFindings() Line fields = %v/%v, want 10/80 carried verbatim", got[0].Line, got[1].Line)
	}
}

// TestBuildFindings_SingleOccurrenceIdentityUnaffected proves the fix is
// scoped exactly to same-batch collisions: a finding whose own (kind,
// path, description) is UNIQUE within its own verdict submission still
// gets EXACTLY ComputeFindingIdentity's own return value -- byte for
// byte -- so the ordinary, single-finding-per-identity, shifted-line-
// still-matches behavior TestComputeFindingIdentity_SurvivesLineShift
// pins is completely unaffected by this fix.
func TestBuildFindings_SingleOccurrenceIdentityUnaffected(t *testing.T) {
	in := reviewpost.VerdictInput{
		Findings: []reviewpost.FindingInput{
			{SentinelKind: coverageKind(), Severity: review.RiskLevelMedium, FilePath: "internal/foo/bar.go", Line: intPtr(10), Description: "Missing test coverage for the error path."},
			{SentinelKind: docsDriftKind(), Severity: review.RiskLevelLow, FilePath: "docs/README.md", Line: intPtr(3), Description: "Stale example."},
		},
	}

	got := reviewpost.BuildFindings(in)
	if len(got) != 2 {
		t.Fatalf("BuildFindings() returned %d findings, want 2", len(got))
	}
	for i, f := range in.Findings {
		want := reviewpost.ComputeFindingIdentity(f.SentinelKind, f.FilePath, f.Description)
		if got[i].IdentityHash != want {
			t.Errorf("BuildFindings()[%d].IdentityHash = %q, want %q (an identity unique within its own batch must be left untouched)", i, got[i].IdentityHash, want)
		}
	}
	if got[0].IdentityHash == got[1].IdentityHash {
		t.Errorf("two genuinely different findings produced the SAME IdentityHash: %q", got[0].IdentityHash)
	}
}

// TestBuildFindings_RepeatedBatchIsDeterministic proves the disambiguation
// itself is pure/deterministic: calling BuildFindings twice with the exact
// same (already-validated) VerdictInput -- mirroring a redelivered outbox
// entry re-processing the identical posted verdict -- produces IDENTICAL
// IdentityHash values both times, in order, so a genuine redelivery still
// upserts onto the SAME two review_findings rows rather than minting two
// new ones.
func TestBuildFindings_RepeatedBatchIsDeterministic(t *testing.T) {
	in := reviewpost.VerdictInput{
		Findings: []reviewpost.FindingInput{
			{SentinelKind: coverageKind(), Severity: review.RiskLevelMedium, FilePath: "a.go", Line: intPtr(1), Description: "same text"},
			{SentinelKind: coverageKind(), Severity: review.RiskLevelMedium, FilePath: "a.go", Line: intPtr(2), Description: "same text"},
		},
	}

	first := reviewpost.BuildFindings(in)
	second := reviewpost.BuildFindings(in)
	if len(first) != 2 || len(second) != 2 {
		t.Fatalf("BuildFindings() returned %d/%d findings, want 2/2", len(first), len(second))
	}
	if first[0].IdentityHash != second[0].IdentityHash || first[1].IdentityHash != second[1].IdentityHash {
		t.Errorf("BuildFindings() not deterministic across repeated calls with the same input: first=%v, second=%v", first, second)
	}
}

// TestFindingStatus_BlocksMerge_FixRecordedStillBlocks pins the case that
// made this a function rather than an equality check at each call site.
//
// fix_recorded means a suggested fix was recorded and NEVER committed --
// the defect is untouched on the real head. Its own doc says it "is NOT a
// claim of resolution". An `== FindingStatusOpen` check at the merge gate
// nonetheless classed it as resolved, so recording a fix in shadow made
// an unresolved finding stop blocking merge, permanently, and across a
// later promotion to live.
//
// The table asserts the WHOLE set, not a sample: adding a status without
// deciding what it means here is what this test exists to catch.
func TestFindingStatus_BlocksMerge_FixRecordedStillBlocks(t *testing.T) {
	for _, tc := range []struct {
		status reviewpost.FindingStatus
		want   bool
		why    string
	}{
		{reviewpost.FindingStatusOpen, true, "nobody has answered it"},
		{reviewpost.FindingStatusFixRecorded, true, "recorded, never committed -- the defect is untouched on the real head"},
		{reviewpost.FindingStatusRebutted, false, "a maintainer answered it"},
		{reviewpost.FindingStatusFixPending, false, "remediation is owned by the sentinel lane"},
		{reviewpost.FindingStatusFixOpen, false, "remediation is owned by an open fix PR"},
		{reviewpost.FindingStatusFixMerged, false, "the fix really reached the head"},
		{reviewpost.FindingStatusFixApplied, false, "the commit really reached the head"},
		{reviewpost.FindingStatusFixed, false, "a later whole review confirmed the fix after the code under it changed"},
	} {
		if got := tc.status.BlocksMerge(); got != tc.want {
			t.Errorf("FindingStatus(%q).BlocksMerge() = %v, want %v: %s", tc.status, got, tc.want, tc.why)
		}
	}
}

// TestFindingStatus_EligibleForManualApply_FixRecordedStaysApplicable
// pins the case that left a finding permanently unfixable.
//
// Applying a suggestion while the repository's egress was suppressed
// marks it fix_recorded — correctly, since nothing reached the real head.
// The eligibility check was `status == Open`, so after the repository was
// promoted the maintainer clicking Apply to make the fix real got a 409
// forever: the defect still there, still blocking merge, and the one
// action that would have fixed it refused because it had been attempted
// once in shadow.
func TestFindingStatus_EligibleForManualApply_FixRecordedStaysApplicable(t *testing.T) {
	for _, tc := range []struct {
		status reviewpost.FindingStatus
		want   bool
		why    string
	}{
		{reviewpost.FindingStatusOpen, true, "nothing has been attempted"},
		{reviewpost.FindingStatusFixRecorded, true, "recorded in shadow, never committed -- after promotion this is exactly the action to take"},
		{reviewpost.FindingStatusRebutted, false, "a maintainer answered it"},
		{reviewpost.FindingStatusFixPending, false, "the sentinel lane owns the remediation"},
		{reviewpost.FindingStatusFixOpen, false, "an open fix PR owns it"},
		{reviewpost.FindingStatusFixMerged, false, "the fix reached the head"},
		{reviewpost.FindingStatusFixApplied, false, "the commit reached the head"},
		{reviewpost.FindingStatusFixed, false, "a later whole review confirmed it fixed"},
	} {
		if got := tc.status.EligibleForManualApply(); got != tc.want {
			t.Errorf("FindingStatus(%q).EligibleForManualApply() = %v, want %v: %s", tc.status, got, tc.want, tc.why)
		}
	}
}

// TestValidateFindingInput_CouldNotRead pins the could-not-read field's
// refusals (§26.1): absent is legal; each of the four kinds with a
// non-blank reference up to 512 bytes passes; an unknown kind, a blank
// reference and one over 512 bytes are refused, each with its own error;
// and the check runs after the line check, so a payload that already fails
// an earlier check keeps reporting the same first error.
func TestValidateFindingInput_CouldNotRead(t *testing.T) {
	t.Parallel()
	base := reviewpost.FindingInput{Severity: review.RiskLevelHigh, FilePath: "internal/retry/retry.go", Description: "Retries a non-idempotent call."}
	with := func(kind reviewpost.CouldNotReadKind, reference string) reviewpost.FindingInput {
		f := base
		f.CouldNotRead = &reviewpost.CouldNotRead{Kind: kind, Reference: reference}
		return f
	}
	tests := []struct {
		name string
		in   reviewpost.FindingInput
		want error
	}{
		{"absent", base, nil},
		{"other_repository", with(reviewpost.CouldNotReadOtherRepository, "acme/lib:pkg/retry.go"), nil},
		{"dependency_source", with(reviewpost.CouldNotReadDependencySource, "example.com/client@v1.4.0"), nil},
		{"runtime_setting", with(reviewpost.CouldNotReadRuntimeSetting, "RETRY_LIMIT"), nil},
		{"external_service", with(reviewpost.CouldNotReadExternalService, "https://billing.example.com"), nil},
		{"a reference of exactly 512 bytes", with(reviewpost.CouldNotReadRuntimeSetting, strings.Repeat("a", 512)), nil},
		{"an unknown kind", with("other", "x"), reviewpost.ErrInvalidCouldNotReadKind},
		{"an empty kind", with("", "x"), reviewpost.ErrInvalidCouldNotReadKind},
		{"an empty reference", with(reviewpost.CouldNotReadRuntimeSetting, ""), reviewpost.ErrEmptyCouldNotReadReference},
		{"a reference of spaces only", with(reviewpost.CouldNotReadRuntimeSetting, " \t\n "), reviewpost.ErrEmptyCouldNotReadReference},
		{"a reference that is only a placeholder token", with(reviewpost.CouldNotReadRuntimeSetting, " "+review.VerdictToolBearerPlaceholder+" "), reviewpost.ErrEmptyCouldNotReadReference},
		{"a reference of 513 bytes", with(reviewpost.CouldNotReadRuntimeSetting, strings.Repeat("a", 513)), reviewpost.ErrCouldNotReadReferenceTooLong},
		{"an unknown kind after a bad line: the line's error first", func() reviewpost.FindingInput {
			f := with("other", "x")
			zero := 0
			f.Line = &zero
			return f
		}(), reviewpost.ErrInvalidFindingLine},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := reviewpost.ValidateFindingInput(tc.in); !errors.Is(err, tc.want) || (tc.want == nil && err != nil) {
				t.Errorf("ValidateFindingInput() = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestBuildFinding_CouldNotRead pins what BuildFinding keeps of the field
// (§26.1): the kind as posted, the reference hardened as a stored why-line
// is (trimmed, placeholder tokens stripped, angle brackets escaped), and
// nothing of it in the finding's identity.
func TestBuildFinding_CouldNotRead(t *testing.T) {
	t.Parallel()
	in := reviewpost.FindingInput{Severity: review.RiskLevelHigh, FilePath: "a.go", Description: "d",
		CouldNotRead: &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadOtherRepository, Reference: "  acme/lib:<pkg>/retry.go " + review.VerdictToolBearerPlaceholder + "\n"}}
	got := reviewpost.BuildFinding(in)
	if got.CouldNotRead == nil || got.CouldNotRead.Kind != reviewpost.CouldNotReadOtherRepository || got.CouldNotRead.Reference != "acme/lib:&lt;pkg&gt;/retry.go" {
		t.Errorf("CouldNotRead = %+v, want the kind kept and the reference trimmed, stripped and escaped", got.CouldNotRead)
	}
	if in.CouldNotRead.Reference == got.CouldNotRead.Reference {
		t.Error("BuildFinding wrote the hardened reference back into its input")
	}
	plain := in
	plain.CouldNotRead = nil
	if reviewpost.BuildFinding(plain).IdentityHash != got.IdentityHash {
		t.Error("the could-not-read field changed the finding's identity")
	}
	if reviewpost.BuildFinding(plain).CouldNotRead != nil {
		t.Error("a finding with no could-not-read field got one")
	}
}

// TestBuildFindings_CarriesCouldNotRead pins the verdict's own construction
// path (BuildFindings, which the endpoint uses) against BuildFinding: the
// could-not-read field is carried and hardened the same way on both.
func TestBuildFindings_CarriesCouldNotRead(t *testing.T) {
	t.Parallel()
	f := reviewpost.FindingInput{Severity: review.RiskLevelHigh, FilePath: "a.go", Description: "d", Source: reviewpost.FindingSourcePrimary,
		CouldNotRead: &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadRuntimeSetting, Reference: " RETRY_<LIMIT> "}}
	got := reviewpost.BuildFindings(reviewpost.VerdictInput{Findings: []reviewpost.FindingInput{f, {Severity: review.RiskLevelLow, FilePath: "b.go", Description: "e", Source: reviewpost.FindingSourcePrimary}}})
	if len(got) != 2 {
		t.Fatalf("BuildFindings() = %d findings, want 2", len(got))
	}
	if want := reviewpost.BuildFinding(f).CouldNotRead; got[0].CouldNotRead == nil || *got[0].CouldNotRead != *want || want.Reference != "RETRY_&lt;LIMIT&gt;" {
		t.Errorf("BuildFindings()[0].CouldNotRead = %+v, want BuildFinding's %+v", got[0].CouldNotRead, want)
	}
	if got[1].CouldNotRead != nil {
		t.Errorf("BuildFindings()[1].CouldNotRead = %+v, want none", got[1].CouldNotRead)
	}
}

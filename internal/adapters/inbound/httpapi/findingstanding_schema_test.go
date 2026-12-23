package httpapi

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestFindingStandingSchema_MatchesTheDomainAndStaysOpen pins the wire
// enums a finding's standing reaches (§26.1) against what the server sends:
// FindingCouldNotRead.kind is reviewpost's four kinds, the ones
// ValidateFindingInput admits; ReviewReadoutFinding.standing is the six
// standings StoredFinding.Standing returns, dismissed included, its
// defectClass every class a list version names, and its two repair scopes
// the domain's three; and ShippableBlocker.input names every input
// ComputeShippable can raise a blocker for, in its order, could_not_read
// included. All of them are open enums (manifest.json's openEnums), so a
// later value is added without a MAJOR; so are the four finding-status
// enums, which name every reviewpost.FindingStatus, so a later status is
// too.
func TestFindingStandingSchema_MatchesTheDomainAndStaysOpen(t *testing.T) {
	t.Parallel()

	raw, err := contracts.FS.ReadFile("rest/v1/dtos.schema.json")
	if err != nil {
		t.Fatalf("read the REST schema: %v", err)
	}
	var schema struct {
		Defs map[string]struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("parse the REST schema: %v", err)
	}

	kinds := []string{
		string(reviewpost.CouldNotReadOtherRepository),
		string(reviewpost.CouldNotReadDependencySource),
		string(reviewpost.CouldNotReadRuntimeSetting),
		string(reviewpost.CouldNotReadExternalService),
	}
	if got := schema.Defs["FindingCouldNotRead"].Properties["kind"].Enum; !slices.Equal(got, kinds) {
		t.Errorf("FindingCouldNotRead.kind enum = %v, want %v", got, kinds)
	}
	for _, kind := range kinds {
		in := reviewpost.FindingInput{Severity: review.RiskLevelHigh, FilePath: "a.go", Description: "d", CouldNotRead: &reviewpost.CouldNotRead{Kind: reviewpost.CouldNotReadKind(kind), Reference: "r"}}
		if err := reviewpost.ValidateFindingInput(in); err != nil {
			t.Errorf("the contract's kind %q is refused by the domain: %v", kind, err)
		}
	}

	standings := []string{
		string(reviewpost.StandingBlocking),
		string(reviewpost.StandingCouldNotRead),
		string(reviewpost.StandingOptional),
		string(reviewpost.StandingSuggestion),
		string(reviewpost.StandingResolved),
		string(reviewpost.StandingDismissed),
	}
	if got := schema.Defs["ReviewReadoutFinding"].Properties["standing"].Enum; !slices.Equal(got, standings) {
		t.Errorf("ReviewReadoutFinding.standing enum = %v, want %v", got, standings)
	}

	// A stored class keeps the name its own list version gave it, so the
	// readout may serve a class of any version.
	var classes []string
	for version := 1; version <= review.DefectClassListVersion; version++ {
		for _, c := range review.DefectClasses(version) {
			if !slices.Contains(classes, string(c)) {
				classes = append(classes, string(c))
			}
		}
	}
	if got := schema.Defs["ReviewReadoutFinding"].Properties["defectClass"].Enum; !slices.Equal(got, classes) {
		t.Errorf("ReviewReadoutFinding.defectClass enum = %v, want %v", got, classes)
	}
	scopes := []string{string(review.RepairScopeLocal), string(review.RepairScopePattern), string(review.RepairScopeRethink)}
	for _, property := range []string{"repairScope", "reportedRepairScope"} {
		if got := schema.Defs["ReviewReadoutFinding"].Properties[property].Enum; !slices.Equal(got, scopes) {
			t.Errorf("ReviewReadoutFinding.%s enum = %v, want %v", property, got, scopes)
		}
	}

	statuses := []string{
		string(reviewpost.FindingStatusOpen),
		string(reviewpost.FindingStatusRebutted),
		string(reviewpost.FindingStatusFixPending),
		string(reviewpost.FindingStatusFixOpen),
		string(reviewpost.FindingStatusFixMerged),
		string(reviewpost.FindingStatusFixApplied),
		string(reviewpost.FindingStatusFixRecorded),
		string(reviewpost.FindingStatusFixed),
	}
	statusDefs := []string{"ReviewFinding", "ReviewReadoutFinding", "ReviewAnalyticsFindingStatusCount", "ReviewAnalyticsFindingSourceCount"}
	for _, def := range statusDefs {
		if got := schema.Defs[def].Properties["status"].Enum; !slices.Equal(got, statuses) {
			t.Errorf("%s.status enum = %v, want %v", def, got, statuses)
		}
	}

	// Every input raised at once, so the assessment names them all, in
	// ComputeShippable's own order.
	every := review.ComputeShippable(review.RiskLevelHigh, review.TestsCoverageState(""), review.PremiseStateQuestionable, review.DescriptionAdequacyMisleading, review.CounterReviewSkipped,
		review.OpenFindings{Known: true, High: 1, CouldNotRead: review.SeverityCounts{High: 1}}, review.ContestedPointsPresent)
	var inputs []string
	for _, b := range every.Blockers() {
		inputs = append(inputs, string(b.Input))
	}
	if got := schema.Defs["ShippableBlocker"].Properties["input"].Enum; !slices.Equal(got, inputs) {
		t.Errorf("ShippableBlocker.input enum = %v, want every input the server can send %v", got, inputs)
	}

	var manifest struct {
		OpenEnums []string `json:"openEnums"`
	}
	if err := json.NewDecoder(strings.NewReader(contracts.ManifestJSON)).Decode(&manifest); err != nil {
		t.Fatalf("parse manifest.json: %v", err)
	}
	pointers := []string{
		"rest/v1/dtos.schema.json#/$defs/FindingCouldNotRead/properties/kind",
		"rest/v1/dtos.schema.json#/$defs/ReviewReadoutFinding/properties/standing",
		"rest/v1/dtos.schema.json#/$defs/ReviewReadoutFinding/properties/defectClass",
		"rest/v1/dtos.schema.json#/$defs/ReviewReadoutFinding/properties/repairScope",
		"rest/v1/dtos.schema.json#/$defs/ReviewReadoutFinding/properties/reportedRepairScope",
		"rest/v1/dtos.schema.json#/$defs/ShippableBlocker/properties/input",
	}
	for _, def := range statusDefs {
		pointers = append(pointers, "rest/v1/dtos.schema.json#/$defs/"+def+"/properties/status")
	}
	for _, pointer := range pointers {
		if !slices.Contains(manifest.OpenEnums, pointer) {
			t.Errorf("manifest.json's openEnums lacks %s: a value added later would grade MAJOR", pointer)
		}
	}
}

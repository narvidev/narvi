package httpapi

// This file pins the wire shape of a merge assessment (contracts 1.52.0,
// MergeCriterion): decisionInboxItemToDTO's unmetCriteria on an inbox
// row, and the schema's two open enums against the domain they are read
// from.

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	domaindecisioninbox "github.com/narvidev/narvi/internal/domain/decisioninbox"
)

// TestDecisionInboxItemToDTO_UnmetCriteria pins the mapping of
// Item.UnmetCriteria onto the wire: every field of every entry, in the
// assessment's order, subject null except for a required check; [] on a
// ready pull-request row, never an absent key; no key at all on a row
// that is not a pull request.
func TestDecisionInboxItemToDTO_UnmetCriteria(t *testing.T) {
	t.Parallel()

	pullRequest := func(kind domaindecisioninbox.Kind, unmet []autoapproval.UnmetCriterion) decisioninbox.Item {
		return decisioninbox.Item{
			Kind:           kind,
			Title:          "a pull request",
			EnteredQueueAt: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
			RepoFullName:   "acme/widgets",
			PRNumber:       42,
			HTMLURL:        "https://github.com/acme/widgets/pull/42",
			HeadSHA:        "headsha42",
			Provenance:     &domaindecisioninbox.Provenance{Kind: domaindecisioninbox.ProvenanceDirect},
			UnmetCriteria:  unmet,
		}
	}

	tests := []struct {
		name string
		item decisioninbox.Item
		// want is the item's unmetCriteria as encoded, or "" when the key
		// must be absent.
		want string
	}{
		{
			name: "a pull-request row lists every entry, in order",
			item: pullRequest(domaindecisioninbox.KindNeedsReview, []autoapproval.UnmetCriterion{
				{Criterion: autoapproval.CriterionOpenFindings, Kind: autoapproval.CriterionKindReview, Reason: autoapproval.ReasonOpenFinding},
				{Criterion: autoapproval.CriterionRequiredCheck, Kind: autoapproval.CriterionKindWaiting, Subject: "ci/build", Reason: "required check \"ci/build\" has not reported at the current head"},
				{Criterion: autoapproval.CriterionCI, Kind: autoapproval.CriterionKindFailed, Reason: autoapproval.ReasonCIFailed},
				{Criterion: autoapproval.CriterionShippable, Kind: autoapproval.CriterionKindReview, Reason: autoapproval.ReasonNotShippableAuto, Waived: true},
			}),
			want: `[` +
				`{"criterion":"open_findings","kind":"review","reason":"this pull request has an open, unresolved review finding","subject":null,"waived":false},` +
				`{"criterion":"required_check","kind":"waiting","reason":"required check \"ci/build\" has not reported at the current head","subject":"ci/build","waived":false},` +
				`{"criterion":"ci","kind":"failed","reason":"CI failed at the current head","subject":null,"waived":false},` +
				`{"criterion":"shippable","kind":"review","reason":"the verdict's shippable classification is not auto","subject":null,"waived":true}` +
				`]`,
		},
		{
			name: "a ready pull-request row carries an empty list",
			item: pullRequest(domaindecisioninbox.KindReadyToMerge, nil),
			want: `[]`,
		},
		{
			name: "a handoff row lists that one entry",
			item: pullRequest(domaindecisioninbox.KindAwaitingApproval, []autoapproval.UnmetCriterion{
				{Criterion: autoapproval.CriterionHandoff, Kind: autoapproval.CriterionKindNeedsPerson, Reason: autoapproval.ReasonHandoff},
			}),
			want: `[{"criterion":"handoff","kind":"needs_person","reason":"this pull request is a handoff item, not an ordinary code-review merge decision","subject":null,"waived":false}]`,
		},
		{
			name: "a plan row carries no list",
			item: decisioninbox.Item{
				Kind:           domaindecisioninbox.KindAwaitingApproval,
				Title:          "plan-mode plan",
				EnteredQueueAt: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
				PlanID:         "11111111-1111-1111-1111-111111111111",
			},
			want: "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(decisionInboxItemToDTO(tc.item))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(encoded, &fields); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			got, present := fields["unmetCriteria"]
			if tc.want == "" {
				if present {
					t.Errorf("unmetCriteria = %s, want the key absent", got)
				}
				return
			}
			if !present {
				t.Fatalf("unmetCriteria absent, want %s", tc.want)
			}
			if string(got) != tc.want {
				t.Errorf("unmetCriteria =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

// TestMergeCriterionSchema_MatchesTheDomainAndStaysOpen pins
// $defs/MergeCriterion against what the server sends: its criterion enum
// is autoapproval.Criteria(), in the same order, and its kind enum the
// domain's five kinds. Both are open enums (manifest.json's openEnums),
// so a later criterion or kind is added without a MAJOR and a client
// shows a value it does not know by its reason.
func TestMergeCriterionSchema_MatchesTheDomainAndStaysOpen(t *testing.T) {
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
	def, ok := schema.Defs["MergeCriterion"]
	if !ok {
		t.Fatal("$defs/MergeCriterion is missing")
	}

	var criteria []string
	for _, c := range autoapproval.Criteria() {
		criteria = append(criteria, string(c))
	}
	if got := def.Properties["criterion"].Enum; !slices.Equal(got, criteria) {
		t.Errorf("MergeCriterion.criterion enum = %v, want autoapproval.Criteria() %v", got, criteria)
	}
	kinds := []string{
		string(autoapproval.CriterionKindUnread),
		string(autoapproval.CriterionKindReview),
		string(autoapproval.CriterionKindFailed),
		string(autoapproval.CriterionKindWaiting),
		string(autoapproval.CriterionKindNeedsPerson),
	}
	if got := def.Properties["kind"].Enum; !slices.Equal(got, kinds) {
		t.Errorf("MergeCriterion.kind enum = %v, want %v", got, kinds)
	}

	var manifest struct {
		OpenEnums []string `json:"openEnums"`
	}
	if err := json.NewDecoder(strings.NewReader(contracts.ManifestJSON)).Decode(&manifest); err != nil {
		t.Fatalf("parse manifest.json: %v", err)
	}
	for _, pointer := range []string{
		"rest/v1/dtos.schema.json#/$defs/MergeCriterion/properties/criterion",
		"rest/v1/dtos.schema.json#/$defs/MergeCriterion/properties/kind",
	} {
		if !slices.Contains(manifest.OpenEnums, pointer) {
			t.Errorf("manifest.json's openEnums lacks %s: a value added later would grade MAJOR", pointer)
		}
	}
}

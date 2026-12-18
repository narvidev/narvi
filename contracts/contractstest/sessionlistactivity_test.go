package contractstest

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
)

// sessionListActivityTwins pairs each enum of SessionListActivity, the
// activity GET /api/sessions carries on each row (technical plan §43.20),
// with its twin in SessionActivity, the status route's: the list's values
// are the status route's for the same session, so each pair holds the same
// values, and each is open (contracts/manifest.json's openEnums) exactly
// when its twin is. Each is a JSON Pointer into rest/v1/dtos.schema.json.
var sessionListActivityTwins = []struct{ list, status string }{
	{"/$defs/SessionListActivity/properties/activity", "/$defs/SessionActivity/properties/activity"},
	{"/$defs/SessionListActivity/properties/awaiting/properties/kind", "/$defs/SessionActivity/properties/awaiting/properties/kind"},
	{"/$defs/SessionListActivity/properties/lastRun/properties/outcome", "/$defs/SessionActivity/properties/lastRun/properties/outcome"},
	{"/$defs/SessionListActivity/properties/lastRun/properties/failureReason", "/$defs/SessionActivity/properties/lastRun/properties/failureReason"},
}

// openEnumEntry is pointer's entry in contracts/manifest.json's openEnums.
func openEnumEntry(pointer string) string {
	return restDTOsSchemaPath + "#" + pointer
}

// schemaNode resolves a JSON Pointer of plain names (no ~ escapes: none of
// sessionListActivityTwins needs one) in a decoded schema.
func schemaNode(doc map[string]any, pointer string) (map[string]any, error) {
	node := doc
	for _, name := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		next, ok := node[name].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s: no object at %q", pointer, name)
		}
		node = next
	}
	return node, nil
}

// enumValues is node's enum as a sorted list of each value's JSON (null
// included), so two enums compare equal whatever their order.
func enumValues(node map[string]any, pointer string) ([]string, error) {
	values, ok := node["enum"].([]any)
	if !ok || len(values) == 0 {
		return nil, fmt.Errorf("%s: no enum", pointer)
	}
	out := make([]string, len(values))
	for i, v := range values {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out[i] = string(raw)
	}
	slices.Sort(out)
	return out, nil
}

// twinEnumMismatches returns, for every pair of sessionListActivityTwins in
// schema and openEnums, each way the list's enum differs from its twin: a
// value one has and the other lacks, or one open and the other closed. An
// enum missing from schema is a mismatch too.
func twinEnumMismatches(schema map[string]any, openEnums []string) []string {
	var out []string
	for _, pair := range sessionListActivityTwins {
		values := map[string][]string{}
		for _, pointer := range []string{pair.list, pair.status} {
			node, err := schemaNode(schema, pointer)
			if err == nil {
				values[pointer], err = enumValues(node, pointer)
			}
			if err != nil {
				out = append(out, err.Error())
			}
		}
		for _, v := range values[pair.list] {
			if !slices.Contains(values[pair.status], v) {
				out = append(out, fmt.Sprintf("%s has %s, its twin %s does not", pair.list, v, pair.status))
			}
		}
		for _, v := range values[pair.status] {
			if !slices.Contains(values[pair.list], v) {
				out = append(out, fmt.Sprintf("%s has %s, its twin %s does not", pair.status, v, pair.list))
			}
		}
		listOpen, statusOpen := slices.Contains(openEnums, openEnumEntry(pair.list)), slices.Contains(openEnums, openEnumEntry(pair.status))
		if listOpen != statusOpen {
			out = append(out, fmt.Sprintf("%s open %v, its twin %s open %v", pair.list, listOpen, pair.status, statusOpen))
		}
	}
	return out
}

// readSchemaAndOpenEnums decodes rest/v1/dtos.schema.json as embedded and
// contracts/manifest.json's openEnums.
func readSchemaAndOpenEnums(t *testing.T) (map[string]any, []string) {
	t.Helper()
	data, err := contracts.FS.ReadFile(restDTOsSchemaPath)
	if err != nil {
		t.Fatalf("read %s: %v", restDTOsSchemaPath, err)
	}
	var schema map[string]any
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatalf("parse %s: %v", restDTOsSchemaPath, err)
	}
	raw, err := os.ReadFile("../manifest.json")
	if err != nil {
		t.Fatalf("read manifest.json: %v", err)
	}
	var m struct {
		OpenEnums []string `json:"openEnums"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("parse manifest.json: %v", err)
	}
	return schema, m.OpenEnums
}

// TestSessionListActivity_EnumsMatchTheirTwins: each of the list's four
// enums holds its twin's values and is open exactly when its twin is, so a
// value added to SessionActivity's is added to the list's in the same pull
// request, graded alike (contracts/COMPATIBILITY.md, rule 11: MINOR for an
// enum in the merge base's openEnums, MAJOR otherwise). The check itself is
// shown to fail on a value one twin lacks, either way, and on one twin open
// and the other closed, either way.
func TestSessionListActivity_EnumsMatchTheirTwins(t *testing.T) {
	schema, openEnums := readSchemaAndOpenEnums(t)
	if problems := twinEnumMismatches(schema, openEnums); len(problems) > 0 {
		t.Fatalf("the list's activity enums differ from their twins:\n%s", strings.Join(problems, "\n"))
	}

	withValue := func(pointer string) func(map[string]any, []string) []string {
		return func(doc map[string]any, open []string) []string {
			node, err := schemaNode(doc, pointer)
			if err != nil {
				t.Fatal(err)
			}
			node["enum"] = append(slices.Clone(node["enum"].([]any)), "zz_added_to_one_twin")
			return open
		}
	}
	opened := func(pointer string) func(map[string]any, []string) []string {
		return func(_ map[string]any, open []string) []string {
			return append(slices.Clone(open), openEnumEntry(pointer))
		}
	}
	closed := func(pointer string) func(map[string]any, []string) []string {
		return func(_ map[string]any, open []string) []string {
			return slices.DeleteFunc(slices.Clone(open), func(e string) bool { return e == openEnumEntry(pointer) })
		}
	}
	type mutant struct {
		name   string
		mutate func(map[string]any, []string) []string
	}
	var mutants []mutant
	for _, pair := range sessionListActivityTwins {
		mutants = append(mutants,
			mutant{"a value only the list's " + pair.list + " has", withValue(pair.list)},
			mutant{"a value only the status's " + pair.status + " has", withValue(pair.status)},
		)
		if slices.Contains(openEnums, openEnumEntry(pair.status)) {
			mutants = append(mutants,
				mutant{"the list's " + pair.list + " closed, its twin open", closed(pair.list)},
				mutant{"the status's " + pair.status + " closed, its twin open", closed(pair.status)},
			)
		} else {
			mutants = append(mutants,
				mutant{"the list's " + pair.list + " opened, its twin closed", opened(pair.list)},
				mutant{"the status's " + pair.status + " opened, its twin closed", opened(pair.status)},
			)
		}
	}
	for _, m := range mutants {
		t.Run(m.name, func(t *testing.T) {
			doc, open := readSchemaAndOpenEnums(t)
			if problems := twinEnumMismatches(doc, m.mutate(doc, open)); len(problems) == 0 {
				t.Fatal("the mismatch went unnoticed")
			}
		})
	}
}

// TestSessionListActivityRoundTrip: the list's activity validates and
// round-trips with its gate and its last run present or null, and refuses
// the status route's other fields (an id or a time beside the gate's kind,
// the run's turn id) and a value its enums lack.
func TestSessionListActivityRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/SessionListActivity")

	roundTrip(t, sch, restdtos.SessionListActivity{Activity: restdtos.SessionListActivityActivityIdle})
	roundTrip(t, sch, restdtos.SessionListActivity{
		Activity: restdtos.SessionListActivityActivityAwaitingApproval,
		Awaiting: &restdtos.SessionListActivityAwaiting{Kind: restdtos.SessionListActivityAwaitingKindPlan},
		LastRun: &restdtos.SessionListActivityLastRun{
			Outcome:       restdtos.SessionListActivityLastRunOutcomeFailed,
			FailureReason: &restdtos.SessionListActivityLastRunFailureReason{Value: "timeout"},
		},
	})

	for _, tc := range []struct {
		name    string
		body    string
		wantErr bool
	}{
		{name: "idle, no gate, no run", body: `{"activity":"idle","awaiting":null,"lastRun":null}`},
		{name: "running after a cancelled run", body: `{"activity":"running","awaiting":null,"lastRun":{"outcome":"cancelled","failureReason":"cancelled"}}`},
		{name: "a gate's id beside its kind", body: `{"activity":"awaiting_approval","awaiting":{"kind":"plan","id":"` + testSessionID + `"},"lastRun":null}`, wantErr: true},
		{name: "a gate's since beside its kind", body: `{"activity":"awaiting_approval","awaiting":{"kind":"plan","since":"` + time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339) + `"},"lastRun":null}`, wantErr: true},
		{name: "the run's turn id", body: `{"activity":"finished","awaiting":null,"lastRun":{"turnId":"` + testSessionID + `","outcome":"completed","failureReason":null}}`, wantErr: true},
		{name: "no lastRun key", body: `{"activity":"idle","awaiting":null}`, wantErr: true},
		{name: "an activity the status has not", body: `{"activity":"active","awaiting":null,"lastRun":null}`, wantErr: true},
		{name: "a reason the status has not", body: `{"activity":"finished","awaiting":null,"lastRun":{"outcome":"failed","failureReason":"crashed"}}`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateJSON(t, sch, []byte(tc.body)); (err != nil) != tc.wantErr {
				t.Fatalf("schema: %v, want an error: %v", err, tc.wantErr)
			}
		})
	}
}

// TestSessionRoundTrip_Activity: Session.activity is optional -- every row
// of GET /api/sessions carries it, every other response leaves the key out
// -- and, when present, a SessionListActivity, never null.
func TestSessionRoundTrip_Activity(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/Session")
	listed := restdtos.Session{
		Id: testSessionID, Status: restdtos.SessionStatusCreated, SpawnSource: restdtos.SessionSpawnSourceWeb,
		CreatedAt: time.Date(2026, 7, 15, 9, 0, 0, 0, time.UTC), UpdatedAt: time.Date(2026, 7, 15, 9, 0, 0, 0, time.UTC),
		Repos: []restdtos.AutomationReposElem{}, Runtime: "opencode",
		Activity: &restdtos.SessionListActivity{Activity: restdtos.SessionListActivityActivityRunning},
	}
	roundTrip(t, sch, listed)

	valid, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		activity any
		absent   bool
		wantErr  bool
	}{
		{name: "running", activity: map[string]any{"activity": "running", "awaiting": nil, "lastRun": nil}},
		{name: "absent", absent: true},
		{name: "null", activity: nil, wantErr: true},
		{name: "the status route's whole answer", activity: map[string]any{"activity": "running", "awaiting": nil, "lastRun": nil, "settled": false}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(valid, &doc); err != nil {
				t.Fatal(err)
			}
			if tc.absent {
				delete(doc, "activity")
			} else {
				doc["activity"] = tc.activity
			}
			data, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateJSON(t, sch, data); (err != nil) != tc.wantErr {
				t.Fatalf("schema: %v, want an error: %v\n%s", err, tc.wantErr, data)
			}
		})
	}
}

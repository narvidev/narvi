package contractstest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
)

// tracePathPattern is the one pattern a path of a step's manifest carries
// (technical plan §52.3): any character but a control character, at most
// 1000 of them. Paths are kept in clear by the owner's decision of
// 2026-12-18; nothing else of a manifest is text.
const tracePathPattern = `^[^\x00-\x1f\x7f]{1,1000}$`

// sandboxEventsDefs reads sandbox-ws/v1/events.schema.json's $defs from
// contracts.FS, the copy the binary embeds.
func sandboxEventsDefs(t *testing.T) map[string]any {
	t.Helper()
	raw, err := contracts.FS.ReadFile("sandbox-ws/v1/events.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Defs
}

// TestStepManifestsCarryNoTextButPaths extends technical plan §46.5's first
// check to a step's manifest (§52.9): walked like a turn's facts, every
// string of the event an agent sends and of the response a reader gets is
// an enum, a constant or an identifier bound by a pattern, but for the
// fields named here -- the paths, which carry exactly tracePathPattern, and
// the timestamps and the event's envelope ids, which every event and
// response shares. A field added later with free text fails here.
func TestStepManifestsCarryNoTextButPaths(t *testing.T) {
	tests := []struct {
		name    string
		defs    map[string]any
		root    string
		reach   []string
		allowed map[string]string // property pointer suffix -> what it may be
	}{
		{
			name:  "the step_manifest event",
			defs:  sandboxEventsDefs(t),
			root:  "StepManifest",
			reach: []string{"StepManifest", "TraceUnit", "TraceAction", "RequestPart"},
			allowed: map[string]string{
				"/TraceUnit/properties/origin":       "path",
				"/TraceAction/properties/path":       "path",
				"/StepManifest/properties/messageId": "envelope",
				"/StepManifest/properties/sessionId": "envelope",
			},
		},
		{
			name:  "the read of a turn's steps",
			defs:  restDTOsDefs(t),
			root:  "ListTurnStepsResponse",
			reach: []string{"ListTurnStepsResponse", "TurnStep", "TurnStepUnit", "TurnStepAction"},
			allowed: map[string]string{
				"/TurnStepUnit/properties/origin": "path",
				"/TurnStepAction/properties/path": "path",
				"/TurnStep/properties/recordedAt": "timestamp",
			},
		},
		{
			name:  "the aggregate of units' presence",
			defs:  restDTOsDefs(t),
			root:  "DecisionTraceUnitsResponse",
			reach: []string{"DecisionTraceUnitsResponse", "DecisionTraceCoverage", "DecisionTraceOrigin", "DecisionTraceVersion"},
			allowed: map[string]string{
				"/DecisionTraceOrigin/properties/origin":       "path",
				"/DecisionTraceUnitsResponse/properties/since": "timestamp",
				"/DecisionTraceOrigin/properties/firstSeen":    "timestamp",
				"/DecisionTraceOrigin/properties/lastSeen":     "timestamp",
				"/DecisionTraceVersion/properties/firstSeen":   "timestamp",
				"/DecisionTraceVersion/properties/lastSeen":    "timestamp",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newContentWalker(tt.defs)
			w.walk(map[string]any{"$ref": "#/$defs/" + tt.root}, "#")
			for _, name := range tt.reach {
				if !w.reached[name] {
					t.Errorf("the walk never reached %s", name)
				}
			}
			if w.strings == 0 {
				t.Fatal("the walk checked no string")
			}
			for _, p := range w.problems {
				ptr, _, _ := strings.Cut(p, ": ")
				kind := ""
				for suffix, k := range tt.allowed {
					if strings.HasSuffix(ptr, suffix) {
						kind = k
					}
				}
				switch kind {
				case "path":
					if got := schemaAt(t, tt.defs, ptr)["pattern"]; got != tracePathPattern {
						t.Errorf("%s: a path carries pattern %v, want %q", ptr, got, tracePathPattern)
					}
				case "timestamp":
					if got := schemaAt(t, tt.defs, ptr)["format"]; got != "date-time" {
						t.Errorf("%s: format %v, want date-time", ptr, got)
					}
				case "envelope":
				default:
					t.Errorf("a step's manifest may carry text at %s", p)
				}
			}
		})
	}
}

// schemaAt resolves a walker pointer, #/$defs/<Name>/properties/<prop>.
func schemaAt(t *testing.T, defs map[string]any, ptr string) map[string]any {
	t.Helper()
	rest := strings.TrimPrefix(ptr, "#/$defs/")
	name, prop, ok := strings.Cut(rest, "/properties/")
	if !ok {
		t.Fatalf("pointer %s is not a property of a $defs entry", ptr)
	}
	def, _ := defs[name].(map[string]any)
	props, _ := def["properties"].(map[string]any)
	node, _ := props[prop].(map[string]any)
	if node == nil {
		t.Fatalf("pointer %s resolves to nothing", ptr)
	}
	return node
}

// TestTurnFactsReachNoStepManifest holds the other side of §52.9: a turn's
// facts, which are exported and fed out (§46.5), reach no definition of a
// step's manifest nor of the aggregate of units' presence (§52.7), so no
// path, git id or HMAC of content can ride them.
func TestTurnFactsReachNoStepManifest(t *testing.T) {
	w := newContentWalker(restDTOsDefs(t))
	w.walk(map[string]any{"$ref": "#/$defs/TurnFacts"}, "#")
	for _, name := range []string{
		"ListTurnStepsResponse", "TurnStep", "TurnStepUnit", "TurnStepAction",
		"DecisionTraceUnitsResponse", "DecisionTraceCoverage", "DecisionTraceOrigin", "DecisionTraceVersion",
	} {
		if w.reached[name] {
			t.Errorf("TurnFacts reaches %s", name)
		}
	}
	if !w.reached["TurnFacts"] {
		t.Fatal("the walk never reached TurnFacts")
	}
}

// TestStepManifestRoundTrip runs §9.2's contract-test sequence over a
// step_manifest the pi adapter will send (technical plan §52.3), and holds
// the schema to the shapes that keep text out of it: a digest that is a
// command line, a version that is a file's text and a kind that is a
// sentence are each refused. Its bounds (units, actions, ordinals) are the
// domain's (decisiontrace.Manifest.Validate): the compatibility checker
// grades no maximum.
func TestStepManifestRoundTrip(t *testing.T) {
	sch := compileSchema(t, "sandbox-ws/v1/events.schema.json", "")
	str := func(s string) *string { return &s }
	yes := true
	digest := strings.Repeat("ab", 32)
	blob := strings.Repeat("0f", 20)
	model := "provider/model-1"
	size := 18000
	sha := strings.Repeat("cd", 32)
	sub := "sub_1"
	roundTrip(t, sch, sandboxws.StepManifest{
		Type: "step_manifest", MessageId: "m1", SessionId: testSessionID, Gen: 1,
		StepId: "m1.main.3.s", SubTaskId: &sub, Index: 3, Capture: "recorded", Segmented: true, Rebased: false,
		Entered: []sandboxws.TraceUnit{
			{Ordinal: 7, Kind: "adr", Origin: str("docs/adr/0001-x.md"), Repo: str("app"), Version: &blob, Partial: &yes},
			{Ordinal: 8, Kind: "tool_result", Origin: str("bash:call_9"), Version: &digest},
		},
		Left: []int{2, 3},
		Decision: []sandboxws.TraceAction{
			{Class: "read", Path: str("docs/adr/0001-x.md"), Heuristic: &yes},
			{Class: "execute", Program: str("go"), Digest: &digest},
		},
		ResponseModel: &model, InputTransformed: &yes, PayloadSha256: &sha, PayloadBytes: &size,
	})

	frame := func(edit string) []byte {
		return []byte(`{"type":"step_manifest","messageId":"m1","sessionId":"` + testSessionID +
			`","gen":1,"stepId":"s1","index":1,"capture":"recorded","segmented":true,"rebased":true,"left":[],` + edit + `}`)
	}
	refused := []struct {
		name, edit string
	}{
		{"a digest that is a command line", `"entered":[],"decision":[{"class":"execute","digest":"go test ./..."}]`},
		{"a version that is a file's text", `"entered":[{"ordinal":1,"kind":"file","version":"package main"}],"decision":[{"class":"respond"}]`},
		{"a kind that is a sentence", `"entered":[{"ordinal":1,"kind":"The File"}],"decision":[{"class":"respond"}]`},
		{"a program that is a command line", `"entered":[],"decision":[{"class":"execute","program":"go test"}]`},
		{"a path holding a newline", `"entered":[],"decision":[{"class":"read","path":"a\nb"}]`},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			if err := validateJSON(t, sch, frame(tt.edit)); err == nil {
				t.Fatalf("the schema accepted %s", tt.edit)
			}
		})
	}
	if err := validateJSON(t, sch, frame(`"entered":[{"ordinal":1,"kind":"later_kind"}],"decision":[{"class":"later_class"}]`)); err != nil {
		t.Fatalf("a later kind and class must be read, never refused: %v", err)
	}
}

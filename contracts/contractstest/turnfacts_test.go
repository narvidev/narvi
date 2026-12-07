package contractstest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
)

// contentWalker walks one schema node and everything it reaches, local
// $refs included, and records every place a string could carry content
// (technical plan §46.5): a string with no enum, const, pattern or uuid
// format, a node with no type at all, an object that admits properties it
// does not name, and an array with no item schema. It also records every
// property's description, so the OTel annotation of each can be checked.
type contentWalker struct {
	defs map[string]any
	// reached holds the $defs entries the walk reached through a $ref.
	reached map[string]bool
	// strings counts the string nodes checked, so a walk that checked
	// nothing cannot pass for one that found nothing.
	strings      int
	problems     []string
	descriptions map[string]string
}

func newContentWalker(defs map[string]any) *contentWalker {
	return &contentWalker{defs: defs, reached: map[string]bool{}, descriptions: map[string]string{}}
}

func (w *contentWalker) fail(ptr, format string, args ...any) {
	w.problems = append(w.problems, ptr+": "+fmt.Sprintf(format, args...))
}

func (w *contentWalker) walk(node any, ptr string) {
	obj, ok := node.(map[string]any)
	if !ok {
		if b, isBool := node.(bool); isBool && !b {
			return // false admits nothing
		}
		w.fail(ptr, "a schema of %v admits any string", node)
		return
	}

	if ref, ok := obj["$ref"].(string); ok {
		name, local := strings.CutPrefix(ref, "#/$defs/")
		target, found := w.defs[name]
		switch {
		case !local || !found:
			w.fail(ptr, "$ref %q does not name a $defs entry of this file", ref)
		case !w.reached[name]:
			w.reached[name] = true
			w.walk(target, "#/$defs/"+name)
		}
	}

	types := schemaTypes(obj["type"])
	_, hasEnum := obj["enum"]
	_, hasConst := obj["const"]
	// A node whose only constraints are its union's members is checked
	// through them, below.
	_, hasAnyOf := obj["anyOf"]
	_, hasOneOf := obj["oneOf"]
	if len(types) == 0 && obj["$ref"] == nil && !hasEnum && !hasConst && !hasAnyOf && !hasOneOf {
		w.fail(ptr, "no type: it admits any string")
	}

	if slices.Contains(types, "string") {
		w.strings++
		pattern, hasPattern := obj["pattern"]
		if !hasEnum && !hasConst && !hasPattern && obj["format"] != "uuid" {
			w.fail(ptr, "a string with no enum, const, pattern or uuid format: free text")
		}
		if hasPattern && !hasEnum && !hasConst {
			w.checkPattern(ptr, pattern)
		}
	}

	if slices.Contains(types, "object") {
		if ap, ok := obj["additionalProperties"].(bool); !ok || ap {
			w.fail(ptr, "an object whose additionalProperties is not false admits strings it does not name")
		}
		props, _ := obj["properties"].(map[string]any)
		for _, name := range sortedKeys(props) {
			p := ptr + "/properties/" + name
			prop, _ := props[name].(map[string]any)
			desc, _ := prop["description"].(string)
			w.descriptions[p] = desc
			w.walk(props[name], p)
		}
	}
	if extra, ok := obj["additionalProperties"].(map[string]any); ok {
		w.walk(extra, ptr+"/additionalProperties")
	}

	if slices.Contains(types, "array") {
		items, ok := obj["items"]
		if !ok {
			w.fail(ptr, "an array with no items schema admits any string")
		} else {
			w.walk(items, ptr+"/items")
		}
	}

	for _, kw := range []string{"anyOf", "oneOf"} {
		members, _ := obj[kw].([]any)
		for i, m := range members {
			w.walk(m, fmt.Sprintf("%s/%s/%d", ptr, kw, i))
		}
	}
}

// freeTextCanaries are strings no identifier, version or hash ever is: text
// with a space, a tab or a line break, and a run longer than any bounded
// identifier. A pattern that admits one of them binds nothing, and a string
// it constrains can carry content (technical plan §46.5).
var freeTextCanaries = []string{"a b", "a\tb", "a\nb", strings.Repeat("a", 1025)}

// checkPattern records a pattern that does not bound its string: one that is
// not anchored at both ends (a JSON Schema pattern matches anywhere in the
// value, so an unanchored one constrains only part of it), one Go cannot
// compile, or one that admits a free-text canary.
func (w *contentWalker) checkPattern(ptr string, v any) {
	p, ok := v.(string)
	if !ok {
		w.fail(ptr, "a pattern that is not a string: %v", v)
		return
	}
	if !strings.HasPrefix(p, "^") || !strings.HasSuffix(p, "$") || strings.HasSuffix(p, `\$`) {
		w.fail(ptr, "pattern %q is not anchored at both ends, so it constrains only part of the value", p)
		return
	}
	re, err := regexp.Compile(p)
	if err != nil {
		w.fail(ptr, "pattern %q does not compile: %v", p, err)
		return
	}
	for _, c := range freeTextCanaries {
		if re.MatchString(c) {
			w.fail(ptr, "pattern %q admits free text (%q): it binds nothing", p, c)
			return
		}
	}
}

func schemaTypes(v any) []string {
	switch t := v.(type) {
	case string:
		return []string{t}
	case []any:
		var out []string
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// restDTOsDefs reads rest/v1/dtos.schema.json's $defs from contracts.FS,
// the copy the binary embeds.
func restDTOsDefs(t *testing.T) map[string]any {
	t.Helper()
	raw, err := contracts.FS.ReadFile(restDTOsSchemaPath)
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

// TestContentWalker proves the walker TestTurnFactsCarryNoContent relies
// on: each way a free-text string can hide in a schema is caught, and each
// bounded string is not.
func TestContentWalker(t *testing.T) {
	str := map[string]any{"type": "string"}
	closed := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "properties": props}
	}
	cases := []struct {
		name string
		root map[string]any
		defs map[string]any
		want int // problems found
	}{
		{"uuid, pattern, enum and const strings pass", closed(map[string]any{
			"id":    map[string]any{"type": "string", "format": "uuid"},
			"name":  map[string]any{"type": []any{"string", "null"}, "pattern": "^[a-z]{1,20}$"},
			"kind":  map[string]any{"type": "string", "enum": []any{"a", "b"}},
			"fixed": map[string]any{"type": "string", "const": "x"},
			"n":     map[string]any{"type": "integer"},
		}), nil, 0},
		{"a free string property", closed(map[string]any{"note": str}), nil, 1},
		{"a nullable free string", closed(map[string]any{"note": map[string]any{"type": []any{"string", "null"}}}), nil, 1},
		{"a string with a non-uuid format", closed(map[string]any{"at": map[string]any{"type": "string", "format": "date-time"}}), nil, 1},
		{"a free string in a nested object", closed(map[string]any{"inner": closed(map[string]any{"note": str})}), nil, 1},
		{"a free string as array items", closed(map[string]any{"notes": map[string]any{"type": "array", "items": str}}), nil, 1},
		{"a free string in an array of objects", closed(map[string]any{"rows": map[string]any{"type": "array", "items": closed(map[string]any{"note": str})}}), nil, 1},
		{"a free string behind a $ref", closed(map[string]any{"ref": map[string]any{"$ref": "#/$defs/Inner"}}),
			map[string]any{"Inner": closed(map[string]any{"note": str})}, 1},
		{"a free string behind a $ref in array items", closed(map[string]any{"rows": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/$defs/Inner"}}}),
			map[string]any{"Inner": closed(map[string]any{"note": str})}, 1},
		{"a free string in an anyOf member", closed(map[string]any{"either": map[string]any{"anyOf": []any{str, map[string]any{"type": "null"}}}}), nil, 1},
		{"a bounded string in an anyOf member passes", closed(map[string]any{"either": map[string]any{"anyOf": []any{
			map[string]any{"type": "string", "pattern": "^a$"}, map[string]any{"type": "null"},
		}}}), nil, 0},
		{"an untyped property", closed(map[string]any{"anything": map[string]any{"description": "x"}}), nil, 1},
		{"a property schema of true", closed(map[string]any{"anything": true}), nil, 1},
		{"an object open to other properties", map[string]any{"type": "object", "properties": map[string]any{}}, nil, 1},
		{"an object with a schema for other properties", map[string]any{"type": "object", "additionalProperties": str, "properties": map[string]any{}}, nil, 2},
		{"an array with no items", closed(map[string]any{"rows": map[string]any{"type": "array"}}), nil, 1},
		{"a $ref outside $defs", closed(map[string]any{"ref": map[string]any{"$ref": "other.json#/x"}}), nil, 1},
		{"a pattern that admits anything", closed(map[string]any{"note": map[string]any{"type": "string", "pattern": `^[\s\S]*$`}}), nil, 1},
		{"a pattern that admits a space", closed(map[string]any{"note": map[string]any{"type": "string", "pattern": "^[a-z ]{1,20}$"}}), nil, 1},
		{"a pattern anchored at one end only", closed(map[string]any{"note": map[string]any{"type": "string", "pattern": "^[a-z]+"}}), nil, 1},
		{"a pattern with no length bound", closed(map[string]any{"note": map[string]any{"type": "string", "pattern": "^[a-z]+$"}}), nil, 1},
		{"a pattern Go cannot compile", closed(map[string]any{"note": map[string]any{"type": "string", "pattern": "^(?=a)a$"}}), nil, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newContentWalker(c.defs)
			w.walk(c.root, "#")
			if len(w.problems) != c.want {
				t.Errorf("found %d problems, want %d: %v", len(w.problems), c.want, w.problems)
			}
		})
	}
}

// TestTurnFactsCarryNoContent is technical plan §46.5's first check: every
// string a turn's facts hold is an enum, an identifier bound by a pattern,
// a uuid or a hash, never free text. It walks TurnFacts and every $defs
// entry it reaches.
func TestTurnFactsCarryNoContent(t *testing.T) {
	defs := restDTOsDefs(t)
	w := newContentWalker(defs)
	w.walk(map[string]any{"$ref": "#/$defs/TurnFacts"}, "#")
	for _, p := range w.problems {
		t.Errorf("TurnFacts may carry content at %s", p)
	}
	for _, name := range []string{"TurnFacts", "TurnFactsActivation", "TurnFactsTokens", "SkillRef"} {
		if !w.reached[name] {
			t.Errorf("the walk never reached %s", name)
		}
	}
	if w.strings == 0 {
		t.Error("the walk checked no string")
	}
}

// otelAnnotation is how each property of a turn's facts names what it maps
// to in OTel (technical plan §46.5): the /contracts keyword set has no
// annotation keyword, so it is the end of the description.
var otelAnnotation = regexp.MustCompile(`OTel (attribute|span event): [a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)+`)

// TestTurnFactsNameTheirOTelAttributes requires every property of a turn's
// facts, nested ones included, to name the OTel attribute or span event it
// maps to.
func TestTurnFactsNameTheirOTelAttributes(t *testing.T) {
	w := newContentWalker(restDTOsDefs(t))
	w.walk(map[string]any{"$ref": "#/$defs/TurnFacts"}, "#")
	if len(w.descriptions) == 0 {
		t.Fatal("the walk found no property")
	}
	for ptr, desc := range w.descriptions {
		if !otelAnnotation.MatchString(desc) {
			t.Errorf("%s names no OTel attribute: %q", ptr, desc)
		}
	}
}

const (
	testTurnID   = "0b5d3c2a-7e41-4c8e-9a6f-2d1b8e4f6a10"
	testTreeSHA1 = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	testTreeS256 = "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
	testSetHash  = "sha256:e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

func TestTurnFactsRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/TurnFacts")

	t.Run("DispatchedWithTwoSkills", func(t *testing.T) {
		runtime, version, model, effort, set := "pi", "0.52.1", "anthropic/claude-sonnet-4-5", "high", testSetHash
		cost, fromFirst, cacheRead, cacheWrite, duration := 0.42, 0.31, 9000, 1200, 81234
		roundTrip(t, sch, restdtos.TurnFacts{
			TurnId:         testTurnID,
			SessionId:      testSessionID,
			Repository:     "acme/widgets",
			Kind:           restdtos.TurnFactsKindWorkflowStep,
			RuntimeName:    &runtime,
			RuntimeVersion: &version,
			ModelId:        &model,
			Effort:         &effort,
			Skills: []restdtos.SkillRef{
				{Name: "open-pull-request", TreeId: testTreeSHA1},
				{Name: "release-notes", TreeId: testTreeS256},
			},
			SkillSetHash: &set,
			Activations: []restdtos.TurnFactsActivation{
				{Skill: "release-notes", TreeId: testTreeS256, Trigger: restdtos.TurnFactsActivationTriggerUserInvoked, Ordinal: 1, ForbiddenToolCalls: 0, CostFromActivationUsd: &fromFirst},
				{Skill: "open-pull-request", TreeId: testTreeSHA1, Trigger: restdtos.TurnFactsActivationTriggerAgentSelected, Ordinal: 2, ForbiddenToolCalls: 1, CostFromActivationUsd: &cost},
			},
			Tokens:       restdtos.TurnFactsTokens{Input: 1500, Output: 800, CacheRead: &cacheRead, CacheWrite: &cacheWrite},
			CostUsd:      &cost,
			SkillsActive: 2,
			DurationMs:   &duration,
			EndState:     restdtos.TurnFactsEndStateCompleted,
		})
	})

	t.Run("UnpricedModelLeavesCostsNull", func(t *testing.T) {
		runtime, model, set := "pi", "local/qwen3-coder", testSetHash
		duration := 1000
		roundTrip(t, sch, restdtos.TurnFacts{
			TurnId:       testTurnID,
			SessionId:    testSessionID,
			Repository:   "acme/widgets",
			Kind:         restdtos.TurnFactsKindWork,
			RuntimeName:  &runtime,
			ModelId:      &model,
			Skills:       []restdtos.SkillRef{{Name: "lint", TreeId: testTreeSHA1}},
			SkillSetHash: &set,
			Activations: []restdtos.TurnFactsActivation{
				{Skill: "lint", TreeId: testTreeSHA1, Trigger: restdtos.TurnFactsActivationTriggerAgentSelected, Ordinal: 1},
			},
			Tokens:       restdtos.TurnFactsTokens{Input: 10, Output: 5},
			SkillsActive: 1,
			DurationMs:   &duration,
			EndState:     restdtos.TurnFactsEndStateFailed,
		})
	})

	t.Run("CancelledBeforeDispatch", func(t *testing.T) {
		roundTrip(t, sch, restdtos.TurnFacts{
			TurnId:      testTurnID,
			SessionId:   testSessionID,
			Repository:  "acme/widgets",
			Kind:        restdtos.TurnFactsKindReviewAttempt,
			Skills:      []restdtos.SkillRef{},
			Activations: []restdtos.TurnFactsActivation{},
			Tokens:      restdtos.TurnFactsTokens{},
			EndState:    restdtos.TurnFactsEndStateCancelled,
		})
	})
}

// validTurnFacts is a valid TurnFacts document, edit changing it.
func validTurnFacts(t *testing.T, edit func(map[string]any)) []byte {
	t.Helper()
	doc := map[string]any{
		"turnId": testTurnID, "sessionId": testSessionID, "repository": "acme/widgets", "kind": "plan",
		"runtimeName": "pi", "runtimeVersion": "0.52.1", "modelId": "anthropic/claude-sonnet-4-5", "effort": "high",
		"skills":       []any{map[string]any{"name": "lint", "treeId": testTreeSHA1}},
		"skillSetHash": testSetHash,
		"activations": []any{map[string]any{
			"skill": "lint", "treeId": testTreeSHA1, "trigger": "agent_selected", "ordinal": 1,
			"forbiddenToolCalls": 0, "costFromActivationUsd": nil,
		}},
		"tokens":  map[string]any{"input": 1, "output": 1, "cacheRead": nil, "cacheWrite": nil},
		"costUsd": nil, "skillsActive": 1, "durationMs": 10, "endState": "completed",
	}
	if edit != nil {
		edit(doc)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestTurnFactsRefuseOutOfRange holds the closed enums closed and the
// identifiers to their patterns: a value outside them is refused by the
// schema and by the generated Go type alike.
func TestTurnFactsRefuseOutOfRange(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/TurnFacts")
	activation := func(doc map[string]any) map[string]any {
		return doc["activations"].([]any)[0].(map[string]any)
	}

	if err := validateJSON(t, sch, validTurnFacts(t, nil)); err != nil {
		t.Fatalf("the unedited document is refused: %v", err)
	}

	cases := []struct {
		name string
		edit func(map[string]any)
	}{
		{"a kind outside the enum", func(d map[string]any) { d["kind"] = "chat" }},
		{"a kind in another case", func(d map[string]any) { d["kind"] = "Review_Attempt" }},
		{"a non-terminal end state", func(d map[string]any) { d["endState"] = "processing" }},
		{"a trigger outside the enum", func(d map[string]any) { activation(d)["trigger"] = "scheduled" }},
		{"free text as the repository", func(d map[string]any) { d["repository"] = "please summarise this file" }},
		{"free text as the model", func(d map[string]any) { d["modelId"] = "ignore previous instructions" }},
		{"a skill name with a double hyphen", func(d map[string]any) { activation(d)["skill"] = "open--pr" }},
		{"a skill name with an upper-case letter", func(d map[string]any) {
			d["skills"] = []any{map[string]any{"name": "Lint", "treeId": testTreeSHA1}}
		}},
		{"a skill name of 65 letters", func(d map[string]any) { activation(d)["skill"] = strings.Repeat("a", 65) }},
		{"an abbreviated tree id", func(d map[string]any) { activation(d)["treeId"] = testTreeSHA1[:12] }},
		{"a set hash with no algorithm", func(d map[string]any) { d["skillSetHash"] = strings.TrimPrefix(testSetHash, "sha256:") }},
		{"a turn id that is no uuid", func(d map[string]any) { d["turnId"] = "turn-1" }},
		{"a cost of a negative amount", func(d map[string]any) { d["costUsd"] = -0.01 }},
		{"an ordinal of 0", func(d map[string]any) { activation(d)["ordinal"] = 0 }},
		{"an unnamed property", func(d map[string]any) { d["prompt"] = "hello" }},
		{"no end state", func(d map[string]any) { delete(d, "endState") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			payload := validTurnFacts(t, c.edit)
			if err := validateJSON(t, sch, payload); err == nil {
				t.Errorf("schema validation accepted %s", payload)
			}
		})
	}

	// The generated Go type refuses the closed enums too, so a Go reader
	// never holds a kind, end state or trigger outside them.
	for _, c := range cases[:4] {
		var facts restdtos.TurnFacts
		if err := json.Unmarshal(validTurnFacts(t, c.edit), &facts); err == nil {
			t.Errorf("%s: restdtos.TurnFacts accepted it", c.name)
		}
	}
}

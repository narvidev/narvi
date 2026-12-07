package contractstest

import (
	"encoding/json"
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"sort"
	"strings"
	"testing"
	"unicode"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
)

// walkerKeywords are the schema keywords contentWalker understands. It
// refuses every other one (technical plan §46.5): a keyword it does not read
// can admit a string it never checked, as patternProperties, prefixItems,
// allOf, if or an embedded $id or $defs would.
var walkerKeywords = map[string]bool{
	"type": true, "properties": true, "required": true, "additionalProperties": true, "items": true,
	"enum": true, "const": true, "pattern": true, "format": true, "description": true, "$ref": true,
	"anyOf": true, "oneOf": true, "minimum": true, "maximum": true, "minItems": true, "maxItems": true,
	"title": true, "$comment": true,
}

// walkerRef is the only $ref the walker resolves: a $defs entry of the same
// file, named in characters a JSON pointer and a URI fragment both read as
// written. A validator decodes percent-encoding and ~0/~1 escapes, so any
// other spelling could resolve to a different entry than a literal lookup.
var walkerRef = regexp.MustCompile(`^#/\$defs/[A-Za-z0-9_]+$`)

var jsonTypes = map[string]bool{
	"string": true, "number": true, "integer": true, "boolean": true, "null": true, "object": true, "array": true,
}

// contentWalker walks one schema node and everything it reaches, local
// $refs included, and records every place a string could carry content
// (technical plan §46.5): a keyword it does not understand, a $ref it cannot
// resolve as written, a string with no enum, const or identifier pattern, a
// node with no type at all, an object that admits properties it does not
// name, and an array with no item schema. It also records every property's
// description, so the OTel annotation of each can be checked.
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

	for _, kw := range sortedKeys(obj) {
		if !walkerKeywords[kw] {
			w.fail(ptr, "keyword %q is not one the walker understands, so what it admits is unchecked", kw)
		}
	}

	if raw, hasRef := obj["$ref"]; hasRef {
		ref, _ := raw.(string)
		name := strings.TrimPrefix(ref, "#/$defs/")
		target, found := w.defs[name]
		switch {
		case !walkerRef.MatchString(ref):
			w.fail(ptr, "$ref %v is not #/$defs/<letters, digits, _>, so a validator may resolve it elsewhere", raw)
		case !found:
			w.fail(ptr, "$ref %q names no $defs entry of this file", ref)
		case !w.reached[name]:
			w.reached[name] = true
			w.walk(target, "#/$defs/"+name)
		}
	}

	types, typeProblem := schemaTypes(obj["type"])
	if typeProblem != "" {
		w.fail(ptr, "%s", typeProblem)
	}
	_, hasEnum := obj["enum"]
	_, hasConst := obj["const"]
	// A node whose only constraints are its union's members is checked
	// through them, below.
	_, hasAnyOf := obj["anyOf"]
	_, hasOneOf := obj["oneOf"]
	if _, hasType := obj["type"]; !hasType && obj["$ref"] == nil && !hasEnum && !hasConst && !hasAnyOf && !hasOneOf {
		w.fail(ptr, "no type: it admits any string")
	}

	if slices.Contains(types, "string") {
		w.strings++
		pattern, hasPattern := obj["pattern"]
		switch {
		case hasEnum || hasConst:
		case !hasPattern && obj["format"] == "uuid":
			w.fail(ptr, "a uuid with no pattern: a validator need not assert a format, so it admits free text")
		case !hasPattern:
			w.fail(ptr, "a string with no enum, const or pattern: free text")
		default:
			w.checkPattern(ptr, pattern)
		}
	}

	if slices.Contains(types, "object") {
		if ap, ok := obj["additionalProperties"].(bool); !ok || ap {
			w.fail(ptr, "an object whose additionalProperties is not false admits strings it does not name")
		}
		props, ok := obj["properties"].(map[string]any)
		if _, has := obj["properties"]; has && !ok {
			w.fail(ptr, "properties is not an object")
		}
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
		raw, has := obj[kw]
		if !has {
			continue
		}
		members, ok := raw.([]any)
		if !ok {
			w.fail(ptr, "%s is not an array", kw)
		}
		for i, m := range members {
			w.walk(m, fmt.Sprintf("%s/%s/%d", ptr, kw, i))
		}
	}
}

// checkPattern records a pattern that does not bind an identifier.
func (w *contentWalker) checkPattern(ptr string, v any) {
	p, ok := v.(string)
	if !ok {
		w.fail(ptr, "a pattern that is not a string: %v", v)
		return
	}
	if problem := identifierPatternProblem(p); problem != "" {
		w.fail(ptr, "pattern %q %s: it does not bind an identifier", p, problem)
	}
}

// maxIdentifierLen bounds the longest string an identifier's pattern may
// admit (technical plan §46.5).
const maxIdentifierLen = 256

// identifierPatternProblem judges a pattern from its parsed syntax, never by
// trying strings against it (technical plan §46.5), and says why it does not
// bind an identifier, or "" when it does. It binds one when it is anchored
// at both ends at its top level; admits no any-char, no star, no plus and no
// repeat without a maximum; admits, through each literal and each class,
// only the identifier alphabet A-Z a-z 0-9 . _ : / @ + -; and matches at
// most maxIdentifierLen characters.
//
// The parse is Go's, and a JSON Schema pattern is ECMA-262. Go-only syntax
// that ECMA-262 reads otherwise is refused after the parse rather than
// judged: \A and \z (anchors in Go, the letters A and z in ECMA-262), hence
// a parsed anchor must be written as a leading ^ and a trailing $, and
// \Q...\E (a quoted literal in Go, the letters Q and E around live syntax in
// ECMA-262).
func identifierPatternProblem(p string) string {
	re, err := syntax.Parse(p, syntax.Perl)
	if err != nil {
		return fmt.Sprintf("does not parse (%v)", err)
	}
	re = re.Simplify()
	if re.Op != syntax.OpConcat || len(re.Sub) < 2 ||
		re.Sub[0].Op != syntax.OpBeginText || re.Sub[len(re.Sub)-1].Op != syntax.OpEndText {
		return "is not anchored at both ends at its top level"
	}
	if !strings.HasPrefix(p, "^") || !strings.HasSuffix(p, "$") {
		return `is anchored other than by a leading ^ and a trailing $ (ECMA-262 reads \A and \z as letters)`
	}
	if strings.Contains(p, `\Q`) {
		return `uses \Q, which ECMA-262 reads as the letter Q`
	}
	total := 0
	for _, sub := range re.Sub[1 : len(re.Sub)-1] {
		n, problem := judgePattern(sub)
		if problem != "" {
			return problem
		}
		total += n
	}
	if total > maxIdentifierLen {
		return fmt.Sprintf("matches up to %d characters, more than %d", total, maxIdentifierLen)
	}
	return ""
}

// judgePattern returns the longest string re matches, or why re admits
// more than an identifier.
func judgePattern(re *syntax.Regexp) (int, string) {
	switch re.Op {
	case syntax.OpEmptyMatch, syntax.OpNoMatch:
		return 0, ""
	case syntax.OpLiteral:
		for _, r := range re.Rune {
			for _, f := range foldOrbit(r, re.Flags&syntax.FoldCase != 0) {
				if !identifierRune(f) {
					return 0, fmt.Sprintf("admits %q (%U)", f, f)
				}
			}
		}
		return len(re.Rune), ""
	case syntax.OpCharClass:
		for i := 0; i+1 < len(re.Rune); i += 2 {
			for r := re.Rune[i]; r <= re.Rune[i+1]; r++ {
				if !identifierRune(r) {
					return 0, fmt.Sprintf("admits %q (%U)", r, r)
				}
			}
		}
		return 1, ""
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return 0, "admits any character"
	case syntax.OpStar, syntax.OpPlus:
		return 0, "repeats without a maximum"
	case syntax.OpRepeat:
		if re.Max < 0 {
			return 0, "repeats without a maximum"
		}
		n, problem := judgePattern(re.Sub[0])
		return n * re.Max, problem
	case syntax.OpCapture, syntax.OpQuest:
		return judgePattern(re.Sub[0])
	case syntax.OpConcat:
		total := 0
		for _, sub := range re.Sub {
			n, problem := judgePattern(sub)
			if problem != "" {
				return 0, problem
			}
			total += n
		}
		return total, ""
	case syntax.OpAlternate:
		longest := 0
		for _, sub := range re.Sub {
			n, problem := judgePattern(sub)
			if problem != "" {
				return 0, problem
			}
			longest = max(longest, n)
		}
		return longest, ""
	default:
		// Line and word assertions, and text anchors anywhere but the two
		// ends: each reads differently in ECMA-262 or depends on a flag.
		return 0, fmt.Sprintf("holds the assertion %v inside it", re.Op)
	}
}

// foldOrbit is r and, when the literal folds case, every rune Unicode folds
// it to: (?i)k also matches the Kelvin sign.
func foldOrbit(r rune, fold bool) []rune {
	out := []rune{r}
	if !fold {
		return out
	}
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		out = append(out, f)
	}
	return out
}

// identifierRune reports whether r is in the identifier alphabet of
// technical plan §46.5: letters, digits and ._:/@+-.
func identifierRune(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("._:/@+-", r)
}

// schemaTypes reads a node's type keyword: nil and no problem when there is
// none, and a problem when it is neither a JSON type name nor a list of
// them.
func schemaTypes(v any) ([]string, string) {
	switch t := v.(type) {
	case nil:
		return nil, ""
	case string:
		if !jsonTypes[t] {
			return nil, fmt.Sprintf("type %q is not a JSON type", t)
		}
		return []string{t}, ""
	case []any:
		var out []string
		for _, e := range t {
			s, ok := e.(string)
			if !ok || !jsonTypes[s] {
				return nil, fmt.Sprintf("type %v is not a list of JSON types", t)
			}
			out = append(out, s)
		}
		if len(out) == 0 {
			return nil, "type is an empty list"
		}
		return out, ""
	default:
		return nil, fmt.Sprintf("type %v is not a JSON type", t)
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

// uuidPattern is the pattern every uuid of a turn's facts carries.
const uuidPattern = "^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"

// TestContentWalker proves the walker TestTurnFactsCarryNoContent relies
// on: each way a free-text string can hide in a schema is caught, and each
// bounded string is not.
func TestContentWalker(t *testing.T) {
	str := map[string]any{"type": "string"}
	bounded := map[string]any{"type": "string", "pattern": "^[a-z]{1,8}$"}
	closed := func(props map[string]any) map[string]any {
		return map[string]any{"type": "object", "additionalProperties": false, "properties": props}
	}
	pattern := func(p string) map[string]any {
		return closed(map[string]any{"note": map[string]any{"type": "string", "pattern": p}})
	}
	cases := []struct {
		name string
		root map[string]any
		defs map[string]any
		want int // problems found
	}{
		{"uuid, pattern, enum and const strings pass", closed(map[string]any{
			"id":    map[string]any{"type": "string", "format": "uuid", "pattern": uuidPattern},
			"name":  map[string]any{"type": []any{"string", "null"}, "pattern": "^[a-z]{1,20}$"},
			"kind":  map[string]any{"type": "string", "enum": []any{"a", "b"}},
			"fixed": map[string]any{"type": "string", "const": "x"},
			"n":     map[string]any{"type": "integer", "minimum": 0},
			"ok":    map[string]any{"type": "boolean", "title": "t", "$comment": "c", "description": "d"},
			"rows":  map[string]any{"type": "array", "minItems": 0, "maxItems": 3, "items": bounded},
		}), nil, 0},
		{"the patterns a turn's facts use pass", closed(map[string]any{
			"uuid":       map[string]any{"type": "string", "pattern": uuidPattern},
			"repository": map[string]any{"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9._-]{1,100}$"},
			"runtime":    map[string]any{"type": "string", "pattern": "^[a-z0-9](-?[a-z0-9]){0,31}$"},
			"version":    map[string]any{"type": "string", "pattern": "^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$"},
			"model":      map[string]any{"type": "string", "pattern": "^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,255}$"},
			"effort":     map[string]any{"type": "string", "pattern": "^[a-z0-9][a-z0-9_-]{0,31}$"},
			"setHash":    map[string]any{"type": "string", "pattern": "^sha256:[0-9a-f]{64}$"},
			"skill":      map[string]any{"type": "string", "pattern": "^[a-z0-9](-?[a-z0-9]){0,63}$"},
			"treeId":     map[string]any{"type": "string", "pattern": "^[0-9a-f]{40}([0-9a-f]{24})?$"},
		}), nil, 0},
		{"a free string property", closed(map[string]any{"note": str}), nil, 1},
		{"a nullable free string", closed(map[string]any{"note": map[string]any{"type": []any{"string", "null"}}}), nil, 1},
		{"a string with a non-uuid format", closed(map[string]any{"at": map[string]any{"type": "string", "format": "date-time"}}), nil, 1},
		{"a uuid with no pattern", closed(map[string]any{"id": map[string]any{"type": "string", "format": "uuid"}}), nil, 1},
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
		{"a type that is no JSON type", closed(map[string]any{"note": map[string]any{"type": "text"}}), nil, 1},
		{"an object open to other properties", map[string]any{"type": "object", "properties": map[string]any{}}, nil, 1},
		{"an object with a schema for other properties", map[string]any{"type": "object", "additionalProperties": str, "properties": map[string]any{}}, nil, 2},
		{"an array with no items", closed(map[string]any{"rows": map[string]any{"type": "array"}}), nil, 1},

		// Keywords the walker does not understand.
		{"patternProperties", map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{},
			"patternProperties": map[string]any{"^x": str}}, nil, 1},
		{"prefixItems", closed(map[string]any{"rows": map[string]any{"type": "array", "prefixItems": []any{str}, "items": false}}), nil, 1},
		{"an embedded $id", closed(map[string]any{"note": map[string]any{"$id": "https://example.com/note", "type": "string", "pattern": "^a$"}}), nil, 1},
		{"$defs inside a property", closed(map[string]any{"note": map[string]any{"$defs": map[string]any{"X": str}, "type": "string", "pattern": "^a$"}}), nil, 1},
		{"allOf", closed(map[string]any{"note": map[string]any{"allOf": []any{bounded}, "type": "string", "pattern": "^a$"}}), nil, 1},
		{"if", closed(map[string]any{"note": map[string]any{"if": bounded, "type": "string", "pattern": "^a$"}}), nil, 1},

		// $refs a validator resolves otherwise than as written.
		{"a $ref outside $defs", closed(map[string]any{"ref": map[string]any{"$ref": "other.json#/x"}}), nil, 1},
		{"a $ref to a missing entry", closed(map[string]any{"ref": map[string]any{"$ref": "#/$defs/Missing"}}), nil, 1},
		{"a percent-encoded $ref to a free string, beside a bounded decoy", closed(map[string]any{"note": map[string]any{"$ref": "#/$defs/NoteI%64"}}),
			map[string]any{"NoteId": str, "NoteI%64": bounded}, 1},
		{"a ~1 $ref", closed(map[string]any{"note": map[string]any{"$ref": "#/$defs/Note~1Id"}}),
			map[string]any{"Note/Id": str, "Note~1Id": bounded}, 1},
		{"a $ref that is not a string", closed(map[string]any{"note": map[string]any{"$ref": 1, "type": "string", "pattern": "^a$"}}), nil, 1},

		// Patterns, judged from their syntax.
		{"a pattern admitting a space and a comma", pattern(`^[A-Z][A-Za-z0-9 ,.]{0,200}$`), nil, 1},
		{"a pattern admitting anything after its first character", pattern(`^[0-9][\s\S]*$`), nil, 1},
		{"a pattern of non-space characters", pattern(`^\S{1,1000}$`), nil, 1},
		{"a pattern longer than 256", pattern(`^[A-Za-z0-9]{1,300}$`), nil, 1},
		{"a pattern anchored at its start only", pattern(`^[a-z]{1,8}`), nil, 1},
		{"a pattern anchored at its end only", pattern(`[a-z]{1,8}$`), nil, 1},
		{"a pattern with no length bound", pattern(`^[a-z]+$`), nil, 1},
		{"a pattern admitting any character", pattern(`^.{1,8}$`), nil, 1},
		{"a pattern anchored in its alternatives only", pattern(`^a|b$`), nil, 1},
		{"a pattern anchored with \\z", pattern(`^[a-z]{1,8}\z`), nil, 1},
		{"a pattern quoting with \\Q", pattern(`^\Q..\E$`), nil, 1},
		{"a case-folding pattern admitting the Kelvin sign", pattern(`^(?i)k{1,8}$`), nil, 1},
		{"a pattern with a word boundary inside", pattern(`^[a-z]{1,8}\b[a-z]{1,8}$`), nil, 1},
		{"a pattern Go cannot parse", pattern(`^(?=a)a$`), nil, 1},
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
// a uuid carrying such a pattern or a hash, never free text. It walks
// TurnFacts and every $defs entry it reaches.
func TestTurnFactsCarryNoContent(t *testing.T) {
	defs := restDTOsDefs(t)
	w := newContentWalker(defs)
	w.walk(map[string]any{"$ref": "#/$defs/TurnFacts"}, "#")
	for _, p := range w.problems {
		t.Errorf("TurnFacts may carry content at %s", p)
	}
	for _, name := range []string{"TurnFacts", "TurnFactsActivation", "SkillRef"} {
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
		cost, fromFirst, cached, duration := 0.42, 0.31, 9000, 81234
		roundTrip(t, sch, restdtos.TurnFacts{
			TurnId:         testTurnID,
			SessionId:      testSessionID,
			Repository:     "acme/widgets",
			Purpose:        restdtos.TurnFactsPurposeWorkflowStep,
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
			Tokens:       &restdtos.TurnFactsTokens{Input: 1500, Output: 800, Cached: &cached},
			CostUsd:      &cost,
			SkillsActive: 2,
			DurationMs:   &duration,
			EndState:     restdtos.TurnFactsEndStateCompleted,
		})
	})

	t.Run("ReminderTakesThePurposeItReminds", func(t *testing.T) {
		runtime, version, model, set := "pi", "0.52.1", "unlisted", testSetHash
		cost, duration := 0.01, 900
		roundTrip(t, sch, restdtos.TurnFacts{
			TurnId:         testTurnID,
			SessionId:      testSessionID,
			Repository:     "acme/widgets",
			Purpose:        restdtos.TurnFactsPurposeWorkflowStep,
			Reminder:       true,
			RuntimeName:    &runtime,
			RuntimeVersion: &version,
			ModelId:        &model,
			Skills:         []restdtos.SkillRef{},
			SkillSetHash:   &set,
			Activations:    []restdtos.TurnFactsActivation{},
			Tokens:         &restdtos.TurnFactsTokens{Input: 40, Output: 12, Cached: nil},
			CostUsd:        &cost,
			DurationMs:     &duration,
			EndState:       restdtos.TurnFactsEndStateCompleted,
		})
	})

	t.Run("UnpricedStepsLeaveCostsNull", func(t *testing.T) {
		// Steps were recorded, none with a price: the tokens stand and
		// both costs are null, never 0 (§46.4).
		runtime, model, set := "pi", "local/qwen3-coder", testSetHash
		duration := 1000
		roundTrip(t, sch, restdtos.TurnFacts{
			TurnId:       testTurnID,
			SessionId:    testSessionID,
			Repository:   "acme/widgets",
			Purpose:      restdtos.TurnFactsPurposeWork,
			RuntimeName:  &runtime,
			ModelId:      &model,
			Skills:       []restdtos.SkillRef{{Name: "lint", TreeId: testTreeSHA1}},
			SkillSetHash: &set,
			Activations: []restdtos.TurnFactsActivation{
				{Skill: "lint", TreeId: testTreeSHA1, Trigger: restdtos.TurnFactsActivationTriggerAgentSelected, Ordinal: 1},
			},
			Tokens:       &restdtos.TurnFactsTokens{Input: 10, Output: 5},
			SkillsActive: 1,
			DurationMs:   &duration,
			EndState:     restdtos.TurnFactsEndStateFailed,
		})
	})

	t.Run("CancelledBeforeDispatch", func(t *testing.T) {
		// No step was recorded: the tokens and the cost are both null,
		// never zeros (§46.4).
		roundTrip(t, sch, restdtos.TurnFacts{
			TurnId:      testTurnID,
			SessionId:   testSessionID,
			Repository:  "acme/widgets",
			Purpose:     restdtos.TurnFactsPurposeReviewAttempt,
			Skills:      []restdtos.SkillRef{},
			Activations: []restdtos.TurnFactsActivation{},
			Tokens:      nil,
			CostUsd:     nil,
			EndState:    restdtos.TurnFactsEndStateCancelled,
		})
	})
}

// validTurnFacts is a valid TurnFacts document, edit changing it.
func validTurnFacts(t *testing.T, edit func(map[string]any)) []byte {
	t.Helper()
	doc := map[string]any{
		"turnId": testTurnID, "sessionId": testSessionID, "repository": "acme/widgets", "purpose": "plan", "reminder": false,
		"runtimeName": "pi", "runtimeVersion": "0.52.1", "modelId": "anthropic/claude-sonnet-4-5", "effort": "high",
		"skills":       []any{map[string]any{"name": "lint", "treeId": testTreeSHA1}},
		"skillSetHash": testSetHash,
		"activations": []any{map[string]any{
			"skill": "lint", "treeId": testTreeSHA1, "trigger": "agent_selected", "ordinal": 1,
			"forbiddenToolCalls": 0, "costFromActivationUsd": nil,
		}},
		"tokens":  map[string]any{"input": 1, "output": 1, "cached": 0},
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
// schema, and a value outside a closed enum by the generated Go type too.
func TestTurnFactsRefuseOutOfRange(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/TurnFacts")
	activation := func(doc map[string]any) map[string]any {
		return doc["activations"].([]any)[0].(map[string]any)
	}
	skill := func(doc map[string]any) map[string]any {
		return doc["skills"].([]any)[0].(map[string]any)
	}
	tokens := func(doc map[string]any) map[string]any {
		return doc["tokens"].(map[string]any)
	}

	if err := validateJSON(t, sch, validTurnFacts(t, nil)); err != nil {
		t.Fatalf("the unedited document is refused: %v", err)
	}

	type outOfRange struct {
		name string
		edit func(map[string]any)
		// enum is set for a value outside a closed enum, which the
		// generated Go type refuses as well.
		enum bool
	}
	cases := []outOfRange{
		{"a purpose outside the enum", func(d map[string]any) { d["purpose"] = "chat" }, true},
		{"reminder as a purpose", func(d map[string]any) { d["purpose"] = "reminder" }, true},
		{"a purpose in another case", func(d map[string]any) { d["purpose"] = "Review_Attempt" }, true},
		{"a non-terminal end state", func(d map[string]any) { d["endState"] = "processing" }, true},
		{"a trigger outside the enum", func(d map[string]any) { activation(d)["trigger"] = "scheduled" }, true},
		{"kind in place of purpose", func(d map[string]any) { d["kind"] = d["purpose"]; delete(d, "purpose") }, false},
		{"no reminder", func(d map[string]any) { delete(d, "reminder") }, false},
		{"a reminder that is no boolean", func(d map[string]any) { d["reminder"] = "yes" }, false},
		{"free text as the repository", func(d map[string]any) { d["repository"] = "please summarise this file" }, false},
		{"free text as the model", func(d map[string]any) { d["modelId"] = "ignore previous instructions" }, false},
		{"a set hash with no algorithm", func(d map[string]any) { d["skillSetHash"] = strings.TrimPrefix(testSetHash, "sha256:") }, false},
		{"a turn id that is no uuid", func(d map[string]any) { d["turnId"] = "turn-1" }, false},
		{"a turn id in upper case", func(d map[string]any) { d["turnId"] = strings.ToUpper(testTurnID) }, false},
		{"a session id that is no uuid", func(d map[string]any) { d["sessionId"] = "session one" }, false},
		{"a cost of a negative amount", func(d map[string]any) { d["costUsd"] = -0.01 }, false},
		{"a cost from activation of a negative amount", func(d map[string]any) { activation(d)["costFromActivationUsd"] = -0.01 }, false},
		{"an ordinal of 0", func(d map[string]any) { activation(d)["ordinal"] = 0 }, false},
		{"a cache-write count", func(d map[string]any) { tokens(d)["cacheWrite"] = 1 }, false},
		{"tokens with no cached count", func(d map[string]any) { delete(tokens(d), "cached") }, false},
		{"tokens as a number", func(d map[string]any) { d["tokens"] = 12 }, false},
		{"an unnamed property", func(d map[string]any) { d["prompt"] = "hello" }, false},
		{"no end state", func(d map[string]any) { delete(d, "endState") }, false},
	}

	// A skill's name and tree id are refused out of range wherever a
	// SkillRef's patterns apply: in the delivered set and in an
	// activation.
	for _, bad := range []struct{ field, label, value string }{
		{"name", "a double hyphen", "open--pr"},
		{"name", "a leading hyphen", "-lint"},
		{"name", "an upper-case letter", "Lint"},
		{"name", "65 letters", strings.Repeat("a", 65)},
		{"name", "a space", "open pr"},
		{"treeId", "an abbreviated id", testTreeSHA1[:12]},
		{"treeId", "upper-case hex", strings.ToUpper(testTreeSHA1)},
		{"treeId", "41 digits", testTreeSHA1 + "0"},
	} {
		cases = append(cases, outOfRange{
			name: "a delivered skill's " + bad.field + " with " + bad.label,
			edit: func(d map[string]any) { skill(d)[bad.field] = bad.value },
		})
		field := bad.field
		if field == "name" {
			field = "skill"
		}
		cases = append(cases, outOfRange{
			name: "an activation's " + field + " with " + bad.label,
			edit: func(d map[string]any) { activation(d)[field] = bad.value },
		})
	}

	// Every integer of a turn's facts that the schema bounds at 0 refuses
	// -1, the fields found from the schema itself so a new one joins.
	bounded := nonNegativeIntegers(t, restDTOsDefs(t), validTurnFacts(t, nil))
	for _, want := range []string{"skillsActive", "durationMs", "tokens.input", "tokens.output", "tokens.cached", "activations.0.forbiddenToolCalls"} {
		if !slices.Contains(bounded, want) {
			t.Errorf("no integer bounded at 0 found at %s; found %v", want, bounded)
		}
	}
	for _, path := range bounded {
		cases = append(cases, outOfRange{name: "a negative " + path, edit: func(d map[string]any) { setPath(d, path, -1) }})
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			payload := validTurnFacts(t, c.edit)
			if err := validateJSON(t, sch, payload); err == nil {
				t.Errorf("schema validation accepted %s", payload)
			}
			if c.enum {
				var facts restdtos.TurnFacts
				if err := json.Unmarshal(payload, &facts); err == nil {
					t.Errorf("restdtos.TurnFacts accepted %s", payload)
				}
			}
		})
	}
}

// nonNegativeIntegers lists, as dotted paths into doc, every property of
// TurnFacts typed integer with minimum 0 that doc holds, following $refs,
// nested objects and the first element of each array.
func nonNegativeIntegers(t *testing.T, defs map[string]any, doc []byte) []string {
	t.Helper()
	var value any
	if err := json.Unmarshal(doc, &value); err != nil {
		t.Fatal(err)
	}
	var out []string
	var visit func(schema, value any, path string)
	visit = func(schema, value any, path string) {
		s, _ := schema.(map[string]any)
		if ref, ok := s["$ref"].(string); ok {
			visit(defs[strings.TrimPrefix(ref, "#/$defs/")], value, path)
			return
		}
		types, _ := schemaTypes(s["type"])
		if slices.Contains(types, "integer") && s["minimum"] == float64(0) {
			out = append(out, path)
		}
		switch v := value.(type) {
		case map[string]any:
			props, _ := s["properties"].(map[string]any)
			for _, name := range sortedKeys(props) {
				if inner, ok := v[name]; ok {
					visit(props[name], inner, strings.TrimPrefix(path+"."+name, "."))
				}
			}
		case []any:
			if len(v) > 0 {
				visit(s["items"], v[0], path+".0")
			}
		}
	}
	visit(map[string]any{"$ref": "#/$defs/TurnFacts"}, value, "")
	sort.Strings(out)
	return out
}

// setPath sets the value at a dotted path nonNegativeIntegers returned.
func setPath(doc map[string]any, path string, v any) {
	parts := strings.Split(path, ".")
	var cur any = doc
	for _, p := range parts[:len(parts)-1] {
		switch c := cur.(type) {
		case map[string]any:
			cur = c[p]
		case []any:
			cur = c[0]
		}
	}
	cur.(map[string]any)[parts[len(parts)-1]] = v
}

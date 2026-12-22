package compat

import (
	"encoding/json"
	"math/rand/v2"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestPatternRefusal: "" exactly when the new pattern accepts every string
// the old one does, and otherwise the string it refuses, or why the two
// cannot be compared.
func TestPatternRefusal(t *testing.T) {
	t.Parallel()
	const id = `^[a-z0-9][a-z0-9._:-]{0,127}$`
	tests := []struct {
		name, base, head string
		want             string // "" for a proof, otherwise a part of the refusal
	}{
		{name: "the same pattern", base: id, head: id},
		{name: "one more character in a class", base: id, head: `^[a-z0-9][a-z0-9._:/-]{0,127}$`},
		{name: "capitals and slashes", base: id, head: `^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`},
		{name: "the bound dropped", base: id, head: `^[a-z0-9][a-z0-9._:-]*$`},
		{name: "the same set written otherwise", base: `^(a|b)c?$`, head: `^(?:ac|bc|a|b)$`},
		{name: "an anchor dropped", base: `^a$`, head: `a`},
		{name: "a search for less", base: `ab`, head: `b`},
		{name: "anything", base: `^\d+$`, head: `^`},
		{name: "an escaped dot", base: `^a\.b$`, head: `^a[.-]b$`},
		{name: "a pattern no string matches", base: `a^`, head: `^b$`},
		{name: "strings the old one never reaches cost nothing", base: `^a$`, head: `^([ab]*a[ab]{14}|a)$`},

		{name: "the bound lowered", base: id, head: `^[a-z0-9][a-z0-9._:-]{0,126}$`, want: `it refuses "0` + strings.Repeat("-", 127) + `"`},
		{name: "one character less in a class", base: id, head: `^[a-z0-9][a-z0-9._-]{0,127}$`, want: `it refuses "0:"`},
		{name: "a hole in a class", base: `^[a-z]$`, head: `^[a-fh-z]$`, want: `it refuses "g"`},
		{name: "wider here, narrower there", base: id, head: `^[A-Za-z0-9][A-Za-z0-9_:/-]*$`, want: `it refuses "0."`},
		{name: "segments: an aggregator's id, no longer a trailing dash", base: `^[a-z][a-z-]*$`, head: `^[a-z]+(-[a-z]+)*$`, want: `it refuses "a-"`},
		{name: "moved to another set", base: `^[a-z]+$`, head: `^[0-9]+$`, want: `it refuses "a"`},
		{name: "an anchor added", base: `a`, head: `^a`, want: `it refuses "\x00a"`},
		{name: "the end anchored", base: `^a`, head: `^a$`, want: `it refuses "a\x00"`},
		{name: "the empty string refused", base: `^a*$`, head: `^a+$`, want: `it refuses ""`},
		{name: "beyond ASCII", base: `^[^a]$`, head: `^[\w\W]$`},
		{name: "beyond ASCII, narrower", base: `^[^a]$`, head: `^[ -~]$`, want: `it refuses "\x00"`},

		{name: "a dot in the old one", base: `^.$`, head: `^`, want: "the old pattern cannot be compared"},
		{name: "a dot in the new one", base: `^a$`, head: `^.$`, want: "the new pattern cannot be compared"},
		{name: "a space class", base: `^\s$`, head: `^`, want: `"\\s" is not read alike`},
		{name: "a word boundary", base: `^a$`, head: `\ba`, want: `"\\b" is not read alike`},
		{name: "a POSIX class", base: `^[[:alpha:]]$`, head: `^`, want: "is not read alike"},
		{name: "an empty class", base: `^[]a]$`, head: `^`, want: "is not read alike"},
		{name: "a flag", base: `^a$`, head: `(?i)^a$`, want: "is not read alike"},
		{name: "a lookahead", base: `^a$`, head: `^(?=a)`, want: "is not read alike"},
		{name: "no pattern at all", base: `^a$`, head: `^(a$`, want: "the new pattern cannot be compared"},
		{name: "too many steps", base: `^[ab]*$`, head: `^([ab]*a[ab]{14}|[ab]*)$`, want: "steps to compare"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := patternRefusal(tt.base, tt.head)
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) || (tt.want != "" && got == "") {
				t.Errorf("patternRefusal(%q, %q) = %q, want %q", tt.base, tt.head, got, tt.want)
			}
		})
	}
}

// TestPatternRefusal_AgainstEveryShortString checks the walk against the
// regular expressions themselves: over random pairs, it answers "" only
// when no string of up to five characters is accepted by the old pattern
// and refused by the new one, and the string it names otherwise is one.
func TestPatternRefusal_AgainstEveryShortString(t *testing.T) {
	t.Parallel()
	const alphabet = "ab/"
	words := []string{""}
	for from := 0; len(words[from]) < 5; from++ {
		for _, r := range alphabet {
			words = append(words, words[from]+string(r))
		}
	}
	rng := rand.New(rand.NewPCG(1, 2))
	atoms := []string{"a", "b", "/", "[ab]", "[^a]", "[a/]", "[^/]"}
	suffixes := []string{"", "", "", "*", "+", "?", "{0,2}", "{2}"}
	var gen func(depth int) string
	gen = func(depth int) string {
		var out strings.Builder
		for range 1 + rng.IntN(3) {
			atom := atoms[rng.IntN(len(atoms))]
			if depth > 0 && rng.IntN(3) == 0 {
				atom = "(?:" + gen(depth-1) + "|" + gen(depth-1) + ")"
			}
			out.WriteString(atom + suffixes[rng.IntN(len(suffixes))])
		}
		return out.String()
	}
	anchored := func() string {
		p := "(?:" + gen(2) + ")"
		if rng.IntN(4) > 0 {
			p = "^" + p
		}
		if rng.IntN(4) > 0 {
			p += "$"
		}
		return p
	}
	proven, refused, tooLong := 0, 0, 0
	for range 400 {
		base, head := anchored(), anchored()
		if rng.IntN(2) == 0 { // an unrelated pair seldom widens
			head = "(?:" + base + ")|(?:" + head + ")"
		}
		b, h := regexp.MustCompile(base), regexp.MustCompile(head)
		why := patternRefusal(base, head)
		if why == "" {
			proven++
			for _, w := range words {
				if b.MatchString(w) && !h.MatchString(w) {
					t.Fatalf("patternRefusal(%q, %q) proves the new pattern accepts all, but it refuses %q", base, head, w)
				}
			}
			continue
		}
		if strings.Contains(why, "steps to compare") {
			tooLong++
			continue
		}
		refused++
		witness := refusedString(t, why)
		if !b.MatchString(witness) || h.MatchString(witness) {
			t.Fatalf("patternRefusal(%q, %q) names %q, which the old pattern accepts: %v, the new one: %v", base, head, witness, b.MatchString(witness), h.MatchString(witness))
		}
	}
	if proven < 120 || refused < 120 || tooLong > 20 {
		t.Fatalf("%d pairs proven, %d refused, %d too long: the generator no longer covers both", proven, refused, tooLong)
	}
}

// refusedString is the string a refusal names.
func refusedString(t *testing.T, why string) string {
	t.Helper()
	quoted := strings.TrimSuffix(strings.TrimPrefix(why, "it refuses "), ", which the old pattern accepts")
	s, err := strconv.Unquote(quoted)
	if err != nil {
		t.Fatalf("no string in the refusal %q: %v", why, err)
	}
	return s
}

// patternInput is a contracts tree of one surface whose def Name's pattern
// goes from base to head, each manifest listing the given openPatterns.
func patternInput(t *testing.T, base, head string, baseOpen, headOpen []string) Input {
	t.Helper()
	const file = "t/v1/x.schema.json"
	schema := func(pattern string) []byte {
		return mustMarshalFile(t, minimalFile("https://narvi.dev/t/v1/x.schema.json", defsOf("Name", schemaObj("type", "string", "pattern", pattern))))
	}
	manifest := func(open []string) []byte {
		return mustMarshalFile(t, map[string]any{
			"version":      "1.0.0",
			"surfaces":     []any{map[string]any{"path": file, "direction": DirectiveBySuffix, "status": StatusCurrent}},
			"openPatterns": open,
		})
	}
	return Input{
		BaseManifestRaw:  manifest(baseOpen),
		HeadManifestRaw:  manifest(headOpen),
		BaseVersion:      "1.0.0",
		HeadVersion:      "1.1.0",
		BaseChangelogRaw: []byte("## [1.0.0]\n"),
		HeadChangelogRaw: []byte("## [1.1.0]\n### " + file + "\n- Changed: Name\n\n## [1.0.0]\n"),
		BaseSchemaFiles:  map[string][]byte{file: schema(base)},
		HeadSchemaFiles:  map[string][]byte{file: schema(head)},
	}
}

// TestOpenPatterns: a changed pattern is MINOR only when the merge-base
// manifest opens that very node and the new pattern accepts every string
// the old one does. Every other way is MAJOR or fail-closed.
func TestOpenPatterns(t *testing.T) {
	t.Parallel()
	const (
		narrow, wide = `^[a-z]{1,8}$`, `^[a-z/]{1,8}$`
		open         = "t/v1/x.schema.json#/$defs/Name"
	)
	tests := []struct {
		name               string
		base, head         string
		baseOpen, headOpen []string
		openEnums          bool // base opens the node as an enum instead
		genesis            bool
		wantRule           string
		want               Severity
		wantMessage        string
	}{
		{name: "open in the merge-base, widened", base: narrow, head: wide, baseOpen: []string{open}, headOpen: []string{open}, wantRule: "22", want: SeverityMinor},
		{name: "open in the merge-base, closed again by head", base: narrow, head: wide, baseOpen: []string{open}, wantRule: "22", want: SeverityMinor},
		{name: "never opened", base: narrow, head: wide, wantRule: "22", want: SeverityMajor},
		{name: "opened and widened in one change", base: narrow, head: wide, headOpen: []string{open}, wantRule: "22", want: SeverityMajor},
		{name: "open, narrowed", base: wide, head: narrow, baseOpen: []string{open}, headOpen: []string{open}, wantRule: "22", want: SeverityMajor, wantMessage: `it refuses "/"`},
		{name: "open, the bound lowered", base: narrow, head: `^[a-z/]{1,7}$`, baseOpen: []string{open}, headOpen: []string{open}, wantRule: "22", want: SeverityMajor, wantMessage: `it refuses "aaaaaaaa"`},
		{name: "open, not comparable", base: narrow, head: `^.{1,8}$`, baseOpen: []string{open}, headOpen: []string{open}, wantRule: "22", want: SeverityMajor, wantMessage: "cannot be compared"},
		{name: "another node open", base: narrow, head: wide, baseOpen: []string{"t/v1/x.schema.json#/$defs/Other"}, wantRule: "22", want: SeverityMajor},
		{name: "opened as an enum", base: narrow, head: wide, openEnums: true, wantRule: "22", want: SeverityMajor},
		{name: "genesis mode", base: narrow, head: wide, baseOpen: []string{open}, headOpen: []string{open}, genesis: true, wantRule: "22", want: SeverityMajor},
		{name: "an entry with no surface", base: narrow, head: wide, baseOpen: []string{"#/$defs/Name"}, wantRule: "fc-openpatterns-scope", want: SeverityFailClosed, wantMessage: "openPatterns entry"},
		{name: "an entry naming no surface of the manifest", base: narrow, head: wide, baseOpen: []string{"u/v1/y.schema.json#/$defs/Name"}, wantRule: "fc-openpatterns-scope", want: SeverityFailClosed, wantMessage: "openPatterns entry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := patternInput(t, tt.base, tt.head, tt.baseOpen, tt.headOpen)
			if tt.openEnums {
				in.BaseManifestRaw = minimalManifestJSON(t, []string{open})
			}
			in.Genesis = tt.genesis
			report, err := Compare(in)
			if err != nil {
				t.Fatalf("Compare: %v", err)
			}
			var found bool
			for _, f := range report.Findings {
				if f.RuleID != tt.wantRule {
					continue
				}
				found = true
				if f.Severity != tt.want || !strings.Contains(f.Message, tt.wantMessage) {
					t.Errorf("finding = %+v, want %s naming %q", f, tt.want, tt.wantMessage)
				}
			}
			if !found {
				t.Errorf("no finding of rule %s: %+v", tt.wantRule, report.Findings)
			}
			if breaking := tt.want != SeverityMinor; report.HasBreaking() != breaking {
				t.Errorf("HasBreaking = %v, want %v: %+v", report.HasBreaking(), breaking, report.Findings)
			}
		})
	}
}

// TestOpenPatterns_AtTheRoot: an entry opens a node outside $defs too.
func TestOpenPatterns_AtTheRoot(t *testing.T) {
	t.Parallel()
	schema := func(pattern string) []byte {
		doc := minimalFile("https://narvi.dev/t/v1/x.schema.json", map[string]any{})
		doc["type"] = "object"
		doc["properties"] = map[string]any{"name": schemaObj("type", "string", "pattern", pattern)}
		return mustMarshalFile(t, doc)
	}
	for _, tt := range []struct {
		name string
		open map[string]bool
		want Severity
	}{
		{"open", map[string]bool{"#/properties/name": true}, SeverityMinor},
		{"closed", nil, SeverityMajor},
	} {
		findings, err := diffSurfaceDirected(DirectiveBySuffix, nil, schema(`^a$`), schema(`^[ab]$`), nil, tt.open)
		if err != nil {
			t.Fatalf("%s: diffSurfaceDirected: %v", tt.name, err)
		}
		if len(findings) != 1 || findings[0].RuleID != "22" || findings[0].Severity != tt.want {
			t.Errorf("%s: findings = %+v, want one of rule 22, %s", tt.name, findings, tt.want)
		}
	}
}

// TestOpenPatterns_OneSurface: an entry opens the node of the surface it
// names, never the same node of another surface.
func TestOpenPatterns_OneSurface(t *testing.T) {
	t.Parallel()
	m := Manifest{OpenPatterns: []string{"a/v1/a.schema.json#/$defs/Name"}, OpenEnums: []string{"b/v1/b.schema.json#/$defs/Name"}}
	if got := m.OpenPatternSetForSurface("a/v1/a.schema.json"); !got["#/$defs/Name"] || len(got) != 1 {
		t.Errorf("a's open patterns = %v, want Name alone", got)
	}
	if got := m.OpenPatternSetForSurface("b/v1/b.schema.json"); len(got) != 0 {
		t.Errorf("b's open patterns = %v, want none", got)
	}
}

// TestRealManifest_OpenNodes: every entry of the real manifest's openEnums
// and openPatterns names a node of its schema that carries the keyword, so
// none is a typo that opens nothing, and a malformed one fails the change
// that adds it, not the next.
func TestRealManifest_OpenNodes(t *testing.T) {
	t.Parallel()
	in := loadRealInput(t)
	m, err := ParseManifest(in.HeadManifestRaw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	schemas := map[string]any{}
	for surface, raw := range in.HeadSchemaFiles {
		var doc any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", surface, err)
		}
		schemas[surface] = doc
	}
	for _, list := range []struct {
		name, keyword string
		entries       []string
		validate      func() error
	}{
		{"openEnums", "enum", m.OpenEnums, m.ValidateOpenEnums},
		{"openPatterns", "pattern", m.OpenPatterns, m.ValidateOpenPatterns},
	} {
		if len(list.entries) == 0 {
			t.Errorf("the manifest lists no %s", list.name)
		}
		if err := list.validate(); err != nil {
			t.Errorf("%s: %v", list.name, err)
		}
		for _, raw := range list.entries {
			surface, pointer, _ := strings.Cut(raw, "#/")
			node := schemas[surface]
			for _, token := range strings.Split(pointer, "/") {
				obj, _ := node.(map[string]any)
				node = obj[strings.NewReplacer("~1", "/", "~0", "~").Replace(token)]
			}
			if obj, _ := node.(map[string]any); obj[list.keyword] == nil {
				t.Errorf("%s entry %s names no node with the keyword %q", list.name, raw, list.keyword)
			}
		}
	}
}

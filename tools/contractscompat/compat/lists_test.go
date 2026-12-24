package compat

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// listsCase is one diff of routes.golden and of the surface
// t/v1/x.schema.json, by-suffix, under each manifest's lists.
type listsCase struct {
	baseRoutes, headRoutes         string         // no change when headRoutes is empty
	baseDefs, headDefs             map[string]any // no change when headDefs is nil
	baseRetRoutes, headRetRoutes   []string
	baseRetDefs, headRetDefs       []string
	baseOpen, headOpen             openLists
	baseVersion, headVersion       string // 1.0.0 and 2.0.0 when empty
	noChangelogSection, genesisRun bool
	fileRemoved                    bool // the head loses a second surface
}

type openLists struct{ enums, patterns []string }

const (
	retiredFile = "t/v1/x.schema.json"
	otherFile   = "u/v1/y.schema.json"
	oldRoute    = "GET /api/old"
	oldDef      = retiredFile + "#/$defs/Old"
	bothRoutes  = "GET /api/new\n" + oldRoute + "\nPUT /api/old\n"
	oldGone     = "GET /api/new\nPUT /api/old\n"
)

func (c listsCase) run(t *testing.T) Report {
	t.Helper()
	if c.baseRoutes == "" {
		c.baseRoutes = bothRoutes
	}
	if c.headRoutes == "" {
		c.headRoutes = c.baseRoutes
	}
	if c.baseDefs == nil {
		c.baseDefs = map[string]any{"New": schemaObj("type", "string"), "Old": schemaObj("type", "string")}
	}
	if c.headDefs == nil {
		c.headDefs = c.baseDefs
	}
	if c.baseVersion == "" {
		c.baseVersion = "1.0.0"
	}
	if c.headVersion == "" {
		c.headVersion = "2.0.0"
	}
	row := func(path string) any {
		return map[string]any{"path": path, "direction": DirectiveBySuffix, "status": StatusCurrent}
	}
	surfaces, baseSurfaces := []any{row(retiredFile)}, []any{row(retiredFile)}
	schemas := func(defs map[string]any) map[string][]byte {
		return map[string][]byte{retiredFile: mustMarshalFile(t, minimalFile("https://narvi.dev/"+retiredFile, defs))}
	}
	baseFiles := schemas(c.baseDefs)
	if c.fileRemoved {
		baseSurfaces = append(baseSurfaces, row(otherFile))
		baseFiles[otherFile] = mustMarshalFile(t, minimalFile("https://narvi.dev/"+otherFile, defsOf("Y", schemaObj("type", "string"))))
	}
	manifest := func(surfaces []any, open openLists, routes, defs []string) []byte {
		return mustMarshalFile(t, map[string]any{
			"version": "1.0.0", "surfaces": surfaces,
			"openEnums": open.enums, "openPatterns": open.patterns, "retiredRoutes": routes, "retiredDefs": defs,
		})
	}
	sections := "### " + retiredFile + "\n- changed\n### " + otherFile + "\n- changed\n### " + RoutesSurface + "\n- changed\n"
	if c.noChangelogSection {
		sections = ""
	}
	report, err := Compare(Input{
		BaseManifestRaw:  manifest(baseSurfaces, c.baseOpen, c.baseRetRoutes, c.baseRetDefs),
		HeadManifestRaw:  manifest(surfaces, c.headOpen, c.headRetRoutes, c.headRetDefs),
		BaseVersion:      c.baseVersion,
		HeadVersion:      c.headVersion,
		BaseChangelogRaw: []byte("## [" + c.baseVersion + "]\n"),
		HeadChangelogRaw: []byte("## [" + c.headVersion + "]\n" + sections + "\n## [" + c.baseVersion + "]\n"),
		BaseRoutes:       []byte(c.baseRoutes),
		HeadRoutes:       []byte(c.headRoutes),
		BaseSchemaFiles:  baseFiles,
		HeadSchemaFiles:  schemas(c.headDefs),
		Genesis:          c.genesisRun,
	})
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	return report
}

// TestRetired: a route or a definition is removed in place only when the
// merge-base manifest lists it, its entry leaves with it, and the version's
// MAJOR moves. Every other way is refused, and a listing excuses nothing but
// the removal of what it names.
func TestRetired(t *testing.T) {
	t.Parallel()
	newOnly := defsOf("New", schemaObj("type", "string"))
	holder := func(props map[string]any, defs ...string) map[string]any {
		out := defsOf("Holder", schemaObj("type", "object", "properties", props))
		for _, d := range defs {
			out[d] = schemaObj("type", "string")
		}
		return out
	}
	ref := func(name string) map[string]any { return schemaObj("$ref", "#/$defs/"+name) }

	str := schemaObj("type", "string")
	arm := func(tag string) map[string]any {
		return schemaObj("type", "object", "properties", schemaObj("type", schemaObj("const", tag)), "required", []any{"type"})
	}
	union := func(members ...any) map[string]any {
		return map[string]any{"Envelope": schemaObj("oneOf", members), "A": arm("a"), "B": arm("b"), "Old": str}
	}
	oldRoutes, oldDefs := []string{oldRoute}, []string{oldDef}

	runListsTests(t, []listsTest{
		{name: "a listed route removed in a new MAJOR",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: []string{oldRoute}},
			want: []wantFinding{{"40", SeverityMinor}}, message: "listed in the merge-base manifest's retiredRoutes"},
		{name: "a listed definition removed in a new MAJOR",
			c:    listsCase{headDefs: newOnly, baseRetDefs: []string{oldDef}},
			want: []wantFinding{{"31", SeverityMinor}}, message: "listed in the merge-base manifest's retiredDefs"},
		{name: "one listed route removed, another still listed",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: []string{oldRoute, "PUT /api/old"}, headRetRoutes: []string{"PUT /api/old"}},
			want: []wantFinding{{"40", SeverityMinor}}},
		{name: "a listed route removed in a MINOR",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: []string{oldRoute}, headVersion: "1.1.0"},
			want: []wantFinding{{"40", SeverityMinor}, {"version-changelog", SeverityMajor}}, breaking: true},
		{name: "a listed definition removed in a MINOR",
			c:    listsCase{headDefs: newOnly, baseRetDefs: []string{oldDef}, headVersion: "1.1.0"},
			want: []wantFinding{{"31", SeverityMinor}, {"version-changelog", SeverityMajor}}, breaking: true},
		{name: "a listed route removed, the CHANGELOG silent",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: []string{oldRoute}, noChangelogSection: true},
			want: []wantFinding{{"40", SeverityMinor}, {"version-changelog", SeverityMajor}}, breaking: true},

		{name: "a route never listed",
			c:    listsCase{headRoutes: oldGone},
			want: []wantFinding{{"40", SeverityMajor}}, breaking: true},
		{name: "a definition never listed",
			c:    listsCase{headDefs: newOnly},
			want: []wantFinding{{"31", SeverityMajor}}, breaking: true},
		{name: "a route listed and removed in one change",
			c:    listsCase{headRoutes: oldGone, headRetRoutes: []string{oldRoute}},
			want: []wantFinding{{"40", SeverityMajor}, {"fc-list-entry", SeverityFailClosed}}, breaking: true},
		{name: "a definition listed and removed in one change",
			c:    listsCase{headDefs: newOnly, headRetDefs: []string{oldDef}},
			want: []wantFinding{{"31", SeverityMajor}, {"fc-list-entry", SeverityFailClosed}}, breaking: true},
		{name: "a route in genesis mode",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: []string{oldRoute}, genesisRun: true},
			want: []wantFinding{{"40", SeverityMajor}}, breaking: true},
		{name: "a definition in genesis mode",
			c:    listsCase{headDefs: newOnly, baseRetDefs: []string{oldDef}, genesisRun: true},
			want: []wantFinding{{"31", SeverityMajor}}, breaking: true},
		{name: "the same path under another method listed",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: []string{"PUT /api/old"}, headRetRoutes: []string{"PUT /api/old"}},
			want: []wantFinding{{"40", SeverityMajor}}, breaking: true},
		{name: "the same definition of another surface listed",
			c:    listsCase{headDefs: newOnly, baseRetDefs: []string{"u/v1/y.schema.json#/$defs/Old"}},
			want: []wantFinding{{"31", SeverityMajor}}, breaking: true},
		{name: "a route listed as a definition, a definition as a route",
			c:    listsCase{headRoutes: oldGone, headDefs: newOnly, baseRetRoutes: []string{oldDef}, baseRetDefs: []string{oldRoute}},
			want: []wantFinding{{"40", SeverityMajor}, {"31", SeverityMajor}}, breaking: true},

		{name: "a listed definition removed, a property retargeted from it",
			c: listsCase{baseDefs: holder(map[string]any{"p": ref("Old")}, "Old", "New"), headDefs: holder(map[string]any{"p": ref("New")}, "New"),
				baseRetDefs: []string{oldDef}},
			want: []wantFinding{{"31", SeverityMinor}, {"27", SeverityMajor}}, breaking: true},
		{name: "a listed definition removed with the property that used it",
			c: listsCase{baseDefs: holder(map[string]any{"p": ref("Old")}, "Old"), headDefs: holder(map[string]any{}),
				baseRetDefs: []string{oldDef}},
			want: []wantFinding{{"31", SeverityMinor}, {"1", SeverityMajor}}, breaking: true},
		{name: "a listed definition changed, not removed",
			c: listsCase{baseDefs: map[string]any{"Old": ref("A"), "A": schemaObj("type", "string")},
				headDefs:    map[string]any{"Old": ref("B"), "B": schemaObj("type", "string")},
				baseRetDefs: []string{oldDef}},
			want: []wantFinding{{"27", SeverityMajor}, {"31", SeverityMajor}, {"32", SeverityMinor}}, breaking: true},

		// An entry names one element, and only as it is written.
		{name: "a route under the listed one's path",
			c:    listsCase{baseRoutes: bothRoutes + oldRoute + "/{id}\n", headRoutes: bothRoutes, baseRetRoutes: oldRoutes, headRetRoutes: oldRoutes},
			want: []wantFinding{{"40", SeverityMajor}}, breaking: true},
		{name: "a route above the listed one's path",
			c: listsCase{baseRoutes: bothRoutes + oldRoute + "/{id}\n", headRoutes: oldGone + oldRoute + "/{id}\n",
				baseRetRoutes: []string{oldRoute + "/{id}"}, headRetRoutes: []string{oldRoute + "/{id}"}},
			want: []wantFinding{{"40", SeverityMajor}}, breaking: true},
		{name: "a route that ends with a slash, the listed one does not",
			c:    listsCase{baseRoutes: bothRoutes + oldRoute + "/\n", headRoutes: bothRoutes, baseRetRoutes: oldRoutes, headRetRoutes: oldRoutes},
			want: []wantFinding{{"40", SeverityMajor}}, breaking: true},
		{name: "a route listed with a slash too many, in other capitals or with a space",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: []string{oldRoute + "/", "GET /api/OLD", "get /api/old", " " + oldRoute, ""}},
			want: []wantFinding{{"40", SeverityMajor}}, breaking: true},
		{name: "a definition whose name starts with the listed one's",
			c: listsCase{baseDefs: map[string]any{"Old": str, "OldItem": str}, headDefs: map[string]any{"Old": str},
				baseRetDefs: oldDefs, headRetDefs: oldDefs},
			want: []wantFinding{{"31", SeverityMajor}}, breaking: true},
		{name: "a definition whose name starts the listed one's",
			c: listsCase{baseDefs: map[string]any{"Old": str, "OldItem": str}, headDefs: map[string]any{"OldItem": str},
				baseRetDefs: []string{oldDef + "Item"}, headRetDefs: []string{oldDef + "Item"}},
			want: []wantFinding{{"31", SeverityMajor}}, breaking: true},
		{name: "a definition listed in other capitals or with a space",
			c:    listsCase{headDefs: newOnly, baseRetDefs: []string{retiredFile + "#/$defs/old", oldDef + " ", oldDef + "/", ""}},
			want: []wantFinding{{"31", SeverityMajor}}, breaking: true},
		{name: "near misses of a route in the head's list",
			c: listsCase{headRetRoutes: []string{oldRoute + "/", "GET /api/OLD", " " + oldRoute, oldRoute + " ", ""}},
			want: []wantFinding{{"fc-list-entry", SeverityFailClosed}, {"fc-list-entry", SeverityFailClosed}, {"fc-list-entry", SeverityFailClosed},
				{"fc-list-entry", SeverityFailClosed}, {"fc-list-entry", SeverityFailClosed}}, breaking: true},
		{name: "near misses of a definition in the head's list",
			c: listsCase{headRetDefs: []string{retiredFile + "#/$defs/old", retiredFile + "#/$defs/Ol", oldDef + " ", ""}},
			want: []wantFinding{{"fc-list-entry", SeverityFailClosed}, {"fc-list-entry", SeverityFailClosed}, {"fc-list-entry", SeverityFailClosed},
				{"fc-list-entry", SeverityFailClosed}}, breaking: true},

		// A list that is not empty excuses no other rule.
		{name: "a type changed while a definition is listed",
			c: listsCase{baseDefs: map[string]any{"Old": str, "New": str}, headDefs: map[string]any{"Old": str, "New": schemaObj("type", "integer")},
				baseRetDefs: oldDefs, headRetDefs: oldDefs},
			want: []wantFinding{{"6", SeverityMajor}}, breaking: true},
		{name: "a union member removed while a definition is listed",
			c: listsCase{baseDefs: union(ref("A"), ref("B")), headDefs: union(ref("A")),
				baseRetDefs: oldDefs, headRetDefs: oldDefs},
			want: []wantFinding{{"29", SeverityMajor}}, breaking: true},
		{name: "a file removed while a definition is listed",
			c:    listsCase{fileRemoved: true, baseRetDefs: oldDefs, headRetDefs: oldDefs},
			want: []wantFinding{{"37", SeverityMajor}}, breaking: true},

		{name: "a second removal, the MAJOR already past 1",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: oldRoutes, baseVersion: "2.0.0", headVersion: "2.1.0"},
			want: []wantFinding{{"40", SeverityMinor}, {"version-changelog", SeverityMajor}}, breaking: true},
		{name: "a second removal, in the next MAJOR",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: oldRoutes, baseVersion: "2.0.0", headVersion: "3.0.0"},
			want: []wantFinding{{"40", SeverityMinor}}},

		{name: "a route listed, still there: the review is told",
			c:    listsCase{headRetRoutes: oldRoutes, headVersion: "1.0.1"},
			want: []wantFinding{{"list-entry-added", SeverityPatch}}, message: `"GET /api/old" is now listed: a later pull request may remove that route`},
		{name: "a definition listed, still there: the review is told",
			c:    listsCase{headRetDefs: oldDefs, headVersion: "1.0.1"},
			want: []wantFinding{{"list-entry-added", SeverityPatch}}, message: `"` + oldDef + `" is now listed: a later pull request may remove that definition`},
		{name: "one more listed: the review is told of that one alone",
			c:    listsCase{baseRetRoutes: oldRoutes, headRetRoutes: []string{oldRoute, "PUT /api/old"}, headVersion: "1.0.1"},
			want: []wantFinding{{"list-entry-added", SeverityPatch}}, message: `"PUT /api/old" is now listed`},
		{name: "both taken off the lists, still there",
			c: listsCase{baseRetRoutes: []string{oldRoute}, baseRetDefs: []string{oldDef}, headVersion: "1.0.1"}},
		{name: "a route gone, its entry left behind",
			c:    listsCase{headRoutes: oldGone, baseRetRoutes: []string{oldRoute}, headRetRoutes: []string{oldRoute}},
			want: []wantFinding{{"40", SeverityMinor}, {"fc-list-entry", SeverityFailClosed}}, breaking: true},
		{name: "a definition gone, its entry left behind",
			c:    listsCase{headDefs: newOnly, baseRetDefs: []string{oldDef}, headRetDefs: []string{oldDef}},
			want: []wantFinding{{"31", SeverityMinor}, {"fc-list-entry", SeverityFailClosed}}, breaking: true},
		{name: "an entry that names no route",
			c:    listsCase{headRetRoutes: []string{"/api/old"}},
			want: []wantFinding{{"fc-list-entry", SeverityFailClosed}}, message: `retiredRoutes entry "/api/old" is not a line of routes.golden`, breaking: true},
		{name: "an entry with no surface",
			c:    listsCase{headRetDefs: []string{"#/$defs/Old"}},
			want: []wantFinding{{"fc-list-entry", SeverityFailClosed}}, message: `retiredDefs entry "#/$defs/Old" is not a root $defs entry`, breaking: true},
		{name: "an entry below a definition",
			c:    listsCase{headRetDefs: []string{oldDef + "/properties/a"}},
			want: []wantFinding{{"fc-list-entry", SeverityFailClosed}}, breaking: true},
		{name: "an entry of the merge-base that names nothing, taken out",
			c: listsCase{baseRetRoutes: []string{"GET /api/gone"}, baseRetDefs: []string{"Gone"}, headVersion: "1.0.1"}},
	})
}

// TestOpenEntries: an openEnums or openPatterns entry of the head manifest
// names a node that declares the keyword it opens. One left behind by what it
// named would open a later node of the same name that nobody opened.
func TestOpenEntries(t *testing.T) {
	t.Parallel()
	enum := schemaObj("type", "string", "enum", []any{"a", "b"})
	pattern := schemaObj("type", "string", "pattern", "^[a-z]+$")
	str := schemaObj("type", "string")
	keep := func(name string, schema map[string]any) map[string]any {
		return map[string]any{"Keep": str, name: schema}
	}
	object := func(props map[string]any) map[string]any { return schemaObj("type", "object", "properties", props) }
	refused, told := []wantFinding{{"fc-list-entry", SeverityFailClosed}}, []wantFinding{{"list-entry-added", SeverityPatch}}

	var tests []listsTest
	for _, list := range []struct {
		name, allows string
		open         func(entries ...string) openLists
		node, other  map[string]any // one that declares the keyword, one that declares the other list's
	}{
		{"openEnums", "add a value to that enum", func(e ...string) openLists { return openLists{enums: e} }, enum, pattern},
		{"openPatterns", "widen that pattern", func(e ...string) openLists { return openLists{patterns: e} }, pattern, enum},
	} {
		entry := func(pointer string) openLists { return list.open(retiredFile + "#/$defs/" + pointer) }
		add := func(name string, c listsCase, want []wantFinding, message string, breaking bool) {
			if c.headVersion == "" && !breaking {
				c.headVersion = "1.0.1" // a refusal wants 2.0.0, the default
			}
			tests = append(tests, listsTest{name: list.name + ": " + name, c: c, want: want, message: message, breaking: breaking})
		}
		same := func(defs map[string]any, head openLists) listsCase { return listsCase{baseDefs: defs, headOpen: head} }

		add("a node that declares it", same(keep("X", list.node), entry("X")), told, "is now listed: a later pull request may "+list.allows, false)
		add("a property, its name escaped", same(keep("X", object(map[string]any{"a/b": list.node})), entry("X/properties/a~1b")), told, "", false)
		add("the items of an array", same(keep("X", schemaObj("type", "array", "items", list.node)), entry("X/items")), told, "", false)
		add("already listed", listsCase{baseDefs: keep("X", list.node), baseOpen: entry("X"), headOpen: entry("X"), headVersion: "1.0.0"}, nil, "", false)
		add("a definition that is not there", same(keep("X", list.node), entry("Y")), refused, "head manifest.json: "+list.name+` entry "`+retiredFile+`#/$defs/Y" is not a node with`, true)
		add("a node without it", same(keep("X", str), entry("X")), refused, "", true)
		add("a node with the other list's keyword", same(keep("X", list.other), entry("X")), refused, "", true)
		add("the properties of an object with one of its name",
			same(keep("X", object(map[string]any{"enum": str, "pattern": str})), entry("X/properties")), refused, "", true)
		add("no surface", same(keep("X", list.node), list.open("#/$defs/X")), refused, "", true)
		add("another surface", same(keep("X", list.node), list.open(otherFile+"#/$defs/X")), refused, "", true)

		removed := listsCase{baseDefs: keep("Old", list.node), headDefs: keep("Keep", str), baseRetDefs: []string{oldDef}, baseOpen: entry("Old"), headVersion: "2.0.0"}
		add("its definition removed, the entry taken out", removed, []wantFinding{{"31", SeverityMinor}}, "", false)
		removed.headOpen = entry("Old")
		add("its definition removed, the entry left behind", removed, []wantFinding{{"31", SeverityMinor}, {"fc-list-entry", SeverityFailClosed}}, "", true)
	}
	runListsTests(t, tests)
}

type listsTest struct {
	name     string
	c        listsCase
	want     []wantFinding // each of them, and no other
	message  string        // a part of one finding's message
	breaking bool
}

func runListsTests(t *testing.T, tests []listsTest) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			report := tt.c.run(t)
			got := make([]wantFinding, 0, len(report.Findings))
			for _, f := range report.Findings {
				got = append(got, wantFinding{f.RuleID, f.Severity})
			}
			byRule := func(a, b wantFinding) int {
				return cmp.Or(cmp.Compare(a.ruleID, b.ruleID), cmp.Compare(a.severity, b.severity))
			}
			if !slices.Equal(slices.SortedFunc(slices.Values(got), byRule), slices.SortedFunc(slices.Values(tt.want), byRule)) {
				t.Errorf("want %+v, got %+v", tt.want, report.Findings)
			}
			if !slices.ContainsFunc(report.Findings, func(f Finding) bool { return strings.Contains(f.Message, tt.message) }) && tt.message != "" {
				t.Errorf("want a message holding %q, got %+v", tt.message, report.Findings)
			}
			if got := report.HasBreaking(); got != tt.breaking {
				t.Errorf("HasBreaking() = %v, want %v; findings %+v", got, tt.breaking, report.Findings)
			}
		})
	}
}

// TestRealManifest_RetiredCanGo: all the real manifest lists as retired can
// leave the real tree in one change under the next MAJOR and no smaller
// version, so no listed definition is still used by one that stays.
func TestRealManifest_RetiredCanGo(t *testing.T) {
	t.Parallel()
	in := loadRealInput(t)
	m, err := ParseManifest(in.BaseManifestRaw)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if len(m.RetiredRoutes)+len(m.RetiredDefs) == 0 {
		t.Skip("the manifest lists nothing as retired")
	}

	routes := strings.Split(string(in.HeadRoutes), "\n")
	routes = slices.DeleteFunc(routes, func(line string) bool { return slices.Contains(m.RetiredRoutes, line) })
	in.HeadRoutes = []byte(strings.Join(routes, "\n"))
	sections := "### " + RoutesSurface + "\n"
	for surface, raw := range in.HeadSchemaFiles {
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v", surface, err)
		}
		defs, _ := doc["$defs"].(map[string]any)
		before := len(defs)
		for name := range defs {
			if slices.Contains(m.RetiredDefs, surface+"#/$defs/"+jsonPointerEscape(name)) {
				delete(defs, name)
			}
		}
		if len(defs) != before {
			in.HeadSchemaFiles[surface] = mustMarshal(doc)
			sections += "### " + surface + "\n"
		}
	}
	var manifest map[string]any
	if err := json.Unmarshal(in.HeadManifestRaw, &manifest); err != nil {
		t.Fatalf("parse manifest.json: %v", err)
	}
	delete(manifest, "retiredRoutes")
	delete(manifest, "retiredDefs")
	in.HeadManifestRaw = mustMarshal(manifest)

	base, err := ParseSemVer(in.BaseVersion)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		version  string
		breaking bool
	}{
		{fmt.Sprintf("%d.0.0", base.Major+1), false},
		{bumpMinor(t, in.BaseVersion), true},
	} {
		in.HeadVersion = tt.version
		in.HeadChangelogRaw = append([]byte("## ["+tt.version+"]\n"+sections+"\n"), in.BaseChangelogRaw...)
		report, err := Compare(in)
		if err != nil {
			t.Fatalf("Compare: %v", err)
		}
		if got := report.HasBreaking(); got != tt.breaking {
			t.Errorf("%s: HasBreaking() = %v, want %v; findings %+v", tt.version, got, tt.breaking, report.Findings)
		}
		if removed := len(m.RetiredRoutes) + len(m.RetiredDefs); !tt.breaking && len(report.Findings) != removed {
			t.Errorf("%s: %d findings, want one for each of the %d entries: %+v", tt.version, len(report.Findings), removed, report.Findings)
		}
	}
}

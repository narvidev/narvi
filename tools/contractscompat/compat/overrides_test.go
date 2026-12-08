package compat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// findingAt reports whether findings hold rule at sev on a pointer under
// prefix.
func findingAt(findings []Finding, ruleID string, sev Severity, prefix string) bool {
	for _, f := range findings {
		if f.RuleID == ruleID && f.Severity == sev && strings.HasPrefix(f.Pointer, prefix) {
			return true
		}
	}
	return false
}

// addRequiredVersion returns def with a new required property, version:
// a tightening, row 3, MINOR on a platform-to-client definition and MAJOR
// on a client-to-platform one.
func addRequiredVersion(def map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range def {
		out[k] = v
	}
	props := map[string]any{}
	if p, ok := def["properties"].(map[string]any); ok {
		for k, v := range p {
			props[k] = v
		}
	}
	props["version"] = schemaObj("type", "string", "pattern", "^[0-9]{1,3}$")
	out["properties"] = props
	var req []any
	if r, ok := def["required"].([]any); ok {
		req = append(req, r...)
	}
	out["required"] = append(req, "version")
	return out
}

// TestDirectionOverride_TighteningSkillContractIsBreaking runs the real
// contracts tree against a copy whose SkillContract and SkillLintReport
// each gain a required field. The manifest's directionOverrides grades
// SkillContract client-to-platform, so its tightening is MAJOR, while the
// same change to SkillLintReport, which this system writes, stays MINOR;
// with the override taken out of both manifests, SkillContract's
// tightening reads MINOR too, so the override is what grades it.
func TestDirectionOverride_TighteningSkillContractIsBreaking(t *testing.T) {
	const surface = "rest/v1/dtos.schema.json"
	in := loadRealInput(t)
	var doc map[string]any
	if err := json.Unmarshal(in.HeadSchemaFiles[surface], &doc); err != nil {
		t.Fatal(err)
	}
	defs := doc["$defs"].(map[string]any)
	for _, name := range []string{"SkillContract", "SkillLintReport"} {
		def, ok := defs[name].(map[string]any)
		if !ok {
			t.Fatalf("the real %s has no $defs entry %s", surface, name)
		}
		defs[name] = addRequiredVersion(def)
	}
	in.HeadSchemaFiles[surface] = mustMarshal(doc)
	in.HeadVersion = bumpMinor(t, in.BaseVersion)
	in.HeadChangelogRaw = append([]byte("## ["+in.HeadVersion+"]\n\n### "+surface+"\n\n- a required version\n\n"), in.BaseChangelogRaw...)

	report, err := Compare(in)
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	if !findingAt(report.Findings, "3", SeverityMajor, "#/$defs/SkillContract") {
		t.Errorf("a new required field on SkillContract, written by repositories, is not MAJOR: %+v", report.Findings)
	}
	if !findingAt(report.Findings, "3", SeverityMinor, "#/$defs/SkillLintReport") || findingAt(report.Findings, "3", SeverityMajor, "#/$defs/SkillLintReport") {
		t.Errorf("the same change to SkillLintReport, written by this system, is not MINOR alone: %+v", report.Findings)
	}
	if !report.HasBreaking() {
		t.Error("the run is not breaking")
	}

	// The control: the same diff under a manifest with no override.
	var m map[string]any
	if err := json.Unmarshal(in.BaseManifestRaw, &m); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range m["surfaces"].([]any) {
		r := row.(map[string]any)
		if r["path"] == surface {
			if _, ok := r["directionOverrides"].(map[string]any)["SkillContract"]; !ok {
				t.Fatalf("the real manifest's %s row overrides no direction for SkillContract", surface)
			}
			delete(r, "directionOverrides")
			found = true
		}
	}
	if !found {
		t.Fatalf("the real manifest has no row for %s", surface)
	}
	in.BaseManifestRaw, in.HeadManifestRaw = mustMarshal(m), mustMarshal(m)
	report, err = Compare(in)
	if err != nil {
		t.Fatalf("Compare without the override: %v", err)
	}
	if !findingAt(report.Findings, "3", SeverityMinor, "#/$defs/SkillContract") || report.HasBreaking() {
		t.Errorf("without the override SkillContract's tightening should read MINOR, as its name suffix alone grades it: %+v", report.Findings)
	}
}

func bumpMinor(t *testing.T, v string) string {
	t.Helper()
	var major, minor, patch int
	if _, err := fmt.Sscanf(v, "%d.%d.%d", &major, &minor, &patch); err != nil {
		t.Fatalf("version %q: %v", v, err)
	}
	return fmt.Sprintf("%d.%d.0", major, minor+1)
}

// overrideCase is one diff of the surface t/v1/x.schema.json, by-suffix,
// under the given manifest rows' directionOverrides.
type overrideCase struct {
	baseOverrides, headOverrides map[string]any
	baseDefs, headDefs           map[string]any
	direction                    string // the row's direction; by-suffix when empty
}

func (c overrideCase) run() (Report, error) {
	const file = "t/v1/x.schema.json"
	row := func(overrides map[string]any) []byte {
		dir := c.direction
		if dir == "" {
			dir = DirectiveBySuffix
		}
		r := map[string]any{"path": file, "direction": dir, "status": StatusCurrent}
		if overrides != nil {
			r["directionOverrides"] = overrides
		}
		return mustMarshal(map[string]any{"version": "1.0.0", "surfaces": []any{r}})
	}
	return Compare(Input{
		BaseManifestRaw:  row(c.baseOverrides),
		HeadManifestRaw:  row(c.headOverrides),
		BaseVersion:      "1.0.0",
		HeadVersion:      "1.1.0",
		BaseChangelogRaw: []byte("## [1.0.0]\n"),
		HeadChangelogRaw: []byte("## [1.1.0]\n### " + file + "\n- changed\n\n## [1.0.0]\n"),
		BaseRoutes:       []byte(""),
		HeadRoutes:       []byte(""),
		BaseSchemaFiles:  map[string][]byte{file: mustMarshal(minimalFile("https://narvi.dev/"+file, c.baseDefs))},
		HeadSchemaFiles:  map[string][]byte{file: mustMarshal(minimalFile("https://narvi.dev/"+file, c.headDefs))},
	})
}

// TestDirectionOverride_Governance: an override is read from the base for
// a def the base holds and from head only for a def new in head; changing
// one for a def present on both sides is row 44; an invalid one fails
// closed.
func TestDirectionOverride_Governance(t *testing.T) {
	obj := func() map[string]any {
		return schemaObj("type", "object", "additionalProperties", false, "properties", schemaObj("tool", schemaObj("type", "string", "pattern", "^[a-z]{1,8}$")))
	}
	written := map[string]any{"Contract": "client-to-platform"}
	tests := []struct {
		name string
		c    overrideCase
		// want lists rule:severity:pointer-prefix; absent lists the same
		// shape for findings that must not appear.
		want, absent []string
		breaking     bool
	}{
		{
			name: "a def overridden in base, tightened: MAJOR",
			c: overrideCase{baseOverrides: written, headOverrides: written,
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": addRequiredVersion(obj())}},
			want: []string{"3:MAJOR:#/$defs/Contract"}, breaking: true,
		},
		{
			name: "a def overridden to both, tightened: MAJOR",
			c: overrideCase{baseOverrides: map[string]any{"Contract": "both"}, headOverrides: map[string]any{"Contract": "both"},
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": addRequiredVersion(obj())}},
			want: []string{"3:MAJOR:#/$defs/Contract"}, breaking: true,
		},
		{
			name: "no override, tightened: MINOR",
			c:    overrideCase{baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": addRequiredVersion(obj())}},
			want: []string{"3:MINOR:#/$defs/Contract"},
		},
		{
			name: "an override added in head for a def base holds cannot regrade it: row 44, and base grades the change",
			c: overrideCase{headOverrides: written,
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": addRequiredVersion(obj())}},
			want: []string{"44:MAJOR:#/$defs/Contract", "3:MINOR:#/$defs/Contract"}, absent: []string{"3:MAJOR:#/$defs/Contract"}, breaking: true,
		},
		{
			name: "an override removed in head cannot loosen its grading: row 44, and base grades the change",
			c: overrideCase{baseOverrides: written,
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": addRequiredVersion(obj())}},
			want: []string{"44:MAJOR:#/$defs/Contract", "3:MAJOR:#/$defs/Contract"}, breaking: true,
		},
		{
			name: "an override changed with nothing else: row 44",
			c: overrideCase{baseOverrides: written, headOverrides: map[string]any{"Contract": "both"},
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": obj()}},
			want: []string{"44:MAJOR:#/$defs/Contract"}, breaking: true,
		},
		{
			name: "a new def with an override from head: added, nothing regraded",
			c: overrideCase{headOverrides: written,
				baseDefs: map[string]any{"Report": obj()}, headDefs: map[string]any{"Report": obj(), "Contract": obj()}},
			want: []string{"32:MINOR:#/$defs/Contract"}, absent: []string{"44:MAJOR:"},
		},
		{
			name: "a new overridden def reaches a helper a response reaches: the helper is graded both ways",
			c: overrideCase{headOverrides: written,
				baseDefs: map[string]any{"Report": schemaObj("type", "object", "properties", schemaObj("h", schemaObj("$ref", "#/$defs/Helper"))), "Helper": obj()},
				headDefs: map[string]any{
					"Report":   schemaObj("type", "object", "properties", schemaObj("h", schemaObj("$ref", "#/$defs/Helper"))),
					"Contract": schemaObj("type", "object", "properties", schemaObj("h", schemaObj("$ref", "#/$defs/Helper"))),
					"Helper":   addRequiredVersion(obj()),
				}},
			want: []string{"3:MAJOR:#/$defs/Helper"}, breaking: true,
		},
		{
			name: "an override on a fixed-direction surface fails closed",
			c: overrideCase{direction: string(DirP2C), baseOverrides: written, headOverrides: written,
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": obj()}},
			want: []string{"fc-direction-override:FAIL-CLOSED:#"}, breaking: true,
		},
		{
			name: "an override that is no direction fails closed",
			c: overrideCase{headOverrides: map[string]any{"Contract": "client-only"},
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": obj()}},
			want: []string{"fc-direction-override:FAIL-CLOSED:#/$defs/Contract"}, breaking: true,
		},
		{
			name: "an override naming a def the file does not hold fails closed",
			c: overrideCase{headOverrides: map[string]any{"Contrat": "client-to-platform"},
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": obj()}},
			want: []string{"fc-direction-override:FAIL-CLOSED:#/$defs/Contrat"}, breaking: true,
		},
		{
			name: "an invalid override in base fails closed too",
			c: overrideCase{baseOverrides: map[string]any{"Gone": "client-to-platform"},
				baseDefs: map[string]any{"Contract": obj()}, headDefs: map[string]any{"Contract": obj()}},
			want: []string{"fc-direction-override:FAIL-CLOSED:#/$defs/Gone"}, breaking: true,
		},
	}
	has := func(findings []Finding, spec string) bool {
		parts := strings.SplitN(spec, ":", 3)
		for _, f := range findings {
			if f.RuleID == parts[0] && f.Severity.String() == parts[1] && strings.HasPrefix(f.Pointer, parts[2]) {
				return true
			}
		}
		return false
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report, err := tc.c.run()
			if err != nil {
				t.Fatalf("Compare: %v", err)
			}
			for _, w := range tc.want {
				if !has(report.Findings, w) {
					t.Errorf("want %s, got %+v", w, report.Findings)
				}
			}
			for _, a := range tc.absent {
				if has(report.Findings, a) {
					t.Errorf("want no %s, got %+v", a, report.Findings)
				}
			}
			if report.HasBreaking() != tc.breaking {
				t.Errorf("breaking = %v, want %v: %+v", report.HasBreaking(), tc.breaking, report.Findings)
			}
		})
	}
}

func TestDefDirections_Overrides(t *testing.T) {
	ref := func(name string) map[string]any {
		return schemaObj("type", "object", "properties", schemaObj("x", schemaObj("$ref", "#/$defs/"+name)))
	}
	defs := map[string]any{
		"Contract":       ref("Shared"),
		"Report":         ref("Shared"),
		"Shared":         schemaObj("type", "string"),
		"OnlyContract":   schemaObj("type", "string"),
		"WriterRequest":  schemaObj("type", "string"),
		"Both":           schemaObj("type", "string"),
		"ContractHolder": ref("OnlyContract"),
	}
	overrides := map[string]Direction{"Contract": DirC2P, "ContractHolder": DirC2P, "WriterRequest": DirP2C, "Both": DirBoth}
	got, err := DefDirections(DirectiveBySuffix, overrides, defs, defs)
	if err != nil {
		t.Fatal(err)
	}
	// Every def is a root under its own category, so a helper only an
	// overridden def references is graded both ways, as one only a
	// *Request references is.
	want := map[string]Direction{
		"Contract": DirC2P, "Report": DirP2C, "Shared": DirBoth, "OnlyContract": DirBoth,
		"WriterRequest": DirP2C, "Both": DirBoth, "ContractHolder": DirC2P,
	}
	for name, d := range want {
		if got[name] != d {
			t.Errorf("%s: %s, want %s", name, got[name], d)
		}
	}
	none, err := DefDirections(DirectiveBySuffix, nil, defs, defs)
	if err != nil {
		t.Fatal(err)
	}
	if none["Contract"] != DirP2C || none["WriterRequest"] != DirC2P || none["Shared"] != DirP2C {
		t.Errorf("with no override the suffix decides: %v", none)
	}
}

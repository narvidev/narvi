package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/narvidev/narvi/contracts"
	"github.com/narvidev/narvi/internal/domain/skilllint"
)

const fixtures = "testdata/skilllint"

// lintSkills runs `narvi-eval skills lint` with args and returns what it
// printed and the error it returned.
func lintSkills(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := run(append([]string{"skills", "lint"}, args...), &stdout, io.Discard)
	return stdout.String(), err
}

// jsonFindings lints in JSON and returns the report's findings.
func jsonFindings(t *testing.T, args ...string) ([]jsonFinding, error) {
	t.Helper()
	out, err := lintSkills(t, append([]string{"-format", "json"}, args...)...)
	var rep struct {
		Findings []jsonFinding `json:"findings"`
	}
	if jerr := json.Unmarshal([]byte(out), &rep); jerr != nil {
		t.Fatalf("decode the JSON report (run error %v): %v\n%s", err, jerr, out)
	}
	return rep.Findings, err
}

type jsonFinding struct {
	RuleID     string `json:"ruleId"`
	Severity   string `json:"severity"`
	Path       string `json:"path"`
	Line       *int   `json:"line"`
	Message    string `json:"message"`
	Suppressed *struct {
		Reason string `json:"reason"`
	} `json:"suppressed"`
}

func ruleIDs(fs []jsonFinding) []string {
	out := []string{}
	for _, f := range fs {
		out = append(out, f.RuleID)
	}
	slices.Sort(out)
	return out
}

// TestSkillsLint_EachRuleFixturesPassAndFail: the passing fixtures yield no
// finding; each warning fixture yields its warning and passes; each
// failing fixture yields its rule and fails the run; and together the
// fixtures exercise every rule.
func TestSkillsLint_EachRuleFixturesPassAndFail(t *testing.T) {
	tests := []struct {
		dir      string
		config   string
		want     []string
		wantFail bool
	}{
		{dir: "pass"},
		{dir: "warn/unknown-field", want: []string{skilllint.RuleUnknownField}},
		{dir: "warn/name-description-budget", want: []string{skilllint.RuleNameDescriptionBudget}},
		{dir: "warn/body-lines", want: []string{skilllint.RuleBodyLines}},
		{dir: "warn/body-tokens", want: []string{skilllint.RuleBodyTokens}},
		{dir: "fail/frontmatter-missing", want: []string{skilllint.RuleFrontmatter}, wantFail: true},
		{dir: "fail/frontmatter-unclosed", want: []string{skilllint.RuleFrontmatter}, wantFail: true},
		{dir: "fail/frontmatter-yaml", want: []string{skilllint.RuleFrontmatter}, wantFail: true},
		{dir: "fail/frontmatter-type", want: []string{skilllint.RuleFrontmatter}, wantFail: true},
		{dir: "fail/name-missing", want: []string{skilllint.RuleName}, wantFail: true},
		{dir: "fail/name-characters", want: []string{skilllint.RuleName}, wantFail: true},
		{dir: "fail/name-length", want: []string{skilllint.RuleName}, wantFail: true},
		{dir: "fail/name-directory", want: []string{skilllint.RuleNameDirectory}, wantFail: true},
		{dir: "fail/description-missing", want: []string{skilllint.RuleDescription}, wantFail: true},
		{dir: "fail/description-length", want: []string{skilllint.RuleNameDescriptionBudget, skilllint.RuleDescription}, wantFail: true},
		{dir: "fail/compatibility-length", want: []string{skilllint.RuleCompatibility}, wantFail: true},
		{dir: "fail/metadata-not-strings", want: []string{skilllint.RuleMetadata, skilllint.RuleMetadata}, wantFail: true},
		{dir: "fail/link-absolute", want: []string{skilllint.RuleLinkAbsolute, skilllint.RuleLinkAbsolute}, wantFail: true},
		{dir: "fail/link-parent", want: []string{skilllint.RuleLinkParent, skilllint.RuleLinkParent}, wantFail: true},
		{dir: "fail/link-missing", want: []string{skilllint.RuleLinkMissing}, wantFail: true},
		{dir: "fail/symlink-escape", want: []string{skilllint.RuleLinkSymlink}, wantFail: true},
		{dir: "fail/link-through-symlink", want: []string{skilllint.RuleLinkSymlink, skilllint.RuleLinkSymlink}, wantFail: true},
		{dir: "set-over-budget/skills", config: "set-over-budget/.narvi/skill-lint.json", want: []string{skilllint.RuleSetBudget}, wantFail: true},
		{dir: "warn/procedure-check", want: []string{skilllint.RuleProcedureCheck}},
		{dir: "warn/procedure-command", want: []string{skilllint.RuleProcedureCommand}},
		{dir: "warn/procedure-recovery", want: []string{skilllint.RuleProcedureRecovery}},
		{dir: "warn/procedure-vague-fix", want: []string{skilllint.RuleProcedureVagueFix}},
		{dir: "fail/contract-invalid", want: []string{skilllint.RuleContractInvalid}, wantFail: true},
		{dir: "strict", config: "config/strict.json", want: []string{
			skilllint.RuleContractMissing, skilllint.RuleProcedureCheck, skilllint.RuleProcedureCommand,
			skilllint.RuleProcedureRecovery, skilllint.RuleProcedureVagueFix,
		}, wantFail: true},
		{dir: "pass", config: "config/strict-unknown.json", want: []string{skilllint.RuleStrictSkills}},
	}
	exercised := map[string]bool{}
	for _, tc := range tests {
		t.Run(tc.dir, func(t *testing.T) {
			args := []string{filepath.Join(fixtures, tc.dir)}
			if tc.config != "" {
				args = append([]string{"-config", filepath.Join(fixtures, tc.config)}, args...)
			}
			got, err := jsonFindings(t, args...)
			if ids := ruleIDs(got); !slices.Equal(ids, tc.want) {
				t.Errorf("rules = %v, want %v\n%+v", ids, tc.want, got)
			}
			if failed := err != nil; failed != tc.wantFail {
				t.Errorf("run error = %v, want failed=%v", err, tc.wantFail)
			}
			for _, f := range got {
				exercised[f.RuleID] = true
			}
		})
	}
	for _, r := range skilllint.Rules() {
		if !exercised[r.ID] {
			t.Errorf("no fixture exercises rule %s", r.ID)
		}
	}
}

// TestSkillsLint_SetOverBudgetFailsWhileEachSkillPassesAlone: the set
// budget counts the skills linted together. It reads the budget from the
// default configuration file, .narvi/skill-lint.json in the working
// directory, here 120 estimated tokens.
func TestSkillsLint_SetOverBudgetFailsWhileEachSkillPassesAlone(t *testing.T) {
	t.Chdir(filepath.Join(fixtures, "set-over-budget"))
	for _, name := range []string{"alpha", "beta", "gamma"} {
		got, err := jsonFindings(t, filepath.Join("skills", name))
		if err != nil || len(got) != 0 {
			t.Errorf("%s alone: error %v, findings %+v; want a clean pass", name, err, got)
		}
	}
	got, err := jsonFindings(t, "skills")
	if err == nil {
		t.Error("the set over its budget passed")
	}
	if ids := ruleIDs(got); !slices.Equal(ids, []string{skilllint.RuleSetBudget}) {
		t.Fatalf("rules = %v, want only %s", ids, skilllint.RuleSetBudget)
	}
	if f := got[0]; f.Severity != "error" || f.Line != nil || f.Path != "skills/alpha/SKILL.md" ||
		!strings.Contains(f.Message, "132 estimated tokens") || !strings.Contains(f.Message, "set budget of 120") {
		t.Errorf("finding = %+v", f)
	}
	// Listed one by one, the same skills are the same set.
	if _, err := jsonFindings(t, "skills/alpha", "skills/beta", "skills/gamma"); err == nil {
		t.Error("the same set named skill by skill passed")
	}
}

// TestSkillsLint_SymlinkLeavingTheDirectoryFails: a symlink that leaves its
// skill's directory fails the run whether the body links through it or
// not, and symlinks that stay inside pass.
func TestSkillsLint_SymlinkLeavingTheDirectoryFails(t *testing.T) {
	for _, p := range []string{
		"fail/symlink-escape/symlink-escape/notes.md",
		"fail/link-through-symlink/link-through-symlink/shared",
		"pass/full-fields/latest.md",
		"pass/full-fields/refs",
	} {
		info, err := os.Lstat(filepath.Join(fixtures, p))
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatalf("fixture %s is not a symlink (%v): check it out with symlinks", p, err)
		}
	}
	tests := []struct {
		dir  string
		want []string // finding paths, relative to the fixtures
	}{
		{dir: "fail/symlink-escape", want: []string{"fail/symlink-escape/symlink-escape/notes.md"}},
		{dir: "fail/link-through-symlink", want: []string{
			"fail/link-through-symlink/link-through-symlink/SKILL.md",
			"fail/link-through-symlink/link-through-symlink/shared",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.dir, func(t *testing.T) {
			got, err := jsonFindings(t, filepath.Join(fixtures, tc.dir))
			if err == nil {
				t.Error("a symlink leaving the directory passed")
			}
			var paths []string
			for _, f := range got {
				if f.RuleID != skilllint.RuleLinkSymlink || f.Severity != "error" {
					t.Errorf("finding %+v, want %s errors only", f, skilllint.RuleLinkSymlink)
				}
				paths = append(paths, strings.TrimPrefix(f.Path, fixtures+"/"))
			}
			if !slices.Equal(paths, tc.want) {
				t.Errorf("paths = %v, want %v", paths, tc.want)
			}
		})
	}
	if got, err := jsonFindings(t, filepath.Join(fixtures, "pass")); err != nil || len(got) != 0 {
		t.Errorf("symlinks staying inside: error %v, findings %+v", err, got)
	}
}

// allFixtures is every fixture directory, linted together: under
// config/all-fixtures.json, which lowers the set budget to 500, disables
// links/missing and lints the strict fixtures under the strict profile,
// naming one skill no fixture holds, findings of every rule, a suppressed
// one included.
func allFixtures() []string {
	var out []string
	for _, d := range []string{"pass", "warn", "fail", "set-over-budget/skills", "strict"} {
		out = append(out, filepath.Join(fixtures, d))
	}
	return out
}

// TestSkillsLint_TwoRunsPrintIdenticalBytes: the same files print the same
// bytes in every format, whatever order the paths are given in, and name
// no absolute path.
func TestSkillsLint_TwoRunsPrintIdenticalBytes(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(fixtures, "config", "all-fixtures.json")
	paths := allFixtures()
	reversed := slices.Clone(paths)
	slices.Reverse(reversed)
	for _, format := range []string{"text", "json", "sarif"} {
		t.Run(format, func(t *testing.T) {
			first, err1 := lintSkills(t, append([]string{"-config", cfg, "-format", format}, paths...)...)
			second, err2 := lintSkills(t, append([]string{"-config", cfg, "-format", format}, paths...)...)
			if err1 == nil || err2 == nil || err1.Error() != err2.Error() {
				t.Errorf("run errors %v and %v, want the same failure twice", err1, err2)
			}
			if first != second {
				t.Error("two runs printed different bytes")
			}
			if third, _ := lintSkills(t, append([]string{"-config", cfg, "-format", format}, reversed...)...); third != first {
				t.Error("the paths' order changed the output")
			}
			if strings.Contains(first, cwd) {
				t.Error("the output names an absolute path")
			}
			mark := map[string]string{"text": "suppressed error", "json": `"suppressed": {`, "sarif": `"justification"`}[format]
			if !strings.Contains(first, mark) || !strings.Contains(first, skilllint.RuleSetBudget) {
				t.Error("the run does not exercise a suppressed finding and the set budget")
			}
		})
	}
}

// skillLintReportSchema compiles SkillLintReport as /contracts publishes it
// (§46.9), from the copy the binary embeds.
func skillLintReportSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	raw, err := contracts.FS.ReadFile("rest/v1/dtos.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var probe struct {
		ID string `json:"$id"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(probe.ID, doc); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(probe.ID + "#/$defs/SkillLintReport")
	if err != nil {
		t.Fatal(err)
	}
	return sch
}

// TestSkillsLint_JSONMatchesPublishedSchema: the JSON report validates
// against /contracts' SkillLintReport, with findings of every rule, a
// suppressed one, findings with and without a line, and with none.
func TestSkillsLint_JSONMatchesPublishedSchema(t *testing.T) {
	sch := skillLintReportSchema(t)
	cfg := filepath.Join(fixtures, "config", "all-fixtures.json")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"every fixture", append([]string{"-config", cfg}, allFixtures()...)},
		{"no finding", []string{filepath.Join(fixtures, "pass")}},
		{"no skill", []string{filepath.Join(fixtures, "config")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := lintSkills(t, append([]string{"-format", "json"}, tc.args...)...)
			inst, err := jsonschema.UnmarshalJSON(strings.NewReader(out))
			if err != nil {
				t.Fatalf("decode: %v\n%s", err, out)
			}
			if err := sch.Validate(inst); err != nil {
				t.Errorf("the report does not match the published SkillLintReport: %v", err)
			}
		})
	}
}

// TestSkillsLint_SuppressedFindingIsReportedInEveryFormat: a rule disabled
// with a written reason does not fail the run, and its finding stays in
// every format with the reason.
func TestSkillsLint_SuppressedFindingIsReportedInEveryFormat(t *testing.T) {
	cfg := filepath.Join(fixtures, "config", "disable-links-missing.json")
	dir := filepath.Join(fixtures, "fail", "link-missing")
	const reason = "the guide is generated before the skill is delivered"

	text, err := lintSkills(t, "-config", cfg, dir)
	if err != nil {
		t.Fatalf("a suppressed error failed the run: %v", err)
	}
	if !strings.Contains(text, "suppressed error links/missing") || !strings.Contains(text, "(disabled: "+reason+")") || !strings.Contains(text, "0 errors, 0 warnings, 1 suppressed") {
		t.Errorf("text report:\n%s", text)
	}

	got, err := jsonFindings(t, "-config", cfg, dir)
	if err != nil {
		t.Errorf("a suppressed error failed the JSON run: %v", err)
	}
	if len(got) != 1 || got[0].RuleID != skilllint.RuleLinkMissing || got[0].Severity != "error" ||
		got[0].Suppressed == nil || got[0].Suppressed.Reason != reason || strings.Contains(got[0].Message, reason) {
		t.Errorf("JSON findings = %+v, want the missing link as an error, its reason in suppressed.reason", got)
	}
	unsuppressed, err := jsonFindings(t, dir)
	if err == nil || len(unsuppressed) != 1 || unsuppressed[0].Suppressed != nil {
		t.Errorf("with nothing disabled: error %v, findings %+v; want a failed run and no suppressed field", err, unsuppressed)
	}

	out, _ := lintSkills(t, "-config", cfg, "-format", "sarif", dir)
	var log sarifLog
	if err := json.Unmarshal([]byte(out), &log); err != nil {
		t.Fatal(err)
	}
	res := log.Runs[0].Results
	if len(res) != 1 || res[0].Level != "error" || len(res[0].Suppressions) != 1 ||
		res[0].Suppressions[0] != (sarifSuppression{Kind: "external", Justification: reason}) {
		t.Errorf("SARIF results = %+v, want one error result with an external suppression", res)
	}
}

// The SARIF 2.1.0 objects this report uses, and the properties the
// standard defines for each that it sets: the schema is closed
// (additionalProperties false) on each of them.
var sarifProperties = map[string][]string{
	"log":                 {"$schema", "version", "runs"},
	"run":                 {"tool", "results"},
	"tool":                {"driver"},
	"toolComponent":       {"name", "informationUri", "rules"},
	"reportingDescriptor": {"id", "shortDescription", "defaultConfiguration"},
	"message":             {"text"},
	"configuration":       {"level"},
	"result":              {"ruleId", "ruleIndex", "level", "message", "locations", "suppressions"},
	"location":            {"physicalLocation"},
	"physicalLocation":    {"artifactLocation", "region"},
	"artifactLocation":    {"uri", "uriBaseId"},
	"region":              {"startLine"},
	"suppression":         {"kind", "justification"},
}

// TestSkillsLint_SARIFHoldsTheRequiredStructure checks the SARIF report
// against SARIF 2.1.0's required structure: the official schema is not
// vendored, since the OASIS terms it is published under are not an
// open-source licence this repository can take it under. Every object
// holds only properties the standard defines for it, and holds those the
// standard requires: the log's version and runs, the driver's name, a
// rule's id, a result's message; a level is one of the standard's four; a
// result's ruleIndex points at its rule; a location names a relative URI
// and, when it has one, a line from 1.
func TestSkillsLint_SARIFHoldsTheRequiredStructure(t *testing.T) {
	cfg := filepath.Join(fixtures, "config", "all-fixtures.json")
	out, _ := lintSkills(t, append([]string{"-config", cfg, "-format", "sarif"}, allFixtures()...)...)
	var log map[string]any
	if err := json.Unmarshal([]byte(out), &log); err != nil {
		t.Fatal(err)
	}
	check := func(kind string, v any, required ...string) map[string]any {
		t.Helper()
		obj, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("a %s is %T, not an object", kind, v)
		}
		for k := range obj {
			if !slices.Contains(sarifProperties[kind], k) {
				t.Errorf("a %s holds %q, a property this report does not expect", kind, k)
			}
		}
		for _, k := range required {
			if _, ok := obj[k]; !ok {
				t.Errorf("a %s lacks %q", kind, k)
			}
		}
		return obj
	}
	levels := []any{"none", "note", "warning", "error"}

	log = check("log", log, "$schema", "version", "runs")
	if log["version"] != "2.1.0" || log["$schema"] != "https://docs.oasis-open.org/sarif/sarif/v2.1.0/errata01/os/schemas/sarif-schema-2.1.0.json" {
		t.Errorf("version %v, $schema %v", log["version"], log["$schema"])
	}
	runs := log["runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("%d runs, want 1", len(runs))
	}
	r := check("run", runs[0], "tool", "results")
	driver := check("toolComponent", check("tool", r["tool"], "driver")["driver"], "name", "rules")
	if name, _ := driver["name"].(string); name == "" {
		t.Error("the driver has no name")
	}
	var ids []string
	for _, rv := range driver["rules"].([]any) {
		rule := check("reportingDescriptor", rv, "id", "shortDescription", "defaultConfiguration")
		ids = append(ids, rule["id"].(string))
		if text, _ := check("message", rule["shortDescription"], "text")["text"].(string); text == "" {
			t.Errorf("rule %v has no description", rule["id"])
		}
		if lvl := check("configuration", rule["defaultConfiguration"], "level")["level"]; !slices.Contains(levels, lvl) {
			t.Errorf("rule %v's level is %v", rule["id"], lvl)
		}
	}
	if len(ids) != len(skilllint.Rules()) {
		t.Errorf("%d rules in the driver, want %d", len(ids), len(skilllint.Rules()))
	}
	results := r["results"].([]any)
	if len(results) == 0 {
		t.Fatal("no result")
	}
	suppressed, withLine, withoutLine := 0, 0, 0
	for _, rv := range results {
		res := check("result", rv, "ruleId", "ruleIndex", "level", "message", "locations", "suppressions")
		idx := int(res["ruleIndex"].(float64))
		if idx < 0 || idx >= len(ids) || ids[idx] != res["ruleId"] {
			t.Errorf("result %v: ruleIndex %d does not point at its rule", res["ruleId"], idx)
		}
		if !slices.Contains(levels, res["level"]) {
			t.Errorf("result %v: level %v", res["ruleId"], res["level"])
		}
		if text, _ := check("message", res["message"], "text")["text"].(string); text == "" {
			t.Errorf("result %v has no message", res["ruleId"])
		}
		locs := res["locations"].([]any)
		if len(locs) != 1 {
			t.Fatalf("result %v has %d locations, want 1", res["ruleId"], len(locs))
		}
		phys := check("physicalLocation", check("location", locs[0], "physicalLocation")["physicalLocation"], "artifactLocation")
		uri, _ := check("artifactLocation", phys["artifactLocation"], "uri")["uri"].(string)
		if uri == "" || strings.HasPrefix(uri, "/") || strings.Contains(uri, "://") {
			t.Errorf("result %v: uri %q is not a relative reference", res["ruleId"], uri)
		}
		if region, ok := phys["region"]; ok {
			withLine++
			if line := check("region", region, "startLine")["startLine"].(float64); line < 1 {
				t.Errorf("result %v: startLine %v", res["ruleId"], line)
			}
		} else {
			withoutLine++
		}
		for _, sv := range res["suppressions"].([]any) {
			s := check("suppression", sv, "kind", "justification")
			if s["kind"] != "external" && s["kind"] != "inSource" || s["justification"] == "" {
				t.Errorf("result %v: suppression %v", res["ruleId"], s)
			}
			suppressed++
		}
	}
	if suppressed == 0 || withLine == 0 || withoutLine == 0 {
		t.Errorf("%d suppressed, %d with a line, %d without: the run does not exercise every shape", suppressed, withLine, withoutLine)
	}
}

func TestSkillsLint_Refuses(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "skills with no verb", args: []string{"skills"}, wantErr: "usage"},
		{name: "an unknown verb", args: []string{"skills", "fix", "."}, wantErr: "usage"},
		{name: "no path", args: []string{"skills", "lint"}, wantErr: "usage"},
		{name: "an unknown format", args: []string{"skills", "lint", "-format", "xml", fixtures}, wantErr: "unknown format"},
		{name: "a configuration that is missing", args: []string{"skills", "lint", "-config", "nope.json", fixtures}, wantErr: "read configuration"},
		{name: "a rule disabled with no reason", args: []string{"skills", "lint", "-config", filepath.Join(fixtures, "config", "empty-reason.json"), fixtures}, wantErr: "no written reason"},
		{name: "an unknown key", args: []string{"skills", "lint", "-config", filepath.Join(fixtures, "config", "unknown-key.json"), fixtures}, wantErr: "unknown field"},
		{name: "the set budget disabled", args: []string{"skills", "lint", "-config", filepath.Join(fixtures, "config", "disable-set.json"), fixtures}, wantErr: "cannot be disabled"},
		{name: "a strict skill that is no name", args: []string{"skills", "lint", "-config", filepath.Join(fixtures, "config", "strict-invalid-name.json"), fixtures}, wantErr: "no skill's name"},
		{name: "a path outside the working directory", args: []string{"skills", "lint", "../.."}, wantErr: "outside the working directory"},
		{name: "a path that does not exist", args: []string{"skills", "lint", "nope"}, wantErr: "no such file"},
		{name: "a file, not a directory", args: []string{"skills", "lint", "main.go"}, wantErr: "not a directory"},
		{name: "a symlinked root", args: []string{"skills", "lint", filepath.Join(fixtures, "pass", "full-fields", "refs")}, wantErr: "is a symlink"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout bytes.Buffer
			err := run(tc.args, &stdout, io.Discard)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("run error = %v, want one containing %q", err, tc.wantErr)
			}
			if stdout.Len() != 0 {
				t.Errorf("a refused run printed:\n%s", stdout.String())
			}
		})
	}
}

// TestSkillsLint_AbsolutePathInsideTheWorkingDirectory is named relative
// to it, so the report is the one the relative path prints.
func TestSkillsLint_AbsolutePathInsideTheWorkingDirectory(t *testing.T) {
	abs, err := filepath.Abs(filepath.Join(fixtures, "fail", "link-missing"))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := lintSkills(t, abs)
	b, _ := lintSkills(t, filepath.Join(fixtures, "fail", "link-missing"))
	if a != b || strings.Contains(a, abs) {
		t.Errorf("absolute path printed\n%s\nrelative path printed\n%s", a, b)
	}
}

// TestSkillsLint_StrictProfile lints the strict fixtures under the
// configuration that names them strict, then under none: each finding's
// rule and severity per profile (§46.3), a strict skill with no contract
// and a "try again" among them.
func TestSkillsLint_StrictProfile(t *testing.T) {
	dir := filepath.Join(fixtures, "strict")
	type want struct{ rule, severity string }
	strict := map[string][]want{
		"strict-pass":        nil,
		"strict-no-contract": {{skilllint.RuleContractMissing, "error"}},
		"strict-try-again":   {{skilllint.RuleProcedureVagueFix, "error"}},
		"strict-no-check":    {{skilllint.RuleProcedureCheck, "error"}},
		"strict-no-command":  {{skilllint.RuleProcedureCommand, "warning"}},
		"strict-no-recovery": {{skilllint.RuleProcedureRecovery, "error"}},
	}
	byDefault := map[string][]want{
		"strict-pass":        nil,
		"strict-no-contract": nil,
		"strict-try-again":   {{skilllint.RuleProcedureVagueFix, "warning"}},
		"strict-no-check":    {{skilllint.RuleProcedureCheck, "warning"}},
		"strict-no-command":  {{skilllint.RuleProcedureCommand, "warning"}},
		"strict-no-recovery": {{skilllint.RuleProcedureRecovery, "warning"}},
	}
	for _, profile := range []struct {
		name     string
		args     []string
		want     map[string][]want
		wantFail bool
	}{
		{"strict", []string{"-config", filepath.Join(fixtures, "config", "strict.json"), dir}, strict, true},
		{"default", []string{dir}, byDefault, false},
	} {
		t.Run(profile.name, func(t *testing.T) {
			got, err := jsonFindings(t, profile.args...)
			if (err != nil) != profile.wantFail {
				t.Errorf("run error = %v, want failed=%v", err, profile.wantFail)
			}
			bySkill := map[string][]want{}
			for _, f := range got {
				rel := strings.TrimPrefix(f.Path, dir+"/")
				skill, _, _ := strings.Cut(rel, "/")
				bySkill[skill] = append(bySkill[skill], want{f.RuleID, f.Severity})
			}
			for skill, w := range profile.want {
				if !slices.Equal(bySkill[skill], w) {
					t.Errorf("%s: findings %v, want %v", skill, bySkill[skill], w)
				}
			}
			if len(bySkill) > len(profile.want) {
				t.Errorf("findings on skills the test does not name: %v", bySkill)
			}
		})
	}
}

// skillContractSchema compiles /contracts' SkillContract from the copy the
// binary embeds.
func skillContractSchema(t *testing.T) (*jsonschema.Schema, map[string]any) {
	t.Helper()
	raw, err := contracts.FS.ReadFile("rest/v1/dtos.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		ID   string                    `json:"$id"`
		Defs map[string]map[string]any `json:"$defs"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(doc.ID, inst); err != nil {
		t.Fatal(err)
	}
	sch, err := c.Compile(doc.ID + "#/$defs/SkillContract")
	if err != nil {
		t.Fatal(err)
	}
	return sch, doc.Defs["SkillContract"]
}

// TestSkillsLint_ContractMatchesPublishedSchema: the linter reads a
// skill's contract by the rules /contracts publishes as SkillContract
// (§46.9). Its patterns are the schema's, every contract the schema
// refuses the linter refuses, and the linter refuses beyond it only what
// the schema's keywords cannot say.
func TestSkillsLint_ContractMatchesPublishedSchema(t *testing.T) {
	sch, def := skillContractSchema(t)
	props := def["properties"].(map[string]any)
	pattern := func(field string) string {
		return props[field].(map[string]any)["items"].(map[string]any)["pattern"].(string)
	}
	if pattern("requires") != skilllint.ContractToolPattern || pattern("forbids") != skilllint.ContractToolPattern {
		t.Errorf("tool patterns %q and %q, the linter's %q", pattern("requires"), pattern("forbids"), skilllint.ContractToolPattern)
	}
	if pattern("outputs") != skilllint.ContractOutputPattern {
		t.Errorf("output pattern %q, the linter's %q", pattern("outputs"), skilllint.ContractOutputPattern)
	}
	if len(props) != 3 || def["additionalProperties"] != false {
		t.Errorf("SkillContract has %d properties and additionalProperties %v; the linter reads exactly outputs, requires and forbids", len(props), def["additionalProperties"])
	}

	tests := []struct {
		name, doc string
		schema    bool // the schema accepts it
		linter    bool // the linter accepts it
	}{
		{"every list", `{"outputs": ["release-notes"], "requires": ["bash"], "forbids": ["write"]}`, true, true},
		{"one list", `{"forbids": ["mcp__linear__save_issue"]}`, true, true},
		{"a namespaced tool", `{"requires": ["github:create-pr", "server/tool.v2"]}`, true, true},
		{"an unknown field", `{"forbids": ["write"], "notes": "x"}`, false, false},
		{"free text as a tool", `{"forbids": ["no ticket outside the parent"]}`, false, false},
		{"an upper-case output", `{"outputs": ["Notes"]}`, false, false},
		{"a list that is null", `{"forbids": null}`, false, false},
		{"an item that is a number", `{"forbids": [1]}`, false, false},
		{"not an object", `["write"]`, false, false},
		// What the schema's keywords cannot say.
		{"an item twice", `{"forbids": ["write", "write"]}`, true, false},
		{"a tool required and forbidden", `{"requires": ["bash"], "forbids": ["bash"]}`, true, false},
		{"a contract declaring nothing", `{}`, true, false},
		{"a key twice", `{"forbids": ["write"], "forbids": []}`, true, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			inst, err := jsonschema.UnmarshalJSON(strings.NewReader(tc.doc))
			if err != nil {
				t.Fatal(err)
			}
			if got := sch.Validate(inst) == nil; got != tc.schema {
				t.Errorf("the schema accepts it: %v, want %v", got, tc.schema)
			}
			if _, err := skilllint.ParseContract([]byte(tc.doc)); (err == nil) != tc.linter {
				t.Errorf("the linter: %v, want accepted=%v", err, tc.linter)
			}
		})
	}

	// Every contract fixture the linter accepts, the schema accepts.
	err := filepath.WalkDir(fixtures, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.Name() != skilllint.ContractFile {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if _, lerr := skilllint.ParseContract(data); lerr == nil {
			inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
			if err != nil {
				return err
			}
			if err := sch.Validate(inst); err != nil {
				t.Errorf("%s: the linter accepts it and the schema refuses it: %v", p, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

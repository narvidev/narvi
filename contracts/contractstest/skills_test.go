package contractstest

import (
	"encoding/json"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
)

func TestSkillLintReportRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/SkillLintReport")

	t.Run("Findings", func(t *testing.T) {
		line := 3
		roundTrip(t, sch, restdtos.SkillLintReport{Findings: []restdtos.SkillLintFinding{
			{RuleId: "format/name-matches-directory", Severity: restdtos.SkillLintFindingSeverityError, Path: ".agents/skills/lint/SKILL.md", Line: &line, Message: `name "Lint" differs from its directory "lint"`},
			{RuleId: "links-inside-directory", Severity: restdtos.SkillLintFindingSeverityWarning, Path: ".agents/skills/lint/reference.md", Line: nil, Message: "the file is never linked from SKILL.md"},
		}})
	})
	t.Run("NoFinding", func(t *testing.T) {
		roundTrip(t, sch, restdtos.SkillLintReport{Findings: []restdtos.SkillLintFinding{}})
	})
	t.Run("Suppressed", func(t *testing.T) {
		roundTrip(t, sch, restdtos.SkillLintReport{Findings: []restdtos.SkillLintFinding{
			{RuleId: "links/missing", Severity: restdtos.SkillLintFindingSeverityError, Path: ".agents/skills/lint/SKILL.md", Message: `link "gen.md" names a file the skill's directory does not hold`,
				Suppressed: &restdtos.SkillLintFindingSuppressed{Reason: "gen.md is generated before the skill is delivered"}},
		}})
	})

	finding := func(edit string) string {
		f := map[string]any{"ruleId": "budget-body", "severity": "note", "path": "a/SKILL.md", "line": 1, "message": "m"}
		var patch map[string]any
		if err := json.Unmarshal([]byte(edit), &patch); err != nil {
			t.Fatal(err)
		}
		for k, v := range patch {
			f[k] = v
		}
		out, err := json.Marshal(map[string]any{"findings": []any{f}})
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	if err := validateJSON(t, sch, []byte(finding(`{}`))); err != nil {
		t.Fatalf("the unedited report is refused: %v", err)
	}
	for _, c := range []struct{ name, edit string }{
		{"a severity outside the enum", `{"severity":"fatal"}`},
		{"a path with a leading slash", `{"path":"/a/SKILL.md"}`},
		{"a path through ..", `{"path":"a/../../b"}`},
		{"line 0", `{"line":0}`},
		{"a rule id with a space", `{"ruleId":"body budget"}`},
		{"an empty message", `{"message":""}`},
		{"a suppression with no reason", `{"suppressed":{}}`},
		{"a suppression with an empty reason", `{"suppressed":{"reason":""}}`},
		{"a suppression with another key", `{"suppressed":{"reason":"r","by":"someone"}}`},
		{"a suppression that is a string", `{"suppressed":"r"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			payload := finding(c.edit)
			if err := validateJSON(t, sch, []byte(payload)); err == nil {
				t.Errorf("schema validation accepted %s", payload)
			}
		})
	}
}

func TestBenchReportRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/BenchReport")
	stamp := restdtos.BenchStamp{
		Prompts: "sha256:19dcd79e358a8c2fdd6b5a58239513d3ff17cd1d835916c1c95c27126f30477a", LightModel: "small", LightEffort: "default",
		DeepModel: "large", DeepEffort: "high", CounterReviewerModel: "none", RuntimeName: "opencode", RuntimeVersion: "1.2.3",
		ExtensionLockfile: "none", PolicyVersion: "",
	}
	roundTrip(t, sch, restdtos.BenchReport{Stamp: stamp, Cases: []restdtos.BenchCaseResult{
		{CaseId: "events-first-frame-wins", CaseHash: testSetHash, Depth: restdtos.BenchCaseResultDepthDeep, Outcome: restdtos.BenchCaseResultOutcomeAccepted,
			Defects: 2, Found: []string{"first-frame"}, Missed: []string{"replay-order"}, Findings: 3, MatchingFindings: 1},
		{CaseId: "clean-auth-user-created-audit", CaseHash: testSetHash, Depth: restdtos.BenchCaseResultDepthBlank, Clean: true,
			Outcome: restdtos.BenchCaseResultOutcomeNotRun, Found: []string{}, Missed: []string{}},
	}})

	// Each required stamp field left empty on its own is refused, as the
	// bench's own loader refuses it; policyVersion alone may be empty.
	report := func(field string, value any) []byte {
		raw, err := json.Marshal(stamp)
		if err != nil {
			t.Fatal(err)
		}
		var s map[string]any
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		s[field] = value
		data, err := json.Marshal(map[string]any{"stamp": s, "cases": []any{}})
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if err := validateJSON(t, sch, report("policyVersion", "")); err != nil {
		t.Errorf("an empty policyVersion is refused: %v", err)
	}
	required := benchStampRequired(t)
	if len(required) != 10 {
		t.Fatalf("BenchStamp requires %d fields, want 10: %v", len(required), required)
	}
	for _, field := range required {
		if field == "policyVersion" {
			continue
		}
		t.Run("empty "+field, func(t *testing.T) {
			if data := report(field, ""); validateJSON(t, sch, data) == nil {
				t.Errorf("schema validation accepted an empty %s: %s", field, data)
			}
		})
	}
}

// benchStampRequired is BenchStamp's required list, as published.
func benchStampRequired(t *testing.T) []string {
	t.Helper()
	def, _ := restDTOsDefs(t)["BenchStamp"].(map[string]any)
	list, _ := def["required"].([]any)
	out := make([]string, 0, len(list))
	for _, f := range list {
		s, ok := f.(string)
		if !ok {
			t.Fatalf("BenchStamp.required holds %v", f)
		}
		out = append(out, s)
	}
	return out
}

package contractstest

import (
	"encoding/json"
	"strings"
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

// TestBenchLiveRunRoundTrip: a live set's live block (§21.5, §46.6)
// round-trips, a run that did not stop included, and the schema refuses
// an amount not written with six decimals, a run id below one, another
// workflow, a short head, an unknown stop or reason, a case listed with
// no reason, and a field it does not define.
func TestBenchLiveRunRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/BenchLiveRun")
	note := "after its first model step, with no verdict posted: the event stream broke"
	block := restdtos.BenchLiveRun{
		RunId: 12345678901, RunAttempt: 2, Workflow: restdtos.BenchLiveRunWorkflowEvalLive, HeadSha: strings.Repeat("ab", 20),
		CeilingUSD: "10.000000", SpentUSD: "10.400000", SpentAfterStopUSD: "0.400000", Stopped: restdtos.BenchLiveRunStoppedCeiling,
		NotMeasured: []restdtos.BenchLiveRunNotMeasuredElem{
			{CaseId: "events-first-frame-wins", Reason: restdtos.BenchLiveRunNotMeasuredElemReasonCeiling},
			{CaseId: "plan-schema-gap", Reason: restdtos.BenchLiveRunNotMeasuredElemReasonNotReached},
			{CaseId: "sandbox-retry", Reason: restdtos.BenchLiveRunNotMeasuredElemReasonExecutorFailed, Note: &note},
		},
	}
	roundTrip(t, sch, block)
	notStopped := block
	notStopped.Stopped, notStopped.SpentUSD, notStopped.SpentAfterStopUSD = restdtos.BenchLiveRunStoppedBlank, "3.250000", "0.000000"
	notStopped.NotMeasured = []restdtos.BenchLiveRunNotMeasuredElem{}
	roundTrip(t, sch, notStopped)

	edited := func(field string, value any) []byte {
		raw, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if value == nil {
			delete(m, field)
		} else {
			m[field] = value
		}
		out, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, c := range []struct {
		name  string
		field string
		value any
	}{
		{"an amount with two decimals", "spentUSD", "10.40"},
		{"a negative amount", "spentAfterStopUSD", "-0.400000"},
		{"an amount as a number", "ceilingUSD", 10},
		{"run id zero", "runId", 0},
		{"attempt zero", "runAttempt", 0},
		{"another workflow", "workflow", "ci"},
		{"a short head", "headSha", "abc123"},
		{"an unknown stop", "stopped", "budget"},
		{"a reason outside the enum", "notMeasured", []any{map[string]any{"caseId": "a", "reason": "skipped"}}},
		{"a case with no reason", "notMeasured", []any{map[string]any{"caseId": "a"}}},
		{"a case id with a space", "notMeasured", []any{map[string]any{"caseId": "a case", "reason": "ceiling"}}},
		{"an empty note", "notMeasured", []any{map[string]any{"caseId": "a", "reason": "executor_failed", "note": ""}}},
		{"a note over 500 characters", "notMeasured", []any{map[string]any{"caseId": "a", "reason": "executor_failed", "note": strings.Repeat("é", 501)}}},
		{"a note that is not text", "notMeasured", []any{map[string]any{"caseId": "a", "reason": "executor_failed", "note": 7}}},
		{"another field", "costUSD", "1.000000"},
		{"no stopped", "stopped", nil},
		{"no notMeasured", "notMeasured", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			if data := edited(c.field, c.value); validateJSON(t, sch, data) == nil {
				t.Errorf("schema validation accepted %s", data)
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

// TestSkillContractRoundTrip: a skill's contract (§46.2), written by a
// repository beside its SKILL.md, round-trips, and the schema refuses a
// field it does not define and any string its patterns do not bind.
func TestSkillContractRoundTrip(t *testing.T) {
	sch := compileSchema(t, restDTOsSchemaPath, "#/$defs/SkillContract")
	roundTrip(t, sch, restdtos.SkillContract{
		Outputs:  []string{"release-notes", "changelog.entry"},
		Requires: []string{"bash", "mcp__linear__save_issue"},
		Forbids:  []string{"github_create_issue", "server/tool.v2", "github:create-pr"},
	})
	roundTrip(t, sch, restdtos.SkillContract{Forbids: []string{"write"}})

	for _, c := range []struct{ name, doc string }{
		{"free text as a tool", `{"forbids": ["no ticket outside the parent ticket"]}`},
		{"an empty tool name", `{"requires": [""]}`},
		{"a tool name of 129 characters", `{"requires": ["` + strings.Repeat("a", 129) + `"]}`},
		{"an upper-case output", `{"outputs": ["ReleaseNotes"]}`},
		{"an output with a space", `{"outputs": ["release notes"]}`},
		{"a list that is a string", `{"forbids": "write"}`},
		{"a list that is null", `{"forbids": null}`},
		{"an item that is a number", `{"forbids": [3]}`},
		{"a field it does not define", `{"forbids": ["write"], "notes": "x"}`},
		{"a skill named inside", `{"skill": "release-notes", "forbids": ["write"]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := validateJSON(t, sch, []byte(c.doc)); err == nil {
				t.Errorf("schema validation accepted %s", c.doc)
			}
		})
	}
	if err := validateJSON(t, sch, []byte(`{"requires": ["`+strings.Repeat("a", 128)+`"]}`)); err != nil {
		t.Errorf("a tool name of 128 characters is refused: %v", err)
	}
}

// TestSkillContractCarriesNoFreeText: every string a skill's contract
// holds is an identifier bound by a pattern (§46.2: a rule written as a
// contract rather than as prose), judged by the same walker as a turn's
// facts.
func TestSkillContractCarriesNoFreeText(t *testing.T) {
	w := newContentWalker(restDTOsDefs(t))
	w.walk(map[string]any{"$ref": "#/$defs/SkillContract"}, "#")
	for _, p := range w.problems {
		t.Errorf("SkillContract may carry free text at %s", p)
	}
	if !w.reached["SkillContract"] || w.strings != 3 {
		t.Errorf("the walk reached SkillContract %v and checked %d strings, want its 3 lists' items", w.reached["SkillContract"], w.strings)
	}
}

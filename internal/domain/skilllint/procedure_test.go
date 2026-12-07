package skilllint

import (
	"slices"
	"strings"
	"testing"
)

// md writes a body with ´ standing for a backtick, which a raw string
// cannot hold.
func md(s string) string { return strings.ReplaceAll(s, "´", "`") }

// goodSteps is a procedure every procedure rule passes.
var goodSteps = md(`1. Build the notes with ´make notes´.
   Check: ´notes.md´ exists.
2. Open the pull request with ´gh pr create´.
   Check: its checks start.
`)

// goodRecovery is a recovery section every rule passes.
var goodRecovery = md(`
## Error recovery

| Failure | Fix |
|---|---|
| ´make notes´ fails | Run ´make clean notes´. |
`)

// contractOK is a valid SKILL.contract.json.
const contractOK = `{"requires": ["bash"], "forbids": ["write"], "outputs": ["release-notes"]}`

// lintSkill lints the skill s/ok whose body is body, with a contract when
// contract is not empty, under the strict profile when strict.
func lintSkill(t *testing.T, body, contract string, strict bool) Report {
	t.Helper()
	files := []File{{Path: "s/ok/SKILL.md", Content: skillMD(valid("ok"), body)}}
	if contract != "" {
		files = append(files, File{Path: "s/ok/" + ContractFile, Content: []byte(contract)})
	}
	cfg := DefaultConfig()
	if strict {
		cfg.StrictSkills, cfg.Source = []string{"ok"}, ".narvi/skill-lint.json"
	}
	return lint(t, files, cfg)
}

// TestLint_SkillWithNoProcedureIsNotFlagged is an exit criterion of §46.3's
// procedure rules: a skill whose body holds no numbered list of at least
// two steps is exempt from every procedure rule, whatever else it holds,
// a vague fix in a troubleshooting section included, under either
// profile.
func TestLint_SkillWithNoProcedureIsNotFlagged(t *testing.T) {
	bodies := []struct{ name, body string }{
		{"prose", "Formats a changelog entry. Read the pull request, then write the entry.\n"},
		{"a bullet list of steps", "- Read the pull request.\n- Write the entry.\n"},
		{"a single numbered step", "1. Write the entry.\n"},
		{"a numbered list inside a fenced block", "```text\n1. not a step\n2. nor this\n```\n"},
		{"two one-step lists split by a heading", "1. Read.\n\n## Then\n\n2. Write.\n"},
		{"two one-step lists of different delimiters", "1. Read.\n2) Write.\n"},
		{"a number that does not open a list mid-paragraph", "The year was\n1999. A good year.\n2000. Another.\n"},
		{"numbers that do not open a list mid-paragraph, then one that does", "The year was\n1999. A good year.\n2000. Another.\n\n1. A single step.\n"},
		{"a vague fix with no procedure", "Writes the entry.\n\n## Troubleshooting\n\n- **it fails**: try again\n"},
		{"a recovery section and no procedure", "Writes the entry.\n\n## Error recovery\n\nNothing ever fails.\n"},
	}
	for _, tc := range bodies {
		t.Run(tc.name, func(t *testing.T) {
			if rep := lintSkill(t, tc.body, "", false); len(rep.Findings) != 0 {
				t.Errorf("default profile: %v", rep.Findings)
			}
			if rep := lintSkill(t, tc.body, contractOK, true); len(rep.Findings) != 0 {
				t.Errorf("strict profile: %v", rep.Findings)
			}
		})
	}
}

// TestLint_TryAgainIsRefused is an exit criterion of §46.3's procedure
// rules: a fix that says "try again", or one of its documented variants,
// and names no command is refused, in a table and in a list alike; a fix
// naming its command passes.
func TestLint_TryAgainIsRefused(t *testing.T) {
	tests := []struct {
		name    string
		fix     string
		refused bool
	}{
		{name: "try again", fix: "try again", refused: true},
		{name: "Try again.", fix: "Try again.", refused: true},
		{name: "in bold", fix: "**Try again**", refused: true},
		{name: "after a wait", fix: "Wait a minute, then try again.", refused: true},
		{name: "try it again", fix: "Try it again", refused: true},
		{name: "retry", fix: "Retry.", refused: true},
		{name: "re-run it", fix: "Re-run it.", refused: true},
		{name: "rerun it", fix: "rerun it", refused: true},
		{name: "run it again", fix: "Run it again", refused: true},
		{name: "check the logs", fix: "Check the logs.", refused: true},
		{name: "look at the log", fix: "Look at the log", refused: true},
		{name: "no fix at all", fix: "", refused: true},
		{name: "try again with a command", fix: md("Try again with ´make notes -B´.")},
		{name: "check the logs with a command", fix: md("Check the logs: ´gh run view --log-failed´.")},
		{name: "a concrete fix with no command", fix: "Ask the repository's owner for write access."},
		{name: "retrying is not retry", fix: "Retrying is pointless: the token expired."},
	}
	forms := []struct {
		name  string
		write func(fix string) string
	}{
		{"table", func(fix string) string {
			return "\n## Error recovery\n\n| Failure | Fix |\n|---|---|\n| the build fails | " + fix + " |\n"
		}},
		{"list", func(fix string) string { return "\n## Troubleshooting\n\n- **the build fails**: " + fix + "\n" }},
	}
	for _, form := range forms {
		for _, tc := range tests {
			t.Run(form.name+"/"+tc.name, func(t *testing.T) {
				for _, strict := range []bool{false, true} {
					rep := lintSkill(t, goodSteps+form.write(tc.fix), contractOK, strict)
					var want []string
					if tc.refused {
						want = []string{RuleProcedureVagueFix}
					}
					if got := rulesOf(rep.Findings); !slices.Equal(got, want) {
						t.Fatalf("strict=%v: rules = %v, want %v\n%v", strict, got, want, rep.Findings)
					}
					if tc.refused && rep.Failed() != strict {
						t.Errorf("strict=%v: failed = %v; a vague fix warns, and fails only under the strict profile", strict, rep.Failed())
					}
				}
			})
		}
	}
	// A fix whose command is a fenced block under its bullet passes.
	fenced := goodSteps + "\n## Troubleshooting\n\n- **the build fails**: clean, then try again:\n\n  ```sh\n  make clean notes\n  ```\n"
	if rep := lintSkill(t, fenced, contractOK, true); len(rep.Findings) != 0 {
		t.Errorf("a fix with a fenced command: %v", rep.Findings)
	}
}

// TestLint_StrictSkillWithNoContractFails is an exit criterion of §46.3's
// strict profile: a skill strictSkills names, with no SKILL.contract.json
// beside its SKILL.md, fails the run; the same skill under the default
// profile does not, and with a contract it passes.
func TestLint_StrictSkillWithNoContractFails(t *testing.T) {
	body := goodSteps + goodRecovery
	rep := lintSkill(t, body, "", true)
	want := []Finding{{Rule: RuleContractMissing, Severity: SeverityError, Path: "s/ok/SKILL.md",
		Message: "the skill is linted under the strict profile but has no SKILL.contract.json beside its SKILL.md: declare the outputs it must produce and the tools it requires or forbids"}}
	if !slices.Equal(rep.Findings, want) {
		t.Fatalf("findings =\n%#v\nwant\n%#v", rep.Findings, want)
	}
	if !rep.Failed() {
		t.Error("a strict skill with no contract passed")
	}
	if rep := lintSkill(t, body, "", false); len(rep.Findings) != 0 {
		t.Errorf("default profile, no contract: %v", rep.Findings)
	}
	if rep := lintSkill(t, body, contractOK, true); len(rep.Findings) != 0 {
		t.Errorf("strict profile with a contract: %v", rep.Findings)
	}
	// A contract anywhere but beside SKILL.md is not the skill's.
	files := []File{
		{Path: "s/ok/SKILL.md", Content: skillMD(valid("ok"), body)},
		{Path: "s/ok/references/" + ContractFile, Content: []byte(contractOK)},
	}
	strict := Config{SetBudget: DefaultSetBudget, StrictSkills: []string{"ok"}}
	if got := rulesOf(lint(t, files, strict).Findings); !slices.Equal(got, []string{RuleContractMissing}) {
		t.Errorf("a contract in a subdirectory: rules = %v, want %s", got, RuleContractMissing)
	}
}

// TestLint_SeverityPerProfile is §46.3's severity table: each procedure
// and contract rule's severity under the default and the strict profile,
// observed on a skill that breaks that rule alone, and as Rules() states
// it.
func TestLint_SeverityPerProfile(t *testing.T) {
	noCheck := md("1. Build with ´make notes´.\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n")
	noCommand := md("1. Decide whether the notes need a migration section.\n   Check: the decision is written down.\n2. Build with ´make notes´.\n   Check: ´notes.md´ exists.\n")
	vague := "\n## Error recovery\n\n- **the build fails**: try again\n"
	tests := []struct {
		rule              string
		body, contract    string
		byDefault, strict Severity // "" when the rule does not fire
	}{
		{RuleProcedureCheck, noCheck + goodRecovery, contractOK, SeverityWarning, SeverityError},
		{RuleProcedureCommand, noCommand + goodRecovery, contractOK, SeverityWarning, SeverityWarning},
		{RuleProcedureRecovery, goodSteps, contractOK, SeverityWarning, SeverityError},
		{RuleProcedureVagueFix, goodSteps + vague, contractOK, SeverityWarning, SeverityError},
		{RuleContractMissing, goodSteps + goodRecovery, "", "", SeverityError},
		{RuleContractInvalid, goodSteps + goodRecovery, `{"forbids": ["write"], "notes": "x"}`, SeverityError, SeverityError},
	}
	for _, tc := range tests {
		t.Run(tc.rule, func(t *testing.T) {
			for _, profile := range []struct {
				strict bool
				want   Severity
			}{{false, tc.byDefault}, {true, tc.strict}} {
				rep := lintSkill(t, tc.body, tc.contract, profile.strict)
				var got []Severity
				for _, f := range rep.Findings {
					if f.Rule != tc.rule {
						t.Errorf("strict=%v: unexpected finding %+v", profile.strict, f)
					}
					got = append(got, f.Severity)
				}
				var want []Severity
				if profile.want != "" {
					want = []Severity{profile.want}
				}
				if !slices.Equal(got, want) {
					t.Errorf("strict=%v: severities %v, want %v", profile.strict, got, want)
				}
				if rep.Failed() != (profile.want == SeverityError) {
					t.Errorf("strict=%v: failed = %v", profile.strict, rep.Failed())
				}
			}
			r, _ := lookupRule(tc.rule)
			if tc.byDefault != "" && r.Severity != tc.byDefault || r.StrictSeverity != tc.strict {
				t.Errorf("Rules() states %s as %s / %s, want %s / %s", tc.rule, r.Severity, r.StrictSeverity, tc.byDefault, tc.strict)
			}
		})
	}
}

// TestLint_Procedures holds how a procedure is read: what counts as a
// step, a Check: line and a command.
func TestLint_Procedures(t *testing.T) {
	tests := []struct {
		name  string
		steps string
		want  []string
		lines []int // the lines of the findings, the body starting on line 5
	}{
		{name: "a good procedure", steps: goodSteps},
		{name: "a check flush left, continuing the step", steps: md("1. Build with ´make notes´.\nCheck: ´notes.md´ exists.\n2. Open it with ´gh pr create´.\nCheck: its checks start.\n")},
		{name: "a check as a bullet", steps: md("1. Build with ´make notes´.\n   - Check: ´notes.md´ exists.\n2. Open it with ´gh pr create´.\n   * Check: its checks start.\n")},
		{name: "a check in bold", steps: md("1. Build with ´make notes´.\n\n   **Check:** ´notes.md´ exists.\n\n2. Open it with ´gh pr create´.\n\n   **Check:** its checks start.\n")},
		{name: "a check in italics", steps: md("1. Build with ´make notes´.\n   *Check:* ´notes.md´ exists.\n2. Open it with ´gh pr create´.\n   _Check:_ its checks start.\n")},
		{name: "a ) delimiter", steps: md("1) Build with ´make notes´.\n   Check: ´notes.md´ exists.\n2) Open it with ´gh pr create´.\n   Check: its checks start.\n")},
		{name: "numbered from 3", steps: md("3. Build with ´make notes´.\n   Check: ´notes.md´ exists.\n4. Open it with ´gh pr create´.\n   Check: its checks start.\n")},
		{name: "a step whose command is an indented fenced block", steps: md("1. Build the notes:\n\n   ```sh\n   make notes\n   ```\n\n   Check: ´notes.md´ exists.\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n")},
		{name: "a fenced block flush left, the list resuming after it", steps: md("1. Build the notes:\n\n```sh\nmake notes\n```\n\nCheck: ´notes.md´ exists.\n\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n")},
		{name: "a numbered list nested in a step is part of it", steps: md("1. Build the notes:\n   1. ´make clean´\n   2. ´make notes´\n   Check: ´notes.md´ exists.\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n")},
		{name: "a step with no check", steps: md("1. Build with ´make notes´.\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n"), want: []string{RuleProcedureCheck}, lines: []int{5}},
		{name: "Check: with nothing after it", steps: md("1. Build with ´make notes´.\n   Check:\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n"), want: []string{RuleProcedureCheck}, lines: []int{5}},
		{name: "a lower-case check", steps: md("1. Build with ´make notes´.\n   check: ´notes.md´ exists.\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n"), want: []string{RuleProcedureCheck}, lines: []int{5}},
		{name: "a check inside a fenced block", steps: md("1. Build:\n   ```sh\n   # Check: notes.md exists\n   make notes\n   ```\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n"), want: []string{RuleProcedureCheck}, lines: []int{5}},
		{name: "a check after a heading is not the step's", steps: md("1. Build with ´make notes´.\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n\n## Notes\n\nCheck: ´notes.md´ exists.\n"), want: []string{RuleProcedureCheck}, lines: []int{5}},
		{name: "a step with no command", steps: "1. Read the pull request.\n   Check: you know what changed.\n" + md("2. Build with ´make notes´.\n   Check: ´notes.md´ exists.\n"), want: []string{RuleProcedureCommand}, lines: []int{5}},
		{name: "a step with neither", steps: md("1. Build with ´make notes´.\n   Check: ´notes.md´ exists.\n2. Open the pull request.\n"), want: []string{RuleProcedureCheck, RuleProcedureCommand}, lines: []int{7, 7}},
		{name: "two procedures, the second lacking a check", steps: goodSteps + md("\nThen:\n\n1. Tag with ´git tag´.\n2. Push with ´git push --tags´.\n   Check: the tag is on the remote.\n"), want: []string{RuleProcedureCheck}, lines: []int{12}},
		{name: "a step of an empty item", steps: md("1.\n2. Open it with ´gh pr create´.\n   Check: its checks start.\n"), want: []string{RuleProcedureCheck, RuleProcedureCommand}, lines: []int{5, 5}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := lintSkill(t, tc.steps+goodRecovery, contractOK, false)
			if got := rulesOf(rep.Findings); !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v\n%v", got, tc.want, rep.Findings)
			}
			var lines []int
			for _, f := range rep.Findings {
				lines = append(lines, f.Line)
			}
			if !slices.Equal(lines, tc.lines) {
				t.Errorf("lines = %v, want %v\n%v", lines, tc.lines, rep.Findings)
			}
		})
	}
}

// TestLint_RecoverySection holds how a recovery section is found and what
// it must hold.
func TestLint_RecoverySection(t *testing.T) {
	entryList := md("- **the build fails**: run ´make clean notes´\n")
	entryTable := md("| Failure | Fix |\n|:--|--:|\n| the build fails | run ´make clean notes´ |\n")
	tests := []struct {
		name     string
		recovery string
		want     []string
		line     int // the first finding's line, the recovery starting on line 10
	}{
		{name: "an Error recovery table", recovery: "\n## Error recovery\n\n" + entryTable},
		{name: "a Troubleshooting list", recovery: "\n## Troubleshooting\n\n" + entryList},
		{name: "the title in any case", recovery: "\n### error RECOVERY\n\n" + entryList},
		{name: "closing hashes", recovery: "\n## Troubleshooting ##\n\n" + entryList},
		{name: "the colon inside the bold", recovery: md("\n## Troubleshooting\n\n- **the build fails:** run ´make clean notes´\n")},
		{name: "underscores for bold", recovery: md("\n## Troubleshooting\n\n* __the build fails__: run ´make clean notes´\n")},
		{name: "a third column", recovery: md("\n## Error recovery\n\n| Failure | Fix | Since |\n|---|---|---|\n| the build fails | ´make clean notes´ | 1.2 |\n")},
		{name: "a sub-heading inside the section", recovery: "\n## Troubleshooting\n\n### Builds\n\n" + entryList},
		{name: "a fix's command on its next line", recovery: md("\n## Troubleshooting\n\n- **the build fails**: clean first,\n  then run ´make notes´\n")},
		{name: "no recovery section", want: []string{RuleProcedureRecovery}, line: 5},
		{name: "another title", recovery: "\n## Recovery\n\n" + entryList, want: []string{RuleProcedureRecovery}, line: 5},
		{name: "a heading in a fenced block", recovery: "\n```md\n## Troubleshooting\n```\n\n" + entryList, want: []string{RuleProcedureRecovery}, line: 5},
		{name: "a section of prose", recovery: "\n## Troubleshooting\n\nIt rarely fails.\n", want: []string{RuleProcedureRecovery}, line: 10},
		{name: "entries under the next heading", recovery: "\n## Troubleshooting\n\n## Builds\n\n" + entryList, want: []string{RuleProcedureRecovery}, line: 10},
		{name: "another table header", recovery: "\n## Troubleshooting\n\n| Problem | Solution |\n|---|---|\n| it fails | try again |\n", want: []string{RuleProcedureRecovery}, line: 10},
		{name: "a bullet that is no entry", recovery: "\n## Troubleshooting\n\n- try again\n", want: []string{RuleProcedureRecovery}, line: 10},
		{name: "one vague entry of two", recovery: md("\n## Troubleshooting\n\n- **the build fails**: run ´make clean notes´\n- **the push fails**: re-run it\n"), want: []string{RuleProcedureVagueFix}, line: 13},
		{name: "a vague fix's next bullet is not its command", recovery: md("\n## Troubleshooting\n\n- **the build fails**: try again\n- See ´docs/build.md´.\n"), want: []string{RuleProcedureVagueFix}, line: 12},
		{name: "the next section's code is not the last fix's", recovery: md("\n## Troubleshooting\n\n- **the build fails**: try again\n\n## Notes\n\n´make notes´ is fast.\n"), want: []string{RuleProcedureVagueFix}, line: 12},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := lintSkill(t, goodSteps+tc.recovery, contractOK, false)
			if got := rulesOf(rep.Findings); !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v\n%v", got, tc.want, rep.Findings)
			}
			if tc.line != 0 && rep.Findings[0].Line != tc.line {
				t.Errorf("line = %d, want %d (%s)", rep.Findings[0].Line, tc.line, rep.Findings[0].Message)
			}
		})
	}
}

func TestLint_StrictMessageSaysSo(t *testing.T) {
	rep := lintSkill(t, goodSteps, contractOK, true)
	if len(rep.Findings) != 1 || !strings.HasSuffix(rep.Findings[0].Message, "(the skill is linted under the strict profile)") {
		t.Errorf("findings = %v, want the missing recovery saying the strict profile raised it", rep.Findings)
	}
	if rep := lintSkill(t, goodSteps, contractOK, false); strings.Contains(rep.Findings[0].Message, "strict") {
		t.Errorf("default profile message %q names the strict profile", rep.Findings[0].Message)
	}
}

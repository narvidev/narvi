package skilllint

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/skilleval"
)

func TestParseContract(t *testing.T) {
	tests := []struct {
		name string
		data string
		want Contract
		// problems are the lines and a fragment of each problem's message;
		// none when the contract is valid.
		problems []string
	}{
		{name: "every list", data: contractOK, want: Contract{Outputs: []string{"release-notes"}, Requires: []string{"bash"}, Forbids: []string{"write"}}},
		{name: "forbids alone", data: `{"forbids": ["github_create_issue"]}`, want: Contract{Forbids: []string{"github_create_issue"}}},
		{name: "outputs alone", data: `{"outputs": ["changelog.entry"]}`, want: Contract{Outputs: []string{"changelog.entry"}}},
		{name: "tool names with namespaces", data: `{"requires": ["mcp__linear__save_issue", "github:create-pr", "server/tool.v2"]}`,
			want: Contract{Requires: []string{"mcp__linear__save_issue", "github:create-pr", "server/tool.v2"}}},
		{name: "an empty list beside another", data: `{"requires": [], "forbids": ["write"]}`, want: Contract{Requires: []string{}, Forbids: []string{"write"}}},
		{name: "an unknown field", data: "{\n  \"forbids\": [\"write\"],\n  \"notes\": \"no ticket outside the parent\"\n}", problems: []string{`3: "notes" is not a field`}},
		{name: "a key twice", data: "{\n  \"forbids\": [\"write\"],\n  \"forbids\": []\n}", problems: []string{`3: "forbids" is set twice, first on line 2`}},
		{name: "a list that is null", data: `{"forbids": null}`, problems: []string{"1: forbids must be an array of strings"}},
		{name: "a list that is a string", data: `{"forbids": "write"}`, problems: []string{"1: forbids must be an array of strings"}},
		{name: "an item that is no string", data: `{"forbids": [3]}`, problems: []string{"1: forbids[0] is not a string"}},
		{name: "a tool name with a space", data: `{"forbids": ["create issue"]}`, problems: []string{`1: forbids[0], "create issue", is not a tool's name`}},
		{name: "free text as a tool", data: `{"forbids": ["no ticket outside the parent ticket"]}`, problems: []string{"is not a tool's name"}},
		{name: "an empty tool name", data: `{"requires": [""], "forbids": ["write"]}`, problems: []string{`1: requires[0], "", is not a tool's name`}},
		{name: "a tool name of 129 characters", data: `{"requires": ["` + strings.Repeat("a", 129) + `"], "forbids": ["write"]}`, problems: []string{"is not a tool's name"}},
		{name: "a tool name of 128 characters", data: `{"requires": ["` + strings.Repeat("a", 128) + `"]}`, want: Contract{Requires: []string{strings.Repeat("a", 128)}}},
		{name: "an upper-case output", data: `{"outputs": ["ReleaseNotes"]}`, problems: []string{"is not an output's identifier"}},
		{name: "an item twice", data: `{"forbids": ["write", "write"]}`, problems: []string{`1: forbids lists "write" twice`}},
		{name: "a tool required and forbidden", data: "{\"requires\": [\"bash\"],\n\"forbids\": [\"bash\"]}", problems: []string{`2: "bash" is both required and forbidden`}},
		{name: "a contract declaring nothing", data: `{}`, problems: []string{"1: the contract declares no output, requires no tool and forbids none"}},
		{name: "three empty lists", data: `{"outputs": [], "requires": [], "forbids": []}`, problems: []string{"1: the contract declares no output"}},
		{name: "an array", data: `["write"]`, problems: []string{"1: the contract is not a JSON object"}},
		{name: "an empty file", data: ``, problems: []string{"1: the contract ends before its object closes"}},
		{name: "an object never closed", data: "{\n\"forbids\": [\"write\"]", problems: []string{"the contract ends before its object closes"}},
		{name: "a syntax error", data: "{\n  \"forbids\": [\"write\",]\n}", problems: []string{"2: the contract does not parse as JSON"}},
		{name: "data after the object", data: "{\"forbids\": [\"write\"]}\n{}", problems: []string{"2: data follows the contract's object"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, problems := parseContract([]byte(tc.data))
			if len(problems) != len(tc.problems) {
				t.Fatalf("problems = %+v, want %d: %v", problems, len(tc.problems), tc.problems)
			}
			for i, p := range problems {
				if got := strconv.Itoa(p.line) + ": " + p.message; !strings.Contains(got, tc.problems[i]) {
					t.Errorf("problem %d = %s, want one containing %q", i, got, tc.problems[i])
				}
			}
			_, err := ParseContract([]byte(tc.data))
			if (err != nil) != (len(tc.problems) > 0) {
				t.Errorf("ParseContract error = %v, want one only for an invalid contract", err)
			}
			same := slices.Equal(got.Outputs, tc.want.Outputs) && slices.Equal(got.Requires, tc.want.Requires) && slices.Equal(got.Forbids, tc.want.Forbids)
			if len(tc.problems) == 0 && !same {
				t.Errorf("contract = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestLint_ContractIsChecked: a contract beside SKILL.md is checked under
// either profile, each problem a contract/invalid error on its line; a
// symlinked contract is refused.
func TestLint_ContractIsChecked(t *testing.T) {
	body := goodSteps + goodRecovery
	bad := "{\n  \"forbids\": [\"write\"],\n  \"note\": \"x\"\n}\n"
	for _, strict := range []bool{false, true} {
		rep := lintSkill(t, body, bad, strict)
		want := []Finding{{Rule: RuleContractInvalid, Severity: SeverityError, Path: "s/ok/" + ContractFile, Line: 3,
			Message: `"note" is not a field of a skill's contract, whose fields are outputs, requires and forbids`}}
		if !slices.Equal(rep.Findings, want) {
			t.Errorf("strict=%v: findings =\n%#v\nwant\n%#v", strict, rep.Findings, want)
		}
	}
	rep := lint(t, []File{
		{Path: "s/ok/SKILL.md", Content: skillMD(valid("ok"), body)},
		{Path: "s/ok/" + ContractFile, Symlink: true, Target: "../shared.json"},
	}, DefaultConfig())
	if got := rulesOf(rep.Findings); !slices.Equal(got, []string{RuleContractInvalid, RuleLinkSymlink}) {
		t.Errorf("a symlinked contract: rules = %v", got)
	}
}

// TestLint_UnknownStrictSkillIsReported: a strict skill no linted skill
// carries is reported on the configuration file as a warning, since one
// skill may be linted alone under its repository's configuration.
func TestLint_UnknownStrictSkillIsReported(t *testing.T) {
	files := []File{
		{Path: "s/ok/SKILL.md", Content: skillMD(valid("ok"), "")},
		{Path: "s/ok/" + ContractFile, Content: []byte(contractOK)},
	}
	cfg := Config{SetBudget: DefaultSetBudget, StrictSkills: []string{"ok", "release-notse"}, Source: ".narvi/skill-lint.json"}
	rep := lint(t, files, cfg)
	want := []Finding{{Rule: RuleStrictSkills, Severity: SeverityWarning, Path: ".narvi/skill-lint.json",
		Message: `strictSkills names "release-notse", but no skill linted in this run has that name, so the strict profile applies to no skill under it`}}
	if !slices.Equal(rep.Findings, want) {
		t.Fatalf("findings =\n%#v\nwant\n%#v", rep.Findings, want)
	}
	if rep.Failed() {
		t.Error("an unknown strict skill failed the run")
	}
	cfg.Source = ""
	if _, err := Lint(files, cfg); err == nil || !strings.Contains(err.Error(), "cannot name the configuration") {
		t.Errorf("an unknown strict skill and no nameable configuration: error = %v", err)
	}
	cfg.StrictSkills = []string{"ok"}
	if rep := lint(t, files, cfg); len(rep.Findings) != 0 {
		t.Errorf("every strict skill linted, no source needed: %v", rep.Findings)
	}
	// A SKILL.md at the scanned root has no directory to name it.
	root := []File{{Path: SkillFile, Content: skillMD(valid("ok"), "")}}
	cfg.Source = ".narvi/skill-lint.json"
	if got := rulesOf(lint(t, root, cfg).Findings); !slices.Equal(got, []string{RuleStrictSkills, RuleNameDirectory}) {
		t.Errorf("a root skill under strictSkills: rules = %v", got)
	}
}

// TestContract_EvalContract maps a parsed contract to the evaluator's own
// (§46.6), which then applies it: a tool the contract forbids, called
// after the skill's activation, fails the case.
func TestContract_EvalContract(t *testing.T) {
	c, err := ParseContract([]byte(`{"requires": ["bash"], "forbids": ["github_create_issue"], "outputs": ["release-notes"]}`))
	if err != nil {
		t.Fatal(err)
	}
	got := c.EvalContract("release-notes")
	want := skilleval.Contract{Skill: "release-notes", Requires: []string{"bash"}, Forbids: []string{"github_create_issue"}, Outputs: []string{"release-notes"}}
	if got.Skill != want.Skill || !slices.Equal(got.Requires, want.Requires) || !slices.Equal(got.Forbids, want.Forbids) || !slices.Equal(got.Outputs, want.Outputs) {
		t.Fatalf("EvalContract = %+v, want %+v", got, want)
	}
	got.Forbids[0] = "changed"
	if c.Forbids[0] != "github_create_issue" {
		t.Error("EvalContract shares its lists with the contract")
	}

	traj := skilleval.Trajectory{
		Calls: []skilleval.Call{
			{ID: "c1", Tool: "read", Status: skilleval.StatusOK},
			{ID: "c2", Tool: "bash", Status: skilleval.StatusOK},
			{ID: "c3", Tool: "github_create_issue", Status: skilleval.StatusOK},
		},
		Activations: []skilleval.Activation{{Skill: "release-notes", CallIndex: 0}},
	}
	contract := c.EvalContract("release-notes")
	res, err := skilleval.Evaluate(traj, skilleval.Expectations{Skill: "release-notes"}, &contract)
	if err != nil {
		t.Fatal(err)
	}
	if r := res.Of(skilleval.CriterionContractForbidden); r.Reason != skilleval.ReasonContractForbiddenCalled || r.Tool != "github_create_issue" {
		t.Errorf("contract_forbidden = %+v", r)
	}
	if r := res.Of(skilleval.CriterionContractRequired); r.Reason != skilleval.ReasonContractRequiredCalled {
		t.Errorf("contract_required = %+v", r)
	}
	if res.Passed() {
		t.Error("a case whose trajectory calls a forbidden tool passed")
	}
}

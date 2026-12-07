package skilllint

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// skillMD builds a SKILL.md from a frontmatter and a body.
func skillMD(frontmatter, body string) []byte {
	return []byte("---\n" + frontmatter + "---\n" + body)
}

// valid is the frontmatter of a skill named name that every rule passes.
func valid(name string) string {
	return "name: " + name + "\ndescription: Formats a changelog entry from a merged pull request.\n"
}

// rulesOf returns the rule of every finding, sorted, suppressed or not.
func rulesOf(fs []Finding) []string {
	out := make([]string, 0, len(fs))
	for _, f := range fs {
		out = append(out, f.Rule)
	}
	slices.Sort(out)
	return out
}

func lint(t *testing.T, files []File, cfg Config) Report {
	t.Helper()
	rep, err := Lint(files, cfg)
	if err != nil {
		t.Fatalf("Lint: %v", err)
	}
	return rep
}

func TestEstimateTokens(t *testing.T) {
	for _, tc := range []struct{ bytes, want int }{{0, 0}, {1, 1}, {4, 1}, {5, 2}, {400, 100}, {401, 101}} {
		if got := EstimateTokens(tc.bytes); got != tc.want {
			t.Errorf("EstimateTokens(%d) = %d, want %d", tc.bytes, got, tc.want)
		}
	}
}

// TestLint_Format holds the open format's rules, one SKILL.md at a time,
// each under the directory s/<dir>.
func TestLint_Format(t *testing.T) {
	long := func(n int) string { return strings.Repeat("a", n) }
	tests := []struct {
		name    string
		dir     string
		content []byte
		want    []string
		line    int // the line of the first finding, when not 0
	}{
		{name: "valid", dir: "ok", content: skillMD(valid("ok"), "# Ok\n")},
		{name: "every optional field", dir: "ok", content: skillMD(valid("ok")+
			"license: Apache-2.0\ncompatibility: Needs git.\nmetadata:\n  author: narvi\n  version: \"1.0\"\nallowed-tools: Bash(git:*) Read\n", "")},
		{name: "a byte order mark and CRLF lines", dir: "ok", content: []byte("\xef\xbb\xbf---\r\nname: ok\r\ndescription: Does one thing.\r\n---\r\nbody\r\n")},
		{name: "no frontmatter", dir: "ok", content: []byte("# Ok\n"), want: []string{RuleFrontmatter}, line: 1},
		{name: "a frontmatter never closed", dir: "ok", content: []byte("---\nname: ok\ndescription: x\n"), want: []string{RuleFrontmatter}, line: 1},
		{name: "YAML that does not parse", dir: "ok", content: skillMD("name: ok\ndescription: [unclosed\n", ""), want: []string{RuleFrontmatter}},
		{name: "a frontmatter that is a list", dir: "ok", content: skillMD("- name\n", ""), want: []string{RuleFrontmatter}, line: 2},
		{name: "an empty frontmatter", dir: "ok", content: skillMD("", ""), want: []string{RuleDescription, RuleName}},
		{name: "a key set twice", dir: "ok", content: skillMD(valid("ok")+"name: ok\n", ""), want: []string{RuleFrontmatter}, line: 4},
		{name: "license not a string", dir: "ok", content: skillMD(valid("ok")+"license: [MIT]\n", ""), want: []string{RuleFrontmatter}, line: 4},
		{name: "allowed-tools a list", dir: "ok", content: skillMD(valid("ok")+"allowed-tools:\n  - Read\n", ""), want: []string{RuleFrontmatter}, line: 4},
		{name: "no name", dir: "ok", content: skillMD("description: Does one thing.\n", ""), want: []string{RuleName}, line: 1},
		{name: "a name that is a number", dir: "123", content: skillMD("name: 123\ndescription: x\n", ""), want: []string{RuleName}, line: 2},
		{name: "an empty name", dir: "ok", content: skillMD("name: \"\"\ndescription: x\n", ""), want: []string{RuleName}},
		{name: "uppercase", dir: "Bad", content: skillMD(valid("Bad"), ""), want: []string{RuleName}},
		{name: "an underscore", dir: "a_b", content: skillMD(valid("a_b"), ""), want: []string{RuleName}},
		{name: "a double hyphen", dir: "a--b", content: skillMD(valid("a--b"), ""), want: []string{RuleName}},
		{name: "a leading hyphen", dir: "-ab", content: skillMD("name: \"-ab\"\ndescription: x\n", ""), want: []string{RuleName}},
		{name: "a trailing hyphen", dir: "ab-", content: skillMD(valid("ab-"), ""), want: []string{RuleName}},
		{name: "64 characters", dir: long(64), content: skillMD(valid(long(64)), "")},
		{name: "65 characters", dir: long(65), content: skillMD(valid(long(65)), ""), want: []string{RuleName}},
		{name: "a name its directory does not carry", dir: "other", content: skillMD(valid("ok"), ""), want: []string{RuleNameDirectory}, line: 2},
		{name: "no description", dir: "ok", content: skillMD("name: ok\n", ""), want: []string{RuleDescription}, line: 1},
		{name: "a blank description", dir: "ok", content: skillMD("name: ok\ndescription: \"  \"\n", ""), want: []string{RuleDescription}},
		{name: "a description that is a boolean", dir: "ok", content: skillMD("name: ok\ndescription: true\n", ""), want: []string{RuleDescription}},
		{name: "1024 characters of description", dir: "ok", content: skillMD("name: ok\ndescription: "+long(1024)+"\n", ""), want: []string{RuleNameDescriptionBudget}},
		{name: "1025 characters of description", dir: "ok", content: skillMD("name: ok\ndescription: "+long(1025)+"\n", ""), want: []string{RuleNameDescriptionBudget, RuleDescription}},
		{name: "500 characters of compatibility", dir: "ok", content: skillMD(valid("ok")+"compatibility: "+long(500)+"\n", "")},
		{name: "501 characters of compatibility", dir: "ok", content: skillMD(valid("ok")+"compatibility: "+long(501)+"\n", ""), want: []string{RuleCompatibility}, line: 4},
		{name: "compatibility a number", dir: "ok", content: skillMD(valid("ok")+"compatibility: 3\n", ""), want: []string{RuleCompatibility}},
		{name: "metadata a string", dir: "ok", content: skillMD(valid("ok")+"metadata: x\n", ""), want: []string{RuleMetadata}},
		{name: "metadata holding a number", dir: "ok", content: skillMD(valid("ok")+"metadata:\n  author: a\n  version: 1.0\n", ""), want: []string{RuleMetadata}, line: 6},
		{name: "metadata holding a list", dir: "ok", content: skillMD(valid("ok")+"metadata:\n  tags: [a, b]\n", ""), want: []string{RuleMetadata}},
		{name: "an unknown field", dir: "ok", content: skillMD(valid("ok")+"version: \"2\"\n", ""), want: []string{RuleUnknownField}, line: 4},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := lint(t, []File{{Path: "s/" + tc.dir + "/SKILL.md", Content: tc.content}}, DefaultConfig())
			if got := rulesOf(rep.Findings); !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v\n%v", got, tc.want, rep.Findings)
			}
			if tc.line != 0 && rep.Findings[0].Line != tc.line {
				t.Errorf("line = %d, want %d (%s)", rep.Findings[0].Line, tc.line, rep.Findings[0].Message)
			}
		})
	}
}

func TestLint_SkillAtTheRootHasNoDirectoryName(t *testing.T) {
	rep := lint(t, []File{{Path: SkillFile, Content: skillMD(valid("ok"), "")}}, DefaultConfig())
	if got := rulesOf(rep.Findings); !slices.Equal(got, []string{RuleNameDirectory}) {
		t.Fatalf("rules = %v, want only %s", got, RuleNameDirectory)
	}
}

func TestLint_SymlinkedSkillMD(t *testing.T) {
	rep := lint(t, []File{
		{Path: "s/ok/SKILL.md", Symlink: true, Target: "real.md"},
		{Path: "s/ok/real.md", Content: skillMD(valid("ok"), "")},
	}, DefaultConfig())
	if got := rulesOf(rep.Findings); !slices.Equal(got, []string{RuleFrontmatter}) {
		t.Fatalf("rules = %v, want only %s", got, RuleFrontmatter)
	}
}

func TestLint_Budgets(t *testing.T) {
	lines := func(n int) string { return strings.Repeat("line\n", n) }
	// 100 lines of 200 bytes plus their newline: 20100 bytes, 5025 tokens.
	heavy := strings.Repeat(strings.Repeat("x", 200)+"\n", 100)
	tests := []struct {
		name        string
		frontmatter string
		body        string
		want        []string
		line        int
	}{
		{name: "within every budget", frontmatter: valid("ok"), body: lines(500)},
		{name: "100 tokens of name and description", frontmatter: "name: ok\ndescription: " + strings.Repeat("d", 398) + "\n"},
		{name: "101 tokens of name and description", frontmatter: "name: ok\ndescription: " + strings.Repeat("d", 399) + "\n", want: []string{RuleNameDescriptionBudget}, line: 3},
		// The body begins on line 5: its 501st line is the file's 505th.
		{name: "501 lines of body", frontmatter: valid("ok"), body: lines(501), want: []string{RuleBodyLines}, line: 505},
		{name: "500 lines with no final newline", frontmatter: valid("ok"), body: lines(499) + "last"},
		// Byte 20001 sits on the body's 100th line, the file's 104th.
		{name: "5025 tokens of body", frontmatter: valid("ok"), body: heavy, want: []string{RuleBodyTokens}, line: 104},
		{name: "5000 tokens of body", frontmatter: valid("ok"), body: strings.Repeat("x", 20000)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := lint(t, []File{{Path: "s/ok/SKILL.md", Content: skillMD(tc.frontmatter, tc.body)}}, DefaultConfig())
			if got := rulesOf(rep.Findings); !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v\n%v", got, tc.want, rep.Findings)
			}
			if tc.line != 0 && rep.Findings[0].Line != tc.line {
				t.Errorf("line = %d, want %d", rep.Findings[0].Line, tc.line)
			}
			for _, f := range rep.Findings {
				if f.Severity != SeverityWarning || !strings.Contains(f.Message, "estimated tokens") && f.Rule != RuleBodyLines {
					t.Errorf("finding %+v: a budget warns, and says its tokens are estimated", f)
				}
			}
			if rep.Failed() {
				t.Error("a budget the format only recommends failed the run")
			}
		})
	}
}

// TestLint_Links holds the link rules: the SKILL.md under s/ok links to
// the destination, beside the other files given.
func TestLint_Links(t *testing.T) {
	refs := []File{
		{Path: "s/ok/references/guide.md"},
		{Path: "s/ok/assets/flow.svg"},
		{Path: "s/ok/my file.md"},
	}
	tests := []struct {
		name  string
		body  string
		extra []File
		want  []string
	}{
		{name: "a relative link", body: "[g](references/guide.md)\n"},
		{name: "an image", body: "![f](assets/flow.svg)\n"},
		{name: "a link with a fragment and a title", body: "[g](references/guide.md#steps \"Steps\")\n"},
		{name: "a link in angle brackets", body: "[g](<my file.md>)\n"},
		{name: "a percent-encoded link", body: "[g](my%20file.md)\n"},
		{name: "a link to a directory", body: "[r](references/)\n"},
		{name: "a link starting with ./", body: "[g](./references/guide.md)\n"},
		{name: "an image inside a link", body: "[![f](assets/flow.svg)](references/guide.md)\n"},
		{name: "a reference definition", body: "[g][r]\n\n[r]: references/guide.md\n"},
		{name: "a footnote is not a link", body: "[^1]: see /etc/passwd\n"},
		{name: "URLs and fragments", body: "[u](https://agentskills.io) [m](mailto:a@b.c) [n](//cdn.example/x) [f](#top)\n"},
		{name: "a code span", body: "`[x](missing.md)` and ``[y](/abs)``\n"},
		{name: "a fenced block", body: "```md\n[x](missing.md)\n```\n~~~\n[y](../up.md)\n~~~\n"},
		{name: "a fence the wrong marker does not close", body: "```\n~~~\n[x](missing.md)\n```\n"},
		{name: "an absolute path", body: "[p](/etc/passwd)\n", want: []string{RuleLinkAbsolute}},
		{name: "a file URL", body: "[p](file:///etc/hosts)\n", want: []string{RuleLinkAbsolute}},
		{name: "a drive letter", body: "[p](C:/Windows/win.ini)\n", want: []string{RuleLinkAbsolute}},
		{name: "a percent-encoded absolute path", body: "[p](%2Fetc/passwd)\n", want: []string{RuleLinkAbsolute}},
		{name: "a link out through ..", body: "[u](../other/SKILL.md)\n", want: []string{RuleLinkParent}},
		{name: "a link through .. that comes back", body: "[u](references/../references/guide.md)\n", want: []string{RuleLinkParent}},
		{name: "a percent-encoded ..", body: "[u](%2e%2e/other/SKILL.md)\n", want: []string{RuleLinkParent}},
		{name: "a reference definition through ..", body: "[r]: ../x.md\n", want: []string{RuleLinkParent}},
		{name: "a missing file", body: "[g](references/gone.md)\n", want: []string{RuleLinkMissing}},
		{name: "a missing image", body: "![g](assets/gone.png)\n", want: []string{RuleLinkMissing}},
		{name: "a link through a file as a directory", body: "[g](references/guide.md/x)\n", want: []string{RuleLinkMissing}},
		{name: "two bad links on one line", body: "[a](/x) [b](../y)\n", want: []string{RuleLinkAbsolute, RuleLinkParent}},
		{
			name:  "a symlink that stays inside",
			body:  "[l](latest.md) [r](refs/guide.md)\n",
			extra: []File{{Path: "s/ok/latest.md", Symlink: true, Target: "references/guide.md"}, {Path: "s/ok/refs", Symlink: true, Target: "references"}},
		},
		{
			name:  "a symlink inside pointing up and back in",
			body:  "[d](deep/up/references/guide.md)\n",
			extra: []File{{Path: "s/ok/deep/up", Symlink: true, Target: ".."}, {Path: "s/ok/deep/keep.md"}},
		},
		{
			name:  "a link through a directory symlink that leaves",
			body:  "[s](shared/guide.md)\n",
			extra: []File{{Path: "s/ok/shared", Symlink: true, Target: "../../elsewhere"}},
			want:  []string{RuleLinkSymlink, RuleLinkSymlink},
		},
		{
			name:  "a link to a symlink with an absolute target",
			body:  "[s](notes.md)\n",
			extra: []File{{Path: "s/ok/notes.md", Symlink: true, Target: "/etc/passwd"}},
			want:  []string{RuleLinkSymlink, RuleLinkSymlink},
		},
		{
			name:  "a symlink that leaves, linked from nowhere",
			extra: []File{{Path: "s/ok/notes.md", Symlink: true, Target: "../other/SKILL.md"}},
			want:  []string{RuleLinkSymlink},
		},
		{
			name:  "a chain of symlinks whose second link leaves",
			body:  "[c](a.md)\n",
			extra: []File{{Path: "s/ok/a.md", Symlink: true, Target: "b.md"}, {Path: "s/ok/b.md", Symlink: true, Target: "../../x.md"}},
			want:  []string{RuleLinkSymlink, RuleLinkSymlink, RuleLinkSymlink},
		},
		{
			name:  "symlinks that loop",
			body:  "[c](a.md)\n",
			extra: []File{{Path: "s/ok/a.md", Symlink: true, Target: "b.md"}, {Path: "s/ok/b.md", Symlink: true, Target: "a.md"}},
			want:  []string{RuleLinkSymlink, RuleLinkSymlink, RuleLinkSymlink},
		},
		{
			name:  "a dangling symlink inside",
			body:  "[d](gone.md)\n",
			extra: []File{{Path: "s/ok/gone.md", Symlink: true, Target: "nothing.md"}},
			want:  []string{RuleLinkMissing},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			files := append([]File{{Path: "s/ok/SKILL.md", Content: skillMD(valid("ok"), tc.body)}}, refs...)
			files = append(files, tc.extra...)
			rep := lint(t, files, DefaultConfig())
			if got := rulesOf(rep.Findings); !slices.Equal(got, tc.want) {
				t.Fatalf("rules = %v, want %v\n%v", got, tc.want, rep.Findings)
			}
			if len(tc.want) > 0 && !rep.Failed() {
				t.Error("a link rule did not fail the run")
			}
		})
	}
}

func TestLint_LinkFindingNamesTheLineAndTheSymlink(t *testing.T) {
	rep := lint(t, []File{
		{Path: "s/ok/SKILL.md", Content: skillMD(valid("ok"), "\nintro\n\n[s](shared/guide.md)\n")},
		{Path: "s/ok/shared", Symlink: true, Target: "../../elsewhere"},
	}, DefaultConfig())
	want := []Finding{
		{Rule: RuleLinkSymlink, Severity: SeverityError, Path: "s/ok/SKILL.md", Line: 8,
			Message: `link "shared/guide.md" goes through the symlink "s/ok/shared", which leaves the skill's directory`},
		{Rule: RuleLinkSymlink, Severity: SeverityError, Path: "s/ok/shared",
			Message: `the symlink points to "../../elsewhere", which leaves the skill's directory "s/ok"`},
	}
	if !slices.Equal(rep.Findings, want) {
		t.Errorf("findings =\n%#v\nwant\n%#v", rep.Findings, want)
	}
}

// setOf returns n skills whose name and description each hold 94 or 95
// estimated tokens: under the 100 one skill is held to.
func setOf(n int) []File {
	var files []File
	for i := range n {
		name := fmt.Sprintf("skill-%02d", i)
		files = append(files, File{
			Path:    "skills/" + name + "/SKILL.md",
			Content: skillMD("name: "+name+"\ndescription: "+strings.Repeat("d", 368+i%2)+"\n", ""),
		})
	}
	return files
}

// TestLint_SetBudgetCountsTheSet: the set budget bounds every skill linted
// together, so 16 skills that each pass alone fail together at the
// default 1500, and pass under a budget raised to hold them.
func TestLint_SetBudgetCountsTheSet(t *testing.T) {
	set := setOf(16)
	for _, f := range set {
		alone := lint(t, []File{f}, DefaultConfig())
		if len(alone.Findings) != 0 {
			t.Fatalf("%s alone: %v", f.Path, alone.Findings)
		}
	}
	rep := lint(t, set, DefaultConfig())
	if got := rulesOf(rep.Findings); !slices.Equal(got, []string{RuleSetBudget}) {
		t.Fatalf("rules = %v, want only %s", got, RuleSetBudget)
	}
	if !rep.Failed() {
		t.Error("a set over its budget did not fail the run")
	}
	if rep.SetTokens != 8*95+8*94 || rep.SetBudget != DefaultSetBudget {
		t.Errorf("set = %d of %d, want %d of %d", rep.SetTokens, rep.SetBudget, 8*95+8*94, DefaultSetBudget)
	}
	f := rep.Findings[0]
	if f.Path != "skills/skill-01/SKILL.md" || f.Line != 0 {
		t.Errorf("set finding at %s:%d, want the heaviest skill's SKILL.md, the first in path order among equals", f.Path, f.Line)
	}

	raised := Config{SetBudget: 1512}
	if rep := lint(t, set, raised); len(rep.Findings) != 0 {
		t.Errorf("under a budget of %d: %v", raised.SetBudget, rep.Findings)
	}
	if rep := lint(t, set, Config{SetBudget: 1511}); !rep.Failed() {
		t.Error("one token over a raised budget did not fail")
	}
}

func TestLint_DisabledRuleIsSuppressedNotDropped(t *testing.T) {
	files := []File{{Path: "s/ok/SKILL.md", Content: skillMD(valid("ok"), "[g](gone.md)\n"+strings.Repeat("l\n", 501))}}
	cfg := Config{SetBudget: DefaultSetBudget, Disabled: map[string]string{
		RuleLinkMissing: "the file is generated at build time",
		RuleBodyLines:   "one reference table, kept whole",
	}}
	rep := lint(t, files, cfg)
	if got := rulesOf(rep.Findings); !slices.Equal(got, []string{RuleBodyLines, RuleLinkMissing}) {
		t.Fatalf("rules = %v: a disabled rule's findings must stay in the report", got)
	}
	for _, f := range rep.Findings {
		if f.Suppressed != cfg.Disabled[f.Rule] {
			t.Errorf("%s suppressed with %q, want its written reason", f.Rule, f.Suppressed)
		}
	}
	if rep.Failed() || rep.Count(SeverityError) != 0 || rep.Suppressed() != 2 {
		t.Errorf("failed=%v errors=%d suppressed=%d, want a passing run with 2 suppressed", rep.Failed(), rep.Count(SeverityError), rep.Suppressed())
	}
	if rep := lint(t, files, DefaultConfig()); !rep.Failed() {
		t.Error("with nothing disabled the missing link did not fail")
	}
}

func TestLint_RefusesWhatAReportCannotName(t *testing.T) {
	ok := File{Path: "s/ok/SKILL.md", Content: skillMD(valid("ok"), "")}
	for _, p := range []string{"", "/abs/SKILL.md", "../s/SKILL.md", "s/./SKILL.md", "s//SKILL.md", `s\ok/SKILL.md`, "s/ok/a\nb"} {
		if _, err := Lint([]File{ok, {Path: p}}, DefaultConfig()); err == nil {
			t.Errorf("path %q accepted", p)
		}
	}
	if _, err := Lint([]File{ok, ok}, DefaultConfig()); err == nil {
		t.Error("a path given twice accepted")
	}
	if _, err := Lint([]File{ok}, Config{SetBudget: 0}); err == nil {
		t.Error("an invalid configuration accepted")
	}
}

// TestLint_OrderOfFilesDoesNotMatter: the findings are sorted, so the
// order the files come in changes nothing.
func TestLint_OrderOfFilesDoesNotMatter(t *testing.T) {
	files := append(setOf(17), []File{
		{Path: "skills/broken/SKILL.md", Content: skillMD("name: Broken\nextra: 1\n", "[a](/x)\n[b](../y)\n[c](gone.md)\n")},
		{Path: "skills/broken/out", Symlink: true, Target: "/tmp"},
	}...)
	first := lint(t, files, DefaultConfig())
	reversed := slices.Clone(files)
	slices.Reverse(reversed)
	second := lint(t, reversed, DefaultConfig())
	if !slices.Equal(first.Findings, second.Findings) {
		t.Errorf("findings depend on the files' order:\n%v\n%v", first.Findings, second.Findings)
	}
	if !slices.IsSortedFunc(first.Findings, compareFindings) {
		t.Error("findings are not sorted")
	}
}

func TestRules_EachHasASeverityAndAValidID(t *testing.T) {
	seen := map[string]bool{}
	for _, r := range Rules() {
		if seen[r.ID] {
			t.Errorf("rule %s listed twice", r.ID)
		}
		seen[r.ID] = true
		for _, sev := range []Severity{r.Severity, r.StrictSeverity} {
			if sev != SeverityError && sev != SeverityWarning {
				t.Errorf("rule %s has severity %q", r.ID, sev)
			}
		}
		if r.Summary == "" {
			t.Errorf("rule %s has no summary", r.ID)
		}
	}
	// The open format's rules and the link rules fail the run; the budgets
	// the format only recommends warn; the set budget fails. The strict
	// profile raises a missing check, a missing recovery section and a
	// vague fix to errors; a step naming no command stays a warning.
	type severities struct{ byDefault, strict Severity }
	E, W := SeverityError, SeverityWarning
	for id, want := range map[string]severities{
		RuleFrontmatter: {E, E}, RuleName: {E, E}, RuleNameDirectory: {E, E},
		RuleDescription: {E, E}, RuleCompatibility: {E, E}, RuleMetadata: {E, E},
		RuleUnknownField: {W, W}, RuleNameDescriptionBudget: {W, W},
		RuleBodyLines: {W, W}, RuleBodyTokens: {W, W}, RuleSetBudget: {E, E},
		RuleLinkAbsolute: {E, E}, RuleLinkParent: {E, E}, RuleLinkSymlink: {E, E},
		RuleLinkMissing:    {E, E},
		RuleProcedureCheck: {W, E}, RuleProcedureCommand: {W, W}, RuleProcedureRecovery: {W, E},
		RuleProcedureVagueFix: {W, E}, RuleContractMissing: {E, E}, RuleContractInvalid: {E, E},
		RuleStrictSkills: {W, W},
	} {
		r, ok := lookupRule(id)
		if !ok || r.Severity != want.byDefault || r.StrictSeverity != want.strict {
			t.Errorf("rule %s: severities %q / %q, want %q / %q", id, r.Severity, r.StrictSeverity, want.byDefault, want.strict)
		}
	}
	if len(seen) != 22 {
		t.Errorf("%d rules, want the 22 this test names", len(seen))
	}
}

func TestParseConfig(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		want    Config
		wantErr string
	}{
		{name: "empty object", data: `{}`, want: DefaultConfig()},
		{name: "a raised budget", data: `{"setBudgetEstimatedTokens": 2000}`, want: Config{SetBudget: 2000}},
		{
			name: "a disabled rule with its reason",
			data: `{"disabledRules": {"budget/body-lines": "one table, kept whole"}}`,
			want: Config{SetBudget: DefaultSetBudget, Disabled: map[string]string{"budget/body-lines": "one table, kept whole"}},
		},
		{name: "an unknown key", data: `{"setBudget": 2000}`, wantErr: "unknown field"},
		{name: "an empty reason", data: `{"disabledRules": {"links/missing": ""}}`, wantErr: "no written reason"},
		{name: "a blank reason", data: `{"disabledRules": {"links/missing": "  "}}`, wantErr: "no written reason"},
		{name: "an unknown rule", data: `{"disabledRules": {"links/nope": "why"}}`, wantErr: "no such rule"},
		{name: "the set budget disabled", data: `{"disabledRules": {"budget/set": "too strict"}}`, wantErr: "cannot be disabled"},
		{name: "a zero budget", data: `{"setBudgetEstimatedTokens": 0}`, wantErr: "at least 1"},
		{name: "a negative budget", data: `{"setBudgetEstimatedTokens": -5}`, wantErr: "at least 1"},
		{name: "a fractional budget", data: `{"setBudgetEstimatedTokens": 1.5}`, wantErr: "cannot unmarshal"},
		{
			name: "strict skills",
			data: `{"strictSkills": ["release-notes", "deploy"]}`,
			want: Config{SetBudget: DefaultSetBudget, StrictSkills: []string{"release-notes", "deploy"}},
		},
		{name: "a strict skill that is no name", data: `{"strictSkills": ["Release_Notes"]}`, wantErr: "no skill's name"},
		{name: "a strict skill of 65 characters", data: `{"strictSkills": ["` + strings.Repeat("a", 65) + `"]}`, wantErr: "no skill's name"},
		{name: "a strict skill listed twice", data: `{"strictSkills": ["deploy", "deploy"]}`, wantErr: "twice"},
		{name: "strict skills that are not a list", data: `{"strictSkills": "deploy"}`, wantErr: "cannot unmarshal"},
		{name: "trailing data", data: `{} {}`, wantErr: "data after"},
		{name: "not JSON", data: `setBudget: 1`, wantErr: "invalid character"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseConfig([]byte(tc.data))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.SetBudget != tc.want.SetBudget || len(got.Disabled) != len(tc.want.Disabled) || !slices.Equal(got.StrictSkills, tc.want.StrictSkills) {
				t.Fatalf("config = %+v, want %+v", got, tc.want)
			}
			for id, reason := range tc.want.Disabled {
				if got.Disabled[id] != reason {
					t.Errorf("rule %s disabled with %q, want %q", id, got.Disabled[id], reason)
				}
			}
		})
	}
}

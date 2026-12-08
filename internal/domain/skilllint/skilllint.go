// Package skilllint lints Agent Skills (§46.3). A skill is a directory
// holding a SKILL.md in the open format: a YAML frontmatter between two
// `---` lines, then a Markdown body, and files the body links to.
//
// The package is pure per §11: it is handed a model of the scanned files
// (each one's path relative to the scanned root, its bytes, and, for a
// symlink, the target it names) and returns findings. It reads no file and
// follows no link on disk, and it sorts what it returns, so the same files
// always give the same findings, byte for byte once printed.
//
// # Rules and their severities
//
// The open format's rules and the link rules are errors; the budgets the
// format only recommends are warnings; the set budget is an error (§46.3).
// Each rule has the same severity under both profiles unless stated:
//
//   - format/frontmatter (error): SKILL.md opens with a frontmatter that
//     parses as a YAML mapping, with no key twice, and is a regular file;
//     `license` and `allowed-tools`, when present, are strings.
//   - format/name (error): `name` is present and holds 1 to 64 characters
//     of a-z, 0-9 and single inner hyphens, with no leading or trailing
//     hyphen.
//   - format/name-directory (error): `name` equals its directory's name.
//   - format/description (error): `description` is present and holds 1 to
//     1024 characters.
//   - format/compatibility (error): `compatibility`, when present, is a
//     string of at most 500 characters.
//   - format/metadata (error): `metadata`, when present, maps strings to
//     strings.
//   - format/unknown-field (warning): a frontmatter field the open format
//     does not define.
//   - budget/name-description (warning): a skill's name and description,
//     which every session loads, hold at most 100 estimated tokens.
//   - budget/body-lines (warning): the body holds at most 500 lines.
//   - budget/body-tokens (warning): the body holds at most 5000 estimated
//     tokens.
//   - budget/set (error): the name and description of every skill linted
//     together hold at most the set budget, 1500 estimated tokens unless
//     the configuration raises it. It is reported once, on the SKILL.md of
//     the skill whose name and description weigh most.
//   - links/absolute (error): a link or image in the body names an
//     absolute path (or a file: URL).
//   - links/parent (error): a link goes through `..`.
//   - links/symlink (error): a link goes through a symlink that leaves the
//     skill's directory, or a symlink in the skill's directory leaves it,
//     linked or not.
//   - links/missing (error): a link names a file the skill's directory does
//     not hold.
//   - procedure/check (warning; error under the strict profile): a step of
//     a procedure holds no line starting `Check:`.
//   - procedure/command (warning under both profiles, since a step may
//     decide rather than act): a step of a procedure names no command.
//   - procedure/recovery (warning; error under the strict profile): a
//     skill holding a procedure has no recovery section, or one that maps
//     no failure to a fix.
//   - procedure/vague-fix (warning; error under the strict profile): a fix
//     is empty, or vague and names no command.
//   - contract/missing (error, strict profile only): a skill linted under
//     the strict profile has no SKILL.contract.json.
//   - contract/invalid (error): a skill's SKILL.contract.json is not a
//     valid contract (ParseContract), or is a symlink.
//   - config/strict-skills (warning): the configuration's strictSkills
//     names a skill that is not among those linted, so the strict profile
//     applies to nothing under that name. It is reported on the
//     configuration file, and is a warning because one skill may be
//     linted alone under its repository's configuration.
//
// # Procedures
//
// The procedure rules read a skill's body by a written convention (§46.3).
// A skill whose body holds no procedure is exempt from every one of them.
//
//   - A procedure is a numbered Markdown list (`1.` or `1)`) of at least
//     two steps. A numbered list nested inside a step is part of that
//     step, and a list interrupted by a paragraph or a fenced block written
//     flush left resumes when a later item continues its numbering before
//     any heading (findProcedures).
//   - Each step holds a line starting `Check:`, after its indentation, one
//     bullet marker and a bold or italic opening, saying how to check the
//     step before the next. A `Check:` inside a fenced block does not
//     count.
//   - Each step names a command: a code span or a fenced block.
//   - A recovery section is an ATX heading titled "Error recovery" or
//     "Troubleshooting", in any case, up to the next heading of its level
//     or above. It holds a table whose first two header cells are Failure
//     and Fix, each data row an entry, or bullet items written
//     `- **failure**: fix` (or `- **failure:** fix`), each fix running to
//     the next bullet item at its indentation or less.
//   - A fix that names no command (no code span, no fenced block) is
//     refused when it is empty or holds one of vaguePhrases as whole
//     words, after lower-casing and reading every character other than a
//     letter or a digit as a space: "try again", "try it again", "try once
//     more", "retry"; "re-run" in any spelling ("re run", "rerun"), "run
//     it again", "run again", "run the command again"; "check the logs",
//     "check the log", "check logs", "check log", "look at the log(s)",
//     "read the log(s)", "inspect the logs", "see the logs", "consult the
//     logs". The fix is refused whatever else it says: one that names the
//     command passes.
//   - Whether a step has a single objective cannot be decided mechanically,
//     and no rule pretends to decide it.
//
// # The strict profile
//
// A skill is linted under the strict profile when Config.StrictSkills
// names its directory, which format/name-directory holds equal to its
// name. It raises procedure/check, procedure/recovery and
// procedure/vague-fix to errors, and requires the skill's contract (§46.2),
// SKILL.contract.json beside its SKILL.md: a JSON object of `outputs`,
// `requires` and `forbids`, /contracts' SkillContract. A contract present
// is checked under either profile.
//
// # Tokens
//
// A budget counts estimated tokens, ceil(UTF-8 bytes / 4): deterministic
// and tied to no model's tokenizer. Every message that prints one says
// "estimated".
//
// # Disabling a rule
//
// A rule is disabled only with a written reason (Config). A disabled
// rule's findings are still returned, marked suppressed with that reason,
// and never count towards a failed run. budget/set is never disabled: its
// budget is raised instead.
package skilllint

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"strings"
)

// File is one entry of the scanned tree.
type File struct {
	// Path is slash-separated and relative to the scanned root: never
	// absolute, never through `.` or `..`, no empty segment.
	Path string
	// Content is the file's bytes. Only a SKILL.md's and a
	// SKILL.contract.json's are read; a caller may leave every other
	// file's empty.
	Content []byte
	// Symlink is true when the entry is a symlink, whose Target is the
	// path it names, as written (slash-separated).
	Symlink bool
	Target  string
}

// Finding is one thing the linter found.
type Finding struct {
	Rule     string
	Severity Severity
	// Path is the file the finding is about, as File.Path names it.
	Path string
	// Line is 1-based; 0 when the finding is about the whole file.
	Line    int
	Message string
	// Suppressed is the written reason the rule is disabled; empty when
	// the finding is not suppressed.
	Suppressed string
}

// Report is what one run of the linter found.
type Report struct {
	// Findings are sorted by path, line, rule and message.
	Findings []Finding
	// Skills is the number of skills linted.
	Skills int
	// SetTokens is the estimated tokens of every skill's name and
	// description together; SetBudget is the bound they were held to.
	SetTokens int
	SetBudget int
}

// Count returns how many findings of the given severity are not
// suppressed.
func (r Report) Count(s Severity) int {
	n := 0
	for _, f := range r.Findings {
		if f.Severity == s && f.Suppressed == "" {
			n++
		}
	}
	return n
}

// Suppressed returns how many findings a disabled rule suppressed.
func (r Report) Suppressed() int {
	n := 0
	for _, f := range r.Findings {
		if f.Suppressed != "" {
			n++
		}
	}
	return n
}

// Failed reports whether an error-severity finding survives suppression:
// the run fails.
func (r Report) Failed() bool { return r.Count(SeverityError) > 0 }

// EstimateTokens is the token estimate every budget counts in:
// ceil(UTF-8 bytes / 4).
func EstimateTokens(bytes int) int { return (bytes + 3) / 4 }

// SkillFile is the name of the file that makes a directory a skill.
const SkillFile = "SKILL.md"

// Lint lints every skill the files hold, together: a skill is the
// directory of each file named SKILL.md, and the set budget bounds them
// all. It returns an error, and no report, when the configuration is
// invalid or a path is not one File.Path allows.
func Lint(files []File, cfg Config) (Report, error) {
	if err := cfg.Validate(); err != nil {
		return Report{}, err
	}
	byPath := make(map[string]File, len(files))
	var skillPaths []string
	for _, f := range files {
		if err := checkPath(f.Path); err != nil {
			return Report{}, err
		}
		if _, dup := byPath[f.Path]; dup {
			return Report{}, fmt.Errorf("skilllint: %q is given twice", f.Path)
		}
		byPath[f.Path] = f
		if path.Base(f.Path) == SkillFile {
			skillPaths = append(skillPaths, f.Path)
		}
	}
	slices.Sort(skillPaths)

	strict := make(map[string]bool, len(cfg.StrictSkills))
	for _, name := range cfg.StrictSkills {
		strict[name] = true
	}
	rep := Report{Skills: len(skillPaths), SetBudget: cfg.SetBudget}
	var heaviestPath string
	heaviest := -1
	linted := map[string]bool{}
	for _, p := range skillPaths {
		s := newSkill(p, byPath, strict)
		if s.dir != "" {
			linted[path.Base(s.dir)] = true
		}
		found, tokens := s.lint()
		rep.Findings = append(rep.Findings, found...)
		rep.SetTokens += tokens
		if tokens > heaviest {
			heaviest, heaviestPath = tokens, p
		}
	}
	if rep.SetTokens > cfg.SetBudget {
		rep.Findings = append(rep.Findings, newFinding(RuleSetBudget, heaviestPath, 0,
			"the name and description of the %d skills linted together hold %d estimated tokens (ceil(UTF-8 bytes / 4)), over the set budget of %d; this skill's hold %d, the most of any. Every session loads them all: shorten descriptions, deliver fewer skills, or raise the budget in the repository's configuration",
			rep.Skills, rep.SetTokens, cfg.SetBudget, heaviest))
	}

	for _, name := range cfg.StrictSkills {
		if linted[name] {
			continue
		}
		if err := checkPath(cfg.Source); err != nil {
			return Report{}, fmt.Errorf("skilllint: strictSkills names %q, which no skill linted carries, and a finding cannot name the configuration: %w", name, err)
		}
		rep.Findings = append(rep.Findings, newFinding(RuleStrictSkills, cfg.Source, 0,
			"strictSkills names %q, but no skill linted in this run has that name, so the strict profile applies to no skill under it", name))
	}

	for i, f := range rep.Findings {
		if reason, ok := cfg.Disabled[f.Rule]; ok {
			rep.Findings[i].Suppressed = reason
		}
	}
	slices.SortFunc(rep.Findings, compareFindings)
	rep.Findings = slices.Compact(rep.Findings)
	return rep, nil
}

func compareFindings(a, b Finding) int {
	return cmp.Or(
		cmp.Compare(a.Path, b.Path),
		cmp.Compare(a.Line, b.Line),
		cmp.Compare(a.Rule, b.Rule),
		cmp.Compare(a.Message, b.Message),
		cmp.Compare(a.Severity, b.Severity),
		cmp.Compare(a.Suppressed, b.Suppressed),
	)
}

func newFinding(rule, p string, line int, format string, args ...any) Finding {
	r, _ := lookupRule(rule)
	return Finding{Rule: rule, Severity: r.Severity, Path: p, Line: line, Message: fmt.Sprintf(format, args...)}
}

// checkPath refuses a path a report could not name: absolute, through `.`
// or `..`, an empty segment, a backslash or a control character, the
// characters /contracts' SkillLintFinding.path forbids.
func checkPath(p string) error {
	if p == "" {
		return fmt.Errorf("skilllint: a file has an empty path")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("skilllint: path %q is not relative to the scanned root: absolute, through . or .., or with an empty segment", p)
		}
	}
	for _, r := range p {
		if r == '\\' || r < 0x20 || r == 0x7f {
			return fmt.Errorf("skilllint: path %q holds a backslash or a control character, which a report cannot name", p)
		}
	}
	return nil
}

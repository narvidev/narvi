package skilllint

// Severity is a finding's level, named as SARIF 2.1.0 names them.
type Severity string

// The severities SARIF 2.1.0 and /contracts' SkillLintFinding name. No rule
// carries SeverityNote today.
const (
	SeverityError   Severity = "error"
	SeverityWarning Severity = "warning"
	SeverityNote    Severity = "note"
)

// The rules of §46.3, by id.
const (
	RuleFrontmatter           = "format/frontmatter"
	RuleName                  = "format/name"
	RuleNameDirectory         = "format/name-directory"
	RuleDescription           = "format/description"
	RuleCompatibility         = "format/compatibility"
	RuleMetadata              = "format/metadata"
	RuleUnknownField          = "format/unknown-field"
	RuleNameDescriptionBudget = "budget/name-description"
	RuleBodyLines             = "budget/body-lines"
	RuleBodyTokens            = "budget/body-tokens"
	RuleSetBudget             = "budget/set"
	RuleLinkAbsolute          = "links/absolute"
	RuleLinkParent            = "links/parent"
	RuleLinkSymlink           = "links/symlink"
	RuleLinkMissing           = "links/missing"
	RuleProcedureCheck        = "procedure/check"
	RuleProcedureCommand      = "procedure/command"
	RuleProcedureRecovery     = "procedure/recovery"
	RuleProcedureVagueFix     = "procedure/vague-fix"
	RuleContractMissing       = "contract/missing"
	RuleContractInvalid       = "contract/invalid"
	RuleStrictSkills          = "config/strict-skills"
)

// The bounds the rules hold a skill to.
const (
	MaxNameChars             = 64
	MaxDescriptionChars      = 1024
	MaxCompatibilityChars    = 500
	MaxNameDescriptionTokens = 100
	MaxBodyLines             = 500
	MaxBodyTokens            = 5000
	DefaultSetBudget         = 1500
	maxSymlinkHops           = 40
)

// Rule is one rule of the linter and its severity under each profile.
type Rule struct {
	ID string
	// Severity is the rule's severity under the default profile.
	Severity Severity
	// StrictSeverity is its severity for a skill linted under the strict
	// profile (Config.StrictSkills).
	StrictSeverity Severity
	// Summary says what the rule requires, for a person.
	Summary string
}

var rules = []Rule{
	{RuleFrontmatter, SeverityError, SeverityError, "SKILL.md is a regular file opening with a YAML frontmatter between two --- lines that parses as a mapping with no key twice; license and allowed-tools are strings."},
	{RuleName, SeverityError, SeverityError, "name holds 1 to 64 characters of a-z, 0-9 and single inner hyphens, with no leading or trailing hyphen."},
	{RuleNameDirectory, SeverityError, SeverityError, "name equals the name of the skill's directory."},
	{RuleDescription, SeverityError, SeverityError, "description holds 1 to 1024 characters."},
	{RuleCompatibility, SeverityError, SeverityError, "compatibility, when present, is a string of at most 500 characters."},
	{RuleMetadata, SeverityError, SeverityError, "metadata, when present, maps strings to strings."},
	{RuleUnknownField, SeverityWarning, SeverityWarning, "The frontmatter holds only the open format's fields: name, description, license, compatibility, metadata and allowed-tools."},
	{RuleNameDescriptionBudget, SeverityWarning, SeverityWarning, "A skill's name and description, which every session loads, hold at most 100 estimated tokens (ceil(UTF-8 bytes / 4))."},
	{RuleBodyLines, SeverityWarning, SeverityWarning, "The body holds at most 500 lines."},
	{RuleBodyTokens, SeverityWarning, SeverityWarning, "The body holds at most 5000 estimated tokens (ceil(UTF-8 bytes / 4))."},
	{RuleSetBudget, SeverityError, SeverityError, "The names and descriptions of the skills linted together hold at most the set budget, in estimated tokens (ceil(UTF-8 bytes / 4))."},
	{RuleLinkAbsolute, SeverityError, SeverityError, "A link or image in the body names a relative path, never an absolute one."},
	{RuleLinkParent, SeverityError, SeverityError, "A link or image in the body never goes through '..'."},
	{RuleLinkSymlink, SeverityError, SeverityError, "No link goes through a symlink that leaves the skill's directory, and no symlink in it leaves it."},
	{RuleLinkMissing, SeverityError, SeverityError, "A link or image in the body names a file the skill's directory holds."},
	{RuleProcedureCheck, SeverityWarning, SeverityError, "Each step of a procedure (a numbered list of at least two steps) holds a line starting 'Check:' that says how to check it before the next."},
	{RuleProcedureCommand, SeverityWarning, SeverityWarning, "Each step of a procedure names a command, in a code span or a fenced block; a step that decides rather than acts may name none."},
	{RuleProcedureRecovery, SeverityWarning, SeverityError, "A skill holding a procedure has a recovery section, a heading titled 'Error recovery' or 'Troubleshooting' holding a 'Failure | Fix' table or a list of '- **failure**: fix', that maps at least one failure to a fix."},
	{RuleProcedureVagueFix, SeverityWarning, SeverityError, "Each fix of a recovery section is concrete: a fix that is empty, or that says 'try again', 're-run it', 'check the logs' or a variant and names no command (a code span or a fenced block), is refused."},
	{RuleContractMissing, SeverityError, SeverityError, "A skill linted under the strict profile has a SKILL.contract.json beside its SKILL.md."},
	{RuleContractInvalid, SeverityError, SeverityError, "A skill's SKILL.contract.json is a regular file holding a JSON object with only outputs, requires and forbids, each an array of distinct identifiers, no tool both required and forbidden, and at least one entry."},
	{RuleStrictSkills, SeverityWarning, SeverityWarning, "Each skill the configuration's strictSkills names is one of the skills linted."},
}

// Rules returns every rule, in a fixed order.
func Rules() []Rule {
	out := make([]Rule, len(rules))
	copy(out, rules)
	return out
}

func lookupRule(id string) (Rule, bool) {
	for _, r := range rules {
		if r.ID == id {
			return r, true
		}
	}
	return Rule{}, false
}

// severityOf is a rule's severity under the default profile, or under the
// strict one.
func (r Rule) severityOf(strict bool) Severity {
	if strict {
		return r.StrictSeverity
	}
	return r.Severity
}

package skilllint

// Severity is a finding's level, named as SARIF 2.1.0 names them.
type Severity string

// The severities a rule can carry. SeverityNote is never a rule's: a
// printer may use it for a suppressed finding.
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

// Rule is one rule of the linter and its default severity.
type Rule struct {
	ID       string
	Severity Severity
	// Summary says what the rule requires, for a person.
	Summary string
}

var rules = []Rule{
	{RuleFrontmatter, SeverityError, "SKILL.md is a regular file opening with a YAML frontmatter between two --- lines that parses as a mapping with no key twice; license and allowed-tools are strings."},
	{RuleName, SeverityError, "name holds 1 to 64 characters of a-z, 0-9 and single inner hyphens, with no leading or trailing hyphen."},
	{RuleNameDirectory, SeverityError, "name equals the name of the skill's directory."},
	{RuleDescription, SeverityError, "description holds 1 to 1024 characters."},
	{RuleCompatibility, SeverityError, "compatibility, when present, is a string of at most 500 characters."},
	{RuleMetadata, SeverityError, "metadata, when present, maps strings to strings."},
	{RuleUnknownField, SeverityWarning, "The frontmatter holds only the open format's fields: name, description, license, compatibility, metadata and allowed-tools."},
	{RuleNameDescriptionBudget, SeverityWarning, "A skill's name and description, which every session loads, hold at most 100 estimated tokens (ceil(UTF-8 bytes / 4))."},
	{RuleBodyLines, SeverityWarning, "The body holds at most 500 lines."},
	{RuleBodyTokens, SeverityWarning, "The body holds at most 5000 estimated tokens (ceil(UTF-8 bytes / 4))."},
	{RuleSetBudget, SeverityError, "The names and descriptions of the skills linted together hold at most the set budget, in estimated tokens (ceil(UTF-8 bytes / 4))."},
	{RuleLinkAbsolute, SeverityError, "A link or image in the body names a relative path, never an absolute one."},
	{RuleLinkParent, SeverityError, "A link or image in the body never goes through '..'."},
	{RuleLinkSymlink, SeverityError, "No link goes through a symlink that leaves the skill's directory, and no symlink in it leaves it."},
	{RuleLinkMissing, SeverityError, "A link or image in the body names a file the skill's directory holds."},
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

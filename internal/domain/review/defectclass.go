package review

import "strings"

// This file holds the closed, versioned list of defect classes a finding
// names (technical plan §26.1), and the repair scopes that say how wide a
// finding's fix must be. Both are typed fields of the verdict payload
// (PostedFinding.defectClass, repairScope, repairLocator), checked by
// reviewpost.ValidateVerdictInput against the list of the version the
// posting turn's stored prompt carried (PromptDefectClassListVersion), never
// by reviewpost.ValidateFindingInput: a finding the server builds (the
// handoff sentinel's) carries neither.
//
// A class says what fails, never where the code sits. It is the model's
// word: the server never rewrites it, and nothing that decides a standing,
// a count, the verdict's class or a merge reads it, or a scope.

// DefectClass is one class of the list, a stable snake_case value: stored,
// compared and never renamed. A later list is a new version (see
// DefectClassListVersion).
type DefectClass string

// The classes of version 1 (the owner's eight, 2026-12-03; their
// definitions are defectClassList's).
const (
	DefectClassInputValidation       DefectClass = "input_validation"
	DefectClassErrorPath             DefectClass = "error_path"
	DefectClassConcurrencyOrdering   DefectClass = "concurrency_ordering"
	DefectClassAuthorizationIdentity DefectClass = "authorization_identity"
	DefectClassResourceBounds        DefectClass = "resource_bounds"
	DefectClassDataIntegrity         DefectClass = "data_integrity"
	DefectClassContractCompatibility DefectClass = "contract_compatibility"
	DefectClassTestOnly              DefectClass = "test_only"
)

// DefectClassListVersion is the version of the list this build renders
// into every review instruction. A class is stored with the version it was
// named under (review_findings.defect_class_version), so a later list can
// still be compared with it through the mapping that version records
// (defectClassSuccessors).
//
// A change to the list or to any definition is a new version: every
// version's list and text stays here, byte for byte
// (TestDefectClassBlock_EarlierVersionsUnchanged), since a prompt stored
// under it must keep reading back as that version; and the new version
// records, in the same change, where each class of the previous one went.
//
// The history:
//
//   - 1: the eight classes, each defined by what fails, and the two
//     sentinel kinds' classes.
const DefectClassListVersion = 1

// defectClassEntry is one class of a version's list: its value, the words
// the comment shows for it, and its definition as the instruction states
// it.
type defectClassEntry struct {
	class      DefectClass
	label      string
	definition string
}

// defectClassList is version's list, in the order the instruction renders
// it, or nil for a version this build does not know.
func defectClassList(version int) []defectClassEntry {
	switch version {
	case 1:
		return []defectClassEntry{
			{DefectClassInputValidation, "input validation", "a value from outside the code (a request, an event, an argument, a file, a setting, or a value left absent or zero) is accepted when it should be refused, or is read as meaning something else: parsed, decoded, matched or spliced wrongly."},
			{DefectClassErrorPath, "error path", "a failure (an error, a timeout, a partial read, a missing file) is handled wrongly: ignored, swallowed while the work is acknowledged, reported as success, or turned into a worse failure."},
			{DefectClassConcurrencyOrdering, "concurrency and ordering", "the result depends on timing or order: two operations interleave (a race, a check then a use, a lock taken too late), an operation repeats with a second effect (a redelivery, a retry), or a lifecycle step happens in the wrong order, twice or never (a state nothing leaves)."},
			{DefectClassAuthorizationIdentity, "authorization and identity", "an action is allowed to, or attributed to, the wrong party or scope: a sender, user, client, organisation, origin or repository is not checked, is taken for another, or keeps a right it should have lost."},
			{DefectClassResourceBounds, "resource bounds", "something grows past the bound the code means to have, or a stated bound can be bypassed: memory, time, requests, rows, concurrent work, cost."},
			{DefectClassDataIntegrity, "data integrity", "stored or emitted data ends up wrong without an error: lost, duplicated, corrupted, deleted when it should be kept, or written with a wrong value."},
			{DefectClassContractCompatibility, "contract and compatibility", "something others rely on (a wire schema, an API, a stored format, a migration, a documented behaviour, an existing test) disagrees with what the code does, or changes so an existing reader, writer or deployment breaks."},
			{DefectClassTestOnly, "test only", "the defect is in tests alone and production behaviour is unaffected: a test that cannot fail, asserts the wrong thing, or derives its expectation from the code it checks."},
		}
	default:
		return nil
	}
}

// defectClassSuccessors records, for each version above 1, where every
// class of the previous version went: its class in this version, or "" when
// it has none (a class split in two has no honest single successor). Empty
// while there is one version.
var defectClassSuccessors = map[int]map[DefectClass]DefectClass{}

// ValidDefectClass reports whether c is a class of version's list. An
// unknown version has no class.
func ValidDefectClass(version int, c DefectClass) bool {
	for _, e := range defectClassList(version) {
		if e.class == c {
			return true
		}
	}
	return false
}

// DefectClasses is version's classes, in the instruction's order; nil for
// an unknown version.
func DefectClasses(version int) []DefectClass {
	list := defectClassList(version)
	if list == nil {
		return nil
	}
	out := make([]DefectClass, len(list))
	for i, e := range list {
		out[i] = e.class
	}
	return out
}

// DefectClassLabel is the words the comment shows for c: its label in the
// newest version that lists it, or c itself when no version does (a value
// read from the store that this build does not know is shown as stored).
func DefectClassLabel(c DefectClass) string {
	for version := DefectClassListVersion; version >= 1; version-- {
		for _, e := range defectClassList(version) {
			if e.class == c {
				return e.label
			}
		}
	}
	return string(c)
}

// CanonicalDefectClass is c, named under version, as the current version
// names it, following each later version's recorded successors; false when
// c is not in version's list, version is unknown or newer than this build's,
// or some later version records no successor for it. Two findings' classes
// are the same class exactly when their canonical classes are equal.
func CanonicalDefectClass(version int, c DefectClass) (DefectClass, bool) {
	return canonicalDefectClass(ValidDefectClass, defectClassSuccessors, DefectClassListVersion, version, c)
}

// canonicalDefectClass is CanonicalDefectClass over a given list check,
// successor table and current version, so a test can describe a version
// this build does not render.
func canonicalDefectClass(valid func(int, DefectClass) bool, successors map[int]map[DefectClass]DefectClass, current, version int, c DefectClass) (DefectClass, bool) {
	if version < 1 || version > current || !valid(version, c) {
		return "", false
	}
	for v := version + 1; v <= current; v++ {
		next := successors[v][c]
		if next == "" {
			return "", false
		}
		c = next
	}
	return c, true
}

// ImpliedDefectClass is the class a sentinel kind implies: a coverage
// finding (a test suggestion) is test_only, a docs_drift finding (documented
// behaviour the change made stale) is contract_compatibility. false for any
// other kind, including none. The kind is a string because the sentinel
// kinds live in reviewpost, which imports this package.
func ImpliedDefectClass(sentinelKind string) (DefectClass, bool) {
	switch sentinelKind {
	case "coverage":
		return DefectClassTestOnly, true
	case "docs_drift":
		return DefectClassContractCompatibility, true
	default:
		return "", false
	}
}

// RepairScope is how wide a finding's fix must be: the cited place, every
// place the same cause shows, or the approach itself.
type RepairScope string

// The three repair scopes.
const (
	// RepairScopeLocal: the defect is at the cited place alone.
	RepairScopeLocal RepairScope = "local"
	// RepairScopePattern: the same cause shows in other places, which the
	// finding's locator finds.
	RepairScopePattern RepairScope = "pattern"
	// RepairScopeRethink: the approach itself produces the defect.
	RepairScopeRethink RepairScope = "rethink"
)

// ValidRepairScope reports whether s is one of the three scopes.
func ValidRepairScope(s RepairScope) bool {
	switch s {
	case RepairScopeLocal, RepairScopePattern, RepairScopeRethink:
		return true
	default:
		return false
	}
}

// defectClassBlockOpening opens version's class block in the instruction.
func defectClassBlockOpening(version int) string {
	return "Defect classes (version " + itoa(version) + ") -- what fails, for every finding's \"defectClass\":"
}

// defectClassBlock is version's class block, byte for byte as that version
// renders it: its list with each definition, and the sentinel kinds'
// classes. "" for an unknown version. PromptDefectClassListVersion compares
// it whole, so a prompt stored under a version keeps reading back as it.
func defectClassBlock(version int) string {
	list := defectClassList(version)
	if list == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString(defectClassBlockOpening(version))
	for _, e := range list {
		b.WriteString("\n- \"" + string(e.class) + "\": " + e.definition)
	}
	b.WriteString("\nA \"coverage\" finding is \"test_only\" and a \"docs_drift\" finding is \"contract_compatibility\". Name the class of what fails, not of where the code sits.")
	return b.String()
}

// repairScopeRules is how the instruction defines the three scopes. It is
// not part of the versioned class block: PromptDefectClassListVersion never
// reads it, so a change to it moves no stored prompt's version.
const repairScopeRules = "Repair scope -- how wide the fix must be, for every finding's \"repairScope\":\n" +
	"- \"local\": the defect is at the cited place alone, and fixing it there removes it.\n" +
	"- \"pattern\": the same cause shows in other places; report it once (reviewing rule 1), name the places you found in the description, and give in \"repairLocator\" the search or the symbol that finds every one of them, including places you did not list.\n" +
	"- \"rethink\": the approach itself produces the defect, so no fix at one place can hold.\n" +
	"The scope tells the author how to fix; it never changes a severity, and nothing decides whether the pull request may merge from it."

// defectClassInstructions is what the verdict-posting block renders after
// the JSON body: the current class block, then the scope rules.
func defectClassInstructions() string {
	return defectClassBlock(DefectClassListVersion) + "\n\n" + repairScopeRules
}

// PromptDefectClassListVersion reports the class-list version a review
// turn's stored prompt (turns.prompt) carried: the version of the class
// block its last verdict-posting block renders, 0 when it renders none (a
// prompt rendered before classes existed, whose findings were never asked
// for one).
//
// Only the text after the prompt's last verdictBlockOpening counts: every
// renderer puts the turn's untrusted data (the diff, the title and body,
// the stack) before that block and nothing after it, so a quoted class
// block can never make a prompt read as instructed. Each version's block is
// compared whole, the newest first.
func PromptDefectClassListVersion(prompt string) int {
	at := strings.LastIndex(prompt, verdictBlockOpening)
	if at < 0 {
		return 0
	}
	after := prompt[at:]
	for version := DefectClassListVersion; version >= 1; version-- {
		if strings.Contains(after, defectClassBlock(version)) {
			return version
		}
	}
	return 0
}

package reviewpost

import (
	"errors"
	"fmt"
	"strings"

	"github.com/narvidev/narvi/internal/domain/review"
)

// This file checks and builds a finding's defect class and repair scope
// (§26.1): what fails, from the closed, versioned list of review.DefectClass,
// and how wide the fix must be. They are the reviewer's payload's fields,
// so ValidateVerdictInput checks them, never ValidateFindingInput: the
// handoff sentinel builds medium findings with neither
// (handoff.ContractDriftFinding). Nothing that decides a standing, a count,
// the verdict's class or a merge reads either.

// MaxRepairLocatorBytes caps a pattern finding's locator, raw bytes, as
// ValidateVerdictInput reads it.
const MaxRepairLocatorBytes = 512

// The refusals of a finding's defect class and repair scope, each returned
// wrapped with the finding's index ("findings[i]: ..."), so a reviewer
// knows which finding to fix; errors.Is still names which check fired.
var (
	// ErrMissingDefectClass: a medium or high finding names no class while
	// the turn's prompt carried the class list.
	ErrMissingDefectClass = errors.New("reviewpost: a medium or high finding must name its defectClass")
	// ErrInvalidDefectClass: a class outside the list of the version the
	// turn's prompt carried (the current one when it carried none), on any
	// finding. The wrapping error names the version and its classes.
	ErrInvalidDefectClass = errors.New("reviewpost: finding defectClass must be one of the class list's values")
	// ErrDefectClassSentinelMismatch: a sentinel finding classed otherwise
	// than its kind implies (review.ImpliedDefectClass).
	ErrDefectClassSentinelMismatch = errors.New("reviewpost: a coverage finding's defectClass is test_only and a docs_drift finding's is contract_compatibility")
	// ErrMissingRepairScope: a medium or high finding names no scope while
	// the turn's prompt carried the class list.
	ErrMissingRepairScope = errors.New("reviewpost: a medium or high finding must name its repairScope")
	// ErrInvalidRepairScope: a scope other than the three, on any finding.
	ErrInvalidRepairScope = errors.New("reviewpost: finding repairScope must be one of local/pattern/rethink")
	// ErrPatternWithoutLocator: a pattern finding whose locator is blank as
	// it would be stored.
	ErrPatternWithoutLocator = errors.New("reviewpost: a finding whose repairScope is pattern must name a non-blank repairLocator")
	// ErrRepairLocatorTooLong: a pattern finding's locator over
	// MaxRepairLocatorBytes.
	ErrRepairLocatorTooLong = errors.New("reviewpost: finding repairLocator is too long")
)

// defectClassVersionFor is the class-list version a payload's classes are
// read under: the one the turn's prompt carried, or the current one for a
// turn whose prompt carried none (whose findings may still name a class,
// which is then checked against the current list).
func defectClassVersionFor(listed int) int {
	if listed >= 1 {
		return listed
	}
	return review.DefectClassListVersion
}

// requiresRepairFields reports whether a finding of severity s must name a
// class and a scope: medium or high, from a turn whose prompt carried the
// class list.
func requiresRepairFields(listed int, s review.RiskLevel) bool {
	return listed >= 1 && mediumOrHigh(s)
}

// mediumOrHigh reports whether s is a severity whose finding names a class
// and a scope, and whose returning class asks for a rethink.
func mediumOrHigh(s review.RiskLevel) bool {
	return s == review.RiskLevelMedium || s == review.RiskLevelHigh
}

// validateRepairFields checks every finding's class and scope, in order,
// the first refusal winning: a missing class or scope where required, a
// class outside the version's list, a sentinel finding classed otherwise
// than its kind implies, a scope outside the three, and a pattern whose
// locator is blank or too long. A locator beside another scope is not
// refused: BuildFindings drops it.
func validateRepairFields(in VerdictInput) error {
	version := defectClassVersionFor(in.DefectClassList)
	for i, f := range in.Findings {
		required := requiresRepairFields(in.DefectClassList, f.Severity)
		switch {
		case f.DefectClass == "":
			if required {
				return fmt.Errorf("findings[%d]: %w", i, ErrMissingDefectClass)
			}
		case !review.ValidDefectClass(version, f.DefectClass):
			return fmt.Errorf("findings[%d]: %w (class list version %d: %s)", i, ErrInvalidDefectClass, version, defectClassNames(version))
		case f.SentinelKind != nil:
			if implied, ok := review.ImpliedDefectClass(string(*f.SentinelKind)); ok && f.DefectClass != implied {
				return fmt.Errorf("findings[%d]: %w", i, ErrDefectClassSentinelMismatch)
			}
		}
		switch {
		case f.RepairScope == "":
			if required {
				return fmt.Errorf("findings[%d]: %w", i, ErrMissingRepairScope)
			}
		case !review.ValidRepairScope(f.RepairScope):
			return fmt.Errorf("findings[%d]: %w", i, ErrInvalidRepairScope)
		case f.RepairScope == review.RepairScopePattern:
			if sanitizeRepairLocator(f.RepairLocator) == "" {
				return fmt.Errorf("findings[%d]: %w", i, ErrPatternWithoutLocator)
			}
			if len(f.RepairLocator) > MaxRepairLocatorBytes {
				return fmt.Errorf("findings[%d]: %w", i, ErrRepairLocatorTooLong)
			}
		}
	}
	return nil
}

// defectClassNames is version's classes joined for a refusal's message.
func defectClassNames(version int) string {
	classes := review.DefectClasses(version)
	names := make([]string, len(classes))
	for i, c := range classes {
		names[i] = string(c)
	}
	return strings.Join(names, "/")
}

// sanitizeRepairLocator is a locator as it is stored: placeholder tokens
// stripped, angle brackets escaped and surrounding space trimmed, as a
// could-not-read reference is (sanitizeCouldNotRead). It is reviewer text
// written after reading untrusted content.
func sanitizeRepairLocator(s string) string {
	return strings.TrimSpace(SanitizeWhyLine(s))
}

// RepairLocatorAsWritten is a stored locator with the angle brackets its
// storage escaped restored, for a reader that renders it as text and never
// as markup: `rg -n '<-done'` read as `&lt;-done` would, copied, find
// nothing.
func RepairLocatorAsWritten(stored string) string {
	return storedAngleBracketDecoder.Replace(stored)
}

// buildRepairFields is a validated finding's class, its version, its scope
// and its locator as BuildFindings stores them: the class with the version
// it was read under (0 and "" when none), the locator sanitized and kept
// only for a pattern.
func buildRepairFields(listed int, f FindingInput) (review.DefectClass, int, review.RepairScope, string) {
	version := 0
	if f.DefectClass != "" {
		version = defectClassVersionFor(listed)
	}
	locator := ""
	if f.RepairScope == review.RepairScopePattern {
		locator = sanitizeRepairLocator(f.RepairLocator)
	}
	return f.DefectClass, version, f.RepairScope, locator
}

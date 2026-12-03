// Package evalscore scores the review bench (§21.5): a reviewer's findings
// on a case against the defects the case is known to hold, as recall and
// precision with their denominators, and a stored baseline against a new
// result, case by case. Every function here is pure per §11: no I/O, no
// time.Now(), no randomness. Loading cases and recorded sets, and parsing
// a verdict payload, belong to internal/evalbench; this package sees only
// what that parsing produced.
//
// The rules this package keeps:
//
//   - A case not run, run under a stamp that differs from the current
//     values, or run on a case that changed since, is "not measured",
//     never zero and never "no regression".
//   - A case run whose reviewer posted no verdict, or posted one the shared
//     parsing path refused, IS measured: its defects count as missed and it
//     reports no finding. Leaving it out would raise recall exactly when the
//     reviewer fails on the hard cases. It is counted apart, so a refused
//     payload is never read as "found nothing".
//   - A finding counts as matching only when the matching between
//     findings and defects kept it: a duplicate of a finding already
//     credited counts against precision.
//   - A clean case passes only when its payload was accepted with no
//     finding; a refusal or no verdict fails it.
//   - A rate whose denominator is zero has no value (Ratio.Defined).
package evalscore

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
)

// Defect is one defect a case is known to hold, at the case's head. A
// defect that lives in more than one place (a call and the missing guard
// around it, say) has one location per place, the primary one first.
type Defect struct {
	ID        string
	Locations []Location
}

// Location is one place a defect lives, at the case's head.
type Location struct {
	// Path is repository-relative.
	Path string
	// StartLine and EndLine are 1-based and inclusive.
	StartLine int
	EndLine   int
}

// Case is one bench case: a review case holds at least one defect, a clean
// case none.
type Case struct {
	ID string
	// Hash fingerprints the case's version (its commits, its defects, its
	// triage signals); a baseline compares a case only with the same
	// version.
	Hash    string
	Defects []Defect
}

// Clean reports whether the case holds no known defect.
func (c Case) Clean() bool { return len(c.Defects) == 0 }

// Finding is what scoring reads of one reviewer finding.
type Finding struct {
	Path string
	// Line is nil for a file-level finding.
	Line *int
}

// Outcome is what a recorded set holds for one case.
type Outcome string

const (
	// OutcomeNotRun means the set holds no run of this case.
	OutcomeNotRun Outcome = "not_run"
	// OutcomeStampDiffers means the set ran the case under a stamp that
	// differs from the current values, or that the current values cannot
	// match yet.
	OutcomeStampDiffers Outcome = "stamp_differs"
	// OutcomeCaseChanged means the set ran an earlier version of the case:
	// its commits or its defects have changed since.
	OutcomeCaseChanged Outcome = "case_changed"
	// OutcomeDepthChanged means the run reviewed the case at a depth the
	// current triage no longer gives it: the model, effort and passes that
	// ran are not the ones the current code would run.
	OutcomeDepthChanged Outcome = "depth_changed"
	// OutcomeNoVerdict means the case ran and its reviewer posted no verdict.
	OutcomeNoVerdict Outcome = "no_verdict"
	// OutcomeRefused means the shared parsing path (decode or validation)
	// refused the posted payload.
	OutcomeRefused Outcome = "refused"
	// OutcomeAccepted means the shared parsing path accepted the posted
	// payload.
	OutcomeAccepted Outcome = "accepted"
)

// Known reports whether o is one of the outcomes above.
func (o Outcome) Known() bool {
	switch o {
	case OutcomeNotRun, OutcomeStampDiffers, OutcomeCaseChanged, OutcomeDepthChanged, OutcomeNoVerdict, OutcomeRefused, OutcomeAccepted:
		return true
	default:
		return false
	}
}

// Measured reports whether a case with this outcome counts in recall and
// precision.
func (o Outcome) Measured() bool {
	switch o {
	case OutcomeNoVerdict, OutcomeRefused, OutcomeAccepted:
		return true
	default:
		return false
	}
}

// Run is the outcome of one case and, when accepted, its findings.
type Run struct {
	CaseID  string
	Outcome Outcome
	// Depth is the depth the run reviewed the case at, "" when the case
	// was not run.
	Depth    string
	Findings []Finding
}

// Matches reports whether finding f points at defect d: the same path as
// one of the defect's locations and a line inside that location's range.
// A finding with no line matches no defect, since it does not say where
// the defect is.
func Matches(f Finding, d Defect) bool {
	if f.Line == nil {
		return false
	}
	p := cleanPath(f.Path)
	return slices.ContainsFunc(d.Locations, func(l Location) bool {
		return p == cleanPath(l.Path) && *f.Line >= l.StartLine && *f.Line <= l.EndLine
	})
}

// cleanPath normalizes a repository-relative path the way a reviewer may
// write it: "./a/b.go", "/a/b.go" and "a//b.go" all read "a/b.go".
func cleanPath(p string) string {
	return strings.TrimPrefix(path.Clean("/"+p), "/")
}

// Ratio is a count over its denominator. A zero denominator has no value.
type Ratio struct {
	Num int
	Den int
}

// Defined reports whether the ratio has a value.
func (r Ratio) Defined() bool { return r.Den > 0 }

// String renders "num/den (pp.p%)", or "not measured (0 ...)" when the
// denominator is zero; unit names what the denominator counts.
func (r Ratio) String(unit string) string {
	if !r.Defined() {
		return fmt.Sprintf("not measured (0 %s)", unit)
	}
	return fmt.Sprintf("%d/%d %s (%.1f%%)", r.Num, r.Den, unit, 100*float64(r.Num)/float64(r.Den))
}

// CaseScore is one case's result.
type CaseScore struct {
	CaseID string
	// CaseHash is Case.Hash: the version of the case this score is for.
	CaseHash string
	// Depth is Run.Depth.
	Depth   string
	Clean   bool
	Outcome Outcome
	// Defects is the number of defects the case holds, measured or not.
	Defects int
	// Found and Missed are defect ids, sorted; both empty when the case is
	// not measured.
	Found  []string
	Missed []string
	// Findings and MatchingFindings are zero when the case is not measured.
	// MatchingFindings counts the findings the matching kept, one per
	// defect found, so it equals len(Found).
	Findings         int
	MatchingFindings int
}

// CleanPass reports whether a measured clean case passed: its payload
// accepted with no finding.
func (s CaseScore) CleanPass() bool {
	return s.Clean && s.Outcome == OutcomeAccepted && s.Findings == 0
}

// Measured reports whether this case counts in recall and precision.
func (s CaseScore) Measured() bool { return s.Outcome.Measured() }

// Summary is a scored population.
type Summary struct {
	Cases       int
	ReviewCases int
	CleanCases  int
	// Defects counts every defect of every review case, measured or not.
	Defects int

	Measured     int
	NotRun       int
	StampDiffers int
	CaseChanged  int
	DepthChanged int
	NoVerdict    int
	Refused      int
	Accepted     int

	// Recall is defects found over defects, in measured review cases; a
	// finding establishes at most one defect as found.
	Recall Ratio
	// Precision is findings the matching kept over findings reported, in
	// measured review and clean cases.
	Precision Ratio
	// CleanPass is clean cases passed (CaseScore.CleanPass) over measured
	// clean cases.
	CleanPass Ratio

	PerCase []CaseScore
}

// ErrInvalidInput is wrapped by every refusal of Score's input.
var ErrInvalidInput = errors.New("evalscore: invalid input")

// Score scores runs against cases. A case with no run reads
// OutcomeNotRun. It refuses a case without an id, a duplicate case or
// defect id, a defect with an empty path or an inverted or non-positive
// line range, a run naming no known case, two runs of one case, and an
// unknown outcome.
func Score(cases []Case, runs []Run) (Summary, error) {
	byID := make(map[string]Case, len(cases))
	for _, c := range cases {
		if err := checkCase(c); err != nil {
			return Summary{}, err
		}
		if _, dup := byID[c.ID]; dup {
			return Summary{}, fmt.Errorf("%w: duplicate case %q", ErrInvalidInput, c.ID)
		}
		byID[c.ID] = c
	}
	runByID := make(map[string]Run, len(runs))
	for _, r := range runs {
		if _, ok := byID[r.CaseID]; !ok {
			return Summary{}, fmt.Errorf("%w: run of unknown case %q", ErrInvalidInput, r.CaseID)
		}
		if _, dup := runByID[r.CaseID]; dup {
			return Summary{}, fmt.Errorf("%w: two runs of case %q", ErrInvalidInput, r.CaseID)
		}
		if !r.Outcome.Known() {
			return Summary{}, fmt.Errorf("%w: case %q has unknown outcome %q", ErrInvalidInput, r.CaseID, r.Outcome)
		}
		runByID[r.CaseID] = r
	}

	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	var s Summary
	for _, id := range ids {
		c := byID[id]
		run, ok := runByID[id]
		if !ok {
			run = Run{CaseID: id, Outcome: OutcomeNotRun}
		}
		cs := scoreCase(c, run)
		s.PerCase = append(s.PerCase, cs)

		s.Cases++
		if cs.Clean {
			s.CleanCases++
		} else {
			s.ReviewCases++
		}
		s.Defects += cs.Defects
		switch cs.Outcome {
		case OutcomeNotRun:
			s.NotRun++
		case OutcomeStampDiffers:
			s.StampDiffers++
		case OutcomeCaseChanged:
			s.CaseChanged++
		case OutcomeDepthChanged:
			s.DepthChanged++
		case OutcomeNoVerdict:
			s.NoVerdict++
		case OutcomeRefused:
			s.Refused++
		case OutcomeAccepted:
			s.Accepted++
		}
		if !cs.Measured() {
			continue
		}
		s.Measured++
		s.Recall.Num += len(cs.Found)
		s.Recall.Den += cs.Defects
		s.Precision.Num += cs.MatchingFindings
		s.Precision.Den += cs.Findings
		if cs.Clean {
			s.CleanPass.Den++
			if cs.CleanPass() {
				s.CleanPass.Num++
			}
		}
	}
	return s, nil
}

func checkCase(c Case) error {
	if c.ID == "" {
		return fmt.Errorf("%w: case without an id", ErrInvalidInput)
	}
	seen := make(map[string]bool, len(c.Defects))
	for _, d := range c.Defects {
		switch {
		case d.ID == "":
			return fmt.Errorf("%w: case %q has a defect without an id", ErrInvalidInput, c.ID)
		case seen[d.ID]:
			return fmt.Errorf("%w: case %q has two defects %q", ErrInvalidInput, c.ID, d.ID)
		case len(d.Locations) == 0:
			return fmt.Errorf("%w: case %q defect %q has no location", ErrInvalidInput, c.ID, d.ID)
		}
		for _, l := range d.Locations {
			switch {
			case l.Path == "":
				return fmt.Errorf("%w: case %q defect %q has a location with no path", ErrInvalidInput, c.ID, d.ID)
			case l.StartLine < 1 || l.EndLine < l.StartLine:
				return fmt.Errorf("%w: case %q defect %q has line range %d-%d", ErrInvalidInput, c.ID, d.ID, l.StartLine, l.EndLine)
			}
		}
		seen[d.ID] = true
	}
	return nil
}

func scoreCase(c Case, run Run) CaseScore {
	cs := CaseScore{
		CaseID:   c.ID,
		CaseHash: c.Hash,
		Depth:    run.Depth,
		Clean:    c.Clean(),
		Outcome:  run.Outcome,
		Defects:  len(c.Defects),
	}
	if !run.Outcome.Measured() {
		return cs
	}
	// A refused payload or no verdict reports no finding, whatever the
	// run carries: only an accepted payload has findings to read.
	var findings []Finding
	if run.Outcome == OutcomeAccepted {
		findings = run.Findings
	}
	cs.Findings = len(findings)
	found := assignFindings(c.Defects, findings)
	for i, d := range c.Defects {
		if found[i] {
			cs.Found = append(cs.Found, d.ID)
		} else {
			cs.Missed = append(cs.Missed, d.ID)
		}
	}
	cs.MatchingFindings = len(cs.Found)
	sort.Strings(cs.Found)
	sort.Strings(cs.Missed)
	return cs
}

// assignFindings reports, per defect, whether it is found: each finding
// can establish at most one defect, so a single finding on lines two
// defects share counts one defect found, not two. It computes a maximum
// matching between defects and the findings that match them (augmenting
// paths, defects and findings visited in their given order, so the result
// is deterministic).
func assignFindings(defects []Defect, findings []Finding) []bool {
	edges := make([][]int, len(defects))
	for i, d := range defects {
		for j, f := range findings {
			if Matches(f, d) {
				edges[i] = append(edges[i], j)
			}
		}
	}
	owner := make([]int, len(findings))
	for j := range owner {
		owner[j] = -1
	}
	var augment func(i int, seen []bool) bool
	augment = func(i int, seen []bool) bool {
		for _, j := range edges[i] {
			if seen[j] {
				continue
			}
			seen[j] = true
			if owner[j] < 0 || augment(owner[j], seen) {
				owner[j] = i
				return true
			}
		}
		return false
	}
	for i := range defects {
		augment(i, make([]bool, len(findings)))
	}
	found := make([]bool, len(defects))
	for _, i := range owner {
		if i >= 0 {
			found[i] = true
		}
	}
	return found
}

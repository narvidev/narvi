package evalscore

import (
	"slices"
	"sort"
)

// Stamp names what produced a recorded set: a recorded result says
// something about the review only under the stamp it was recorded with.
// Every field is an opaque string compared for equality; a seed set, which
// no reviewer produced, carries "seed" in each.
//
// The model and effort are per depth, as production resolves them
// (reviewtriage.ModelAndEffort): a light review runs the default model and
// effort, a deep one the deep model at high effort, with the
// counter-reviewer model for its counter-review pass.
type Stamp struct {
	// Prompts is the combined hash of the rendered review prompts.
	Prompts              string `json:"prompts"`
	LightModel           string `json:"lightModel"`
	LightEffort          string `json:"lightEffort"`
	DeepModel            string `json:"deepModel"`
	DeepEffort           string `json:"deepEffort"`
	CounterReviewerModel string `json:"counterReviewerModel"`
	// RuntimeName and RuntimeVersion name the agent runtime.
	RuntimeName    string `json:"runtimeName"`
	RuntimeVersion string `json:"runtimeVersion"`
	// ExtensionLockfile is the hash of the runtime extension's lockfile,
	// "none" when the runtime loads no extension.
	ExtensionLockfile string `json:"extensionLockfile"`
	// PolicyVersion is the routing policy's version for a routed run, ""
	// for a run no router chose.
	PolicyVersion string `json:"policyVersion"`
}

// Depths a review runs at; the same strings as reviewtriage's depths.
const (
	DepthLight = "light"
	DepthDeep  = "deep"
)

// ForDepth is the model, effort and counter-reviewer model a review at
// depth runs under this stamp; a light review runs no counter-review, so
// its counter-reviewer model is "". ok is false for an unknown depth.
func (s Stamp) ForDepth(depth string) (model, effort, counterReviewer string, ok bool) {
	switch depth {
	case DepthLight:
		return s.LightModel, s.LightEffort, "", true
	case DepthDeep:
		return s.DeepModel, s.DeepEffort, s.CounterReviewerModel, true
	default:
		return "", "", "", false
	}
}

type stampField struct {
	name     string
	value    func(Stamp) string
	required bool
}

var stampFields = []stampField{
	{"prompts", func(s Stamp) string { return s.Prompts }, true},
	{"lightModel", func(s Stamp) string { return s.LightModel }, true},
	{"lightEffort", func(s Stamp) string { return s.LightEffort }, true},
	{"deepModel", func(s Stamp) string { return s.DeepModel }, true},
	{"deepEffort", func(s Stamp) string { return s.DeepEffort }, true},
	{"counterReviewerModel", func(s Stamp) string { return s.CounterReviewerModel }, true},
	{"runtimeName", func(s Stamp) string { return s.RuntimeName }, true},
	{"runtimeVersion", func(s Stamp) string { return s.RuntimeVersion }, true},
	{"extensionLockfile", func(s Stamp) string { return s.ExtensionLockfile }, true},
	{"policyVersion", func(s Stamp) string { return s.PolicyVersion }, false},
}

// Missing lists the fields a stamp must carry and does not, in a fixed
// order. PolicyVersion may be empty.
func (s Stamp) Missing() []string {
	var out []string
	for _, f := range stampFields {
		if f.required && f.value(s) == "" {
			out = append(out, f.name)
		}
	}
	return out
}

// Differences lists the fields of s that differ from current, in a fixed
// order; empty when the two are equal. A field a stamp must carry
// (Missing) differs whenever either side leaves it empty, so an unnamed
// current value never matches anything.
func (s Stamp) Differences(current Stamp) []string {
	var out []string
	for _, f := range stampFields {
		set, cur := f.value(s), f.value(current)
		if set != cur || f.required && cur == "" {
			out = append(out, f.name)
		}
	}
	return out
}

// Comparison is one case compared between a stored baseline and a new
// result.
type Comparison struct {
	CaseID string
	Clean  bool
	// Measured is true only when both sides measured the same version of
	// the case; otherwise Reason says why not, and nothing else is set.
	Measured bool
	Reason   string
	// BaselineOutcome and CurrentOutcome are both sides' outcomes, so a
	// case that went from accepted to refused, or to no verdict, shows.
	BaselineOutcome, CurrentOutcome Outcome
	// BaselineDepth and CurrentDepth are the depths both sides reviewed
	// the case at: a case triage moved from light to deep shows.
	BaselineDepth, CurrentDepth string
	// BaselineCleanPass and CurrentCleanPass are CaseScore.CleanPass on a
	// clean case: passed, or failed.
	BaselineCleanPass, CurrentCleanPass bool
	// Lost are defects the baseline found and the new result missed;
	// Gained the reverse. Sorted.
	Lost   []string
	Gained []string

	BaselineFindings, BaselineMatching int
	CurrentFindings, CurrentMatching   int
}

// Changed reports whether anything differs between the two sides of a
// measured comparison: an outcome, a depth, a clean pass, a defect found,
// or a finding count.
func (c Comparison) Changed() bool {
	return c.BaselineOutcome != c.CurrentOutcome || c.BaselineDepth != c.CurrentDepth || c.BaselineCleanPass != c.CurrentCleanPass ||
		len(c.Lost) > 0 || len(c.Gained) > 0 ||
		c.BaselineFindings != c.CurrentFindings || c.BaselineMatching != c.CurrentMatching
}

// Compare compares a baseline with a new result case by case, over the
// union of their cases, sorted by case id. A case either side did not
// measure, or measured at another version of the case, is "not
// measured", never "unchanged".
func Compare(baseline, current []CaseScore) []Comparison {
	base := make(map[string]CaseScore, len(baseline))
	for _, s := range baseline {
		base[s.CaseID] = s
	}
	cur := make(map[string]CaseScore, len(current))
	for _, s := range current {
		cur[s.CaseID] = s
	}
	ids := make([]string, 0, len(base)+len(cur))
	for id := range base {
		ids = append(ids, id)
	}
	for id := range cur {
		if _, ok := base[id]; !ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	out := make([]Comparison, 0, len(ids))
	for _, id := range ids {
		b, inBase := base[id]
		c, inCur := cur[id]
		cmp := Comparison{CaseID: id, Clean: b.Clean || c.Clean}
		switch {
		case !inBase:
			cmp.Reason = "not in the baseline"
		case !inCur:
			cmp.Reason = "not in the new result"
		case b.CaseHash != c.CaseHash:
			cmp.Reason = "case changed since the baseline"
		case !b.Measured() && !c.Measured():
			cmp.Reason = "measured by neither"
		case !b.Measured():
			cmp.Reason = "not measured by the baseline"
		case !c.Measured():
			cmp.Reason = "not measured by the new result"
		default:
			cmp.Measured = true
			cmp.BaselineOutcome, cmp.CurrentOutcome = b.Outcome, c.Outcome
			cmp.BaselineDepth, cmp.CurrentDepth = b.Depth, c.Depth
			cmp.BaselineCleanPass, cmp.CurrentCleanPass = b.CleanPass(), c.CleanPass()
			cmp.Lost = difference(b.Found, c.Found)
			cmp.Gained = difference(c.Found, b.Found)
			cmp.BaselineFindings, cmp.BaselineMatching = b.Findings, b.MatchingFindings
			cmp.CurrentFindings, cmp.CurrentMatching = c.Findings, c.MatchingFindings
		}
		out = append(out, cmp)
	}
	return out
}

// difference returns the elements of a not in b, sorted.
func difference(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

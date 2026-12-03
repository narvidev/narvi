package evalscore

import (
	"slices"
	"sort"
)

// Stamp names what produced a recorded set: a recorded result says
// something about the review only under the stamp it was recorded with.
// Every field is an opaque string compared for equality; a seed set, which
// no reviewer produced, carries "seed" in each.
type Stamp struct {
	// Prompts is the combined hash of the rendered review prompts.
	Prompts string `json:"prompts"`
	Model   string `json:"model"`
	Effort  string `json:"effort"`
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

// Missing lists the fields a stamp must carry and does not, in a fixed
// order. PolicyVersion may be empty.
func (s Stamp) Missing() []string {
	var out []string
	for _, f := range []struct {
		name, value string
	}{
		{"prompts", s.Prompts},
		{"model", s.Model},
		{"effort", s.Effort},
		{"runtimeName", s.RuntimeName},
		{"runtimeVersion", s.RuntimeVersion},
		{"extensionLockfile", s.ExtensionLockfile},
	} {
		if f.value == "" {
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
	for _, f := range []struct {
		name     string
		set, cur string
		required bool
	}{
		{"prompts", s.Prompts, current.Prompts, true},
		{"model", s.Model, current.Model, true},
		{"effort", s.Effort, current.Effort, true},
		{"runtimeName", s.RuntimeName, current.RuntimeName, true},
		{"runtimeVersion", s.RuntimeVersion, current.RuntimeVersion, true},
		{"extensionLockfile", s.ExtensionLockfile, current.ExtensionLockfile, true},
		{"policyVersion", s.PolicyVersion, current.PolicyVersion, false},
	} {
		if f.set != f.cur || f.required && f.cur == "" {
			out = append(out, f.name)
		}
	}
	return out
}

// Comparison is one case compared between a stored baseline and a new
// result.
type Comparison struct {
	CaseID string
	// Measured is true only when both sides measured the case; otherwise
	// Reason says which did not, and nothing else is set.
	Measured bool
	Reason   string
	// Lost are defects the baseline found and the new result missed;
	// Gained the reverse. Sorted.
	Lost   []string
	Gained []string

	BaselineFindings, BaselineMatching int
	CurrentFindings, CurrentMatching   int
}

// Compare compares a baseline with a new result case by case, over the
// union of their cases, sorted by case id. A case either side did not
// measure is "not measured", never "unchanged".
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
		cmp := Comparison{CaseID: id}
		switch {
		case !inBase:
			cmp.Reason = "not in the baseline"
		case !inCur:
			cmp.Reason = "not in the new result"
		case !b.Measured() && !c.Measured():
			cmp.Reason = "measured by neither"
		case !b.Measured():
			cmp.Reason = "not measured by the baseline"
		case !c.Measured():
			cmp.Reason = "not measured by the new result"
		default:
			cmp.Measured = true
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

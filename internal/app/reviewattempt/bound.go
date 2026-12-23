package reviewattempt

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/platform"
)

// Cuts is what Bound left out of an attempt: how many entries of each list,
// and how many texts it shortened, by the bundle's field. The zero value is
// an attempt within its bounds.
type Cuts struct {
	Findings  int            `json:"alreadyAnswered,omitempty"`
	Patterns  int            `json:"falsePositivePatterns,omitempty"`
	Decisions int            `json:"archDecisions,omitempty"`
	Texts     map[string]int `json:"texts,omitempty"`
}

// none is whether nothing was cut.
func (c Cuts) none() bool {
	return c.Findings == 0 && c.Patterns == 0 && c.Decisions == 0 && len(c.Texts) == 0
}

// Bound is a within the bounds of a review engine's bundle (reviewengine's
// limits), its texts storable, its prompt and its given findings those of
// what is left; and what was cut. An attempt within them comes back as it
// was.
//
// Two things it never touches. The diff is converted and capped where it is
// fetched, before the depth is decided on it: changed here, the bundle would
// carry another text than the one triage read. A branch name, a model and an
// effort would, cut, name another one. A bundle that any of them keeps from
// being valid is refused (Bundle).
func (a Attempt) Bound() (Attempt, Cuts) {
	var cuts Cuts
	fit := func(field, text string, limit int) string {
		text, cut := cutText(platform.StorableText([]byte(text)), limit)
		if cut {
			if cuts.Texts == nil {
				cuts.Texts = map[string]int{}
			}
			cuts.Texts[field]++
		}
		return text
	}
	// A text the render trims loses its blanks before any of its words.
	fitTrimmed := func(field, text string, limit int) string {
		if text = platform.StorableText([]byte(text)); len(text) > limit {
			text = strings.TrimSpace(text)
		}
		return fit(field, text, limit)
	}

	a.Request.Text = fit("request.text", a.Request.Text, reviewengine.MaxRequestTextBytes)
	a.Context.Title = fit("pullRequest.title", a.Context.Title, reviewengine.MaxTitleBytes)
	a.Context.Body = fit("pullRequest.body", a.Context.Body, reviewengine.MaxPullRequestBodyBytes)

	a.Findings, cuts.Findings = keepFindings(a.Findings, reviewengine.MaxAnsweredFindings)
	for i := range a.Findings {
		f := &a.Findings[i]
		f.FilePath = fit("alreadyAnswered.filePath", f.FilePath, reviewengine.MaxAnsweredPathBytes)
		f.Description = fit("alreadyAnswered.description", f.Description, reviewengine.MaxAnsweredTextBytes)
		if showsRebuttal(*f) {
			rebuttal := fitTrimmed("alreadyAnswered.rebuttal", *f.RebuttalText, reviewengine.MaxAnsweredTextBytes)
			f.RebuttalText = &rebuttal
		}
	}
	a.GivenFindings = identities(a.Findings)

	a.Patterns, cuts.Patterns = newest(a.Patterns, reviewengine.MaxFalsePositivePatterns)
	for i := range a.Patterns {
		a.Patterns[i].Reason = fitTrimmed("falsePositivePatterns.reason", a.Patterns[i].Reason, reviewengine.MaxFalsePositiveReasonBytes)
	}

	cuts.Decisions = max(0, len(a.Decisions)-reviewengine.MaxArchDecisions)
	a.Decisions = slices.Clone(a.Decisions[:len(a.Decisions)-cuts.Decisions])
	for i := range a.Decisions {
		d := &a.Decisions[i]
		d.Decision = fitTrimmed("archDecisions.decision", d.Decision, reviewengine.MaxArchDecisionFieldBytes)
		d.RejectedAlternative = fitTrimmed("archDecisions.rejectedAlternative", d.RejectedAlternative, reviewengine.MaxArchDecisionFieldBytes)
		d.ConventionConformance = fitTrimmed("archDecisions.conventionConformance", d.ConventionConformance, reviewengine.MaxArchDecisionFieldBytes)
	}

	a.Prompt = a.render()
	return a, cuts
}

// keepFindings is a copy of the limit findings a reviewer most needs, in
// their order, and how many were left out: first those whose file left the
// diff, then those an earlier review confirmed fixed, then the oldest.
func keepFindings(findings []reviewpost.ReconciledFinding, limit int) ([]reviewpost.ReconciledFinding, int) {
	over := max(0, len(findings)-limit)
	need := func(f reviewpost.ReconciledFinding) int {
		switch {
		case f.Retired:
			return 0
		case f.Status == reviewpost.FindingStatusFixed:
			return 1
		default:
			return 2
		}
	}
	least := make([]int, len(findings))
	for i := range least {
		least[i] = i
	}
	slices.SortStableFunc(least, func(i, j int) int { return need(findings[i]) - need(findings[j]) })
	left := least[:over]
	slices.Sort(left)
	kept := make([]reviewpost.ReconciledFinding, 0, len(findings)-over)
	for i, f := range findings {
		if _, out := slices.BinarySearch(left, i); !out {
			kept = append(kept, f)
		}
	}
	return kept, over
}

// newest is a copy of list's last limit entries, and how many were left out.
func newest[T any](list []T, limit int) ([]T, int) {
	over := max(0, len(list)-limit)
	return slices.Clone(list[over:]), over
}

// cutText is text, or its longest start of at most limit bytes that ends on
// a character's boundary, and whether it was cut.
func cutText(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return text[:limit], true
}

// cutLines is cutText ending on a line's boundary, when what is kept holds
// one. partial is a text already cut short, whose last line may not be whole.
func cutLines(text string, limit int, partial bool) (string, bool) {
	text, cut := cutText(text, limit)
	if cut = cut || partial; cut {
		if end := strings.LastIndexByte(text, '\n'); end >= 0 {
			text = text[:end+1]
		}
	}
	return text, cut
}

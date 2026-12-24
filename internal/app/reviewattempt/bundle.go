package reviewattempt

import (
	"strings"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/verdictwire"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewengine"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// Models are the models the engine runs an attempt's passes on.
type Models struct {
	// Primary is the review's own, never "", and Effort its effort, nil for
	// the model's default.
	Primary string
	Effort  *string
	// CounterReviewer is the counter-review's on the deep path; nil on the
	// light path, and on the deep path when no known model wrote the pull
	// request or the session's credentials could not be read: the
	// counter-review then runs on Primary, and nothing is said of its family.
	CounterReviewer *CounterReviewer
}

// CounterReviewer is a counter-review's model and how it was chosen.
type CounterReviewer struct {
	Model string
	Pin   review.CounterReviewPin
}

// Bundle is a as the bundle a run of the review engine reads (technical plan
// §26.4), checked by verdictwire.ValidateBundle, whose error names the field
// that refuses it. a is within its bounds already (Bound). The texts go in
// as they are: sanitizing and fencing are the render's.
func (a Attempt) Bundle(models Models, conventions Conventions) (restdtos.ReviewEngineBundle, error) {
	pr := a.Context
	b := restdtos.ReviewEngineBundle{
		Head:  pr.HeadSHA,
		Base:  restdtos.ReviewEngineBase{Ref: pr.BaseRef, Sha: orNull(pr.BaseSHA)},
		Mode:  reviewengine.ModeWhole,
		Depth: restdtos.ReviewEngineBundleDepth(a.Depth),
		Models: restdtos.ReviewEngineModels{
			Primary: restdtos.ReviewEngineModel{Model: models.Primary, Effort: models.Effort},
		},
		Budget:                restdtos.ReviewEngineBudget{OptionalPassUsd: pr.ReviewCostBudgetUSD, SafetyMarginPercent: pr.CostBudgetSafetyMarginPercent},
		PullRequest:           restdtos.ReviewEnginePullRequest{Repository: a.Request.RepoFullName, Number: int(a.Request.PRNumber), Title: pr.Title, Body: pr.Body},
		Request:               restdtos.ReviewEngineInvocation{Trigger: restdtos.ReviewEngineInvocationTrigger(a.Request.Trigger), Text: a.Request.Text},
		AlreadyAnswered:       make([]restdtos.ReviewEngineAnsweredFinding, len(a.Findings)),
		FalsePositivePatterns: make([]restdtos.ReviewEngineFalsePositivePattern, len(a.Patterns)),
		ArchDecisions:         make([]restdtos.ReviewEngineArchDecision, len(a.Decisions)),
		Conventions: restdtos.ReviewEngineConventions{
			DefaultBranch: restdtos.ReviewEngineBranch{Ref: conventions.Branch, Sha: conventions.SHA},
			Files:         make([]restdtos.ReviewEngineConventionsFile, len(conventions.Files)),
		},
	}
	if c := models.CounterReviewer; c != nil {
		b.Models.CounterReviewer = &restdtos.ReviewEngineModelsCounterReviewer{Model: c.Model, Pin: restdtos.ReviewEngineCounterReviewerPin(c.Pin)}
	}
	// No diff was read, or the pull request changes nothing: two different
	// answers, told apart by how the read ended.
	if pr.Diff != "" || pr.InputRead == review.InputReadEmpty {
		b.Diff = &restdtos.ReviewEngineBundleDiff{Text: pr.Diff, Truncated: pr.DiffTruncated}
	}
	if s := pr.Stack; s != nil {
		b.Stack = &restdtos.ReviewEngineBundleStack{Position: s.Position, Size: s.Size, UltimateBaseRef: s.UltimateBaseRef, UltimateBaseSha: orNull(s.UltimateBaseSHA)}
	}
	for i, f := range a.Findings {
		b.AlreadyAnswered[i] = restdtos.ReviewEngineAnsweredFinding{
			Id: f.ID(), Kind: f.Kind(), FilePath: f.FilePath, Description: f.Description,
			Status: restdtos.ReviewEngineAnsweredFindingStatus(f.Status), Retired: f.Retired,
		}
		if showsRebuttal(f) {
			b.AlreadyAnswered[i].Rebuttal = f.RebuttalText
		}
	}
	for i, p := range a.Patterns {
		b.FalsePositivePatterns[i].Reason = p.Reason
	}
	for i, d := range a.Decisions {
		b.ArchDecisions[i] = restdtos.ReviewEngineArchDecision{PullRequest: int(d.PRNumber), Decision: d.Decision, RejectedAlternative: d.RejectedAlternative, ConventionConformance: d.ConventionConformance}
	}
	for i, f := range conventions.Files {
		b.Conventions.Files[i] = restdtos.ReviewEngineConventionsFile{Path: f.Path, BlobSha: f.BlobSHA, Content: f.Content, Truncated: f.Truncated}
	}
	if err := verdictwire.ValidateBundle(b); err != nil {
		return restdtos.ReviewEngineBundle{}, err
	}
	return b, nil
}

// showsRebuttal is whether the already-answered block shows f's rebuttal
// (reviewpost.RenderAlreadyAnsweredFacts): the bundle carries that one alone.
func showsRebuttal(f reviewpost.ReconciledFinding) bool {
	return f.Status == reviewpost.FindingStatusRebutted && f.RebuttalText != nil && strings.TrimSpace(*f.RebuttalText) != ""
}

// RenderBundle is the prompt of the attempt b was made from, the same bytes
// as that attempt's own (Attempt.Prompt). The conventions files are not in
// it: until the engine runs the passes, a reviewer reads those of its own
// working tree.
func RenderBundle(b restdtos.ReviewEngineBundle) string {
	a := Attempt{
		Request: Request{Text: b.Request.Text, PullRequest: PullRequest{Read: true}},
		Context: review.PreFetchedContext{
			Title: b.PullRequest.Title, Body: b.PullRequest.Body,
			DeepPath:            reviewtriage.ReviewDepth(b.Depth) == reviewtriage.DepthDeep,
			ReviewCostBudgetUSD: b.Budget.OptionalPassUsd, CostBudgetSafetyMarginPercent: b.Budget.SafetyMarginPercent,
		},
		Findings:  make([]reviewpost.ReconciledFinding, len(b.AlreadyAnswered)),
		Patterns:  make([]falsepositive.Pattern, len(b.FalsePositivePatterns)),
		Decisions: make([]knowledge.Candidate, len(b.ArchDecisions)),
	}
	if b.Diff != nil {
		a.Context.Diff, a.Context.DiffTruncated = b.Diff.Text, b.Diff.Truncated
	}
	if s := b.Stack; s != nil {
		a.Context.Stack = &review.StackContext{Position: s.Position, Size: s.Size, UltimateBaseRef: s.UltimateBaseRef}
		if s.UltimateBaseSha != nil {
			a.Context.Stack.UltimateBaseSHA = *s.UltimateBaseSha
		}
	}
	for i, f := range b.AlreadyAnswered {
		a.Findings[i] = reviewpost.ReconciledFinding{IdentityHash: f.Id, FilePath: f.FilePath, Description: f.Description, Status: reviewpost.FindingStatus(f.Status), RebuttalText: f.Rebuttal, Retired: f.Retired}
		if f.Kind != reviewpost.FindingKindGeneral {
			kind := reviewpost.SentinelKind(f.Kind)
			a.Findings[i].SentinelKind = &kind
		}
	}
	for i, p := range b.FalsePositivePatterns {
		a.Patterns[i].Reason = p.Reason
	}
	for i, d := range b.ArchDecisions {
		a.Decisions[i] = knowledge.Candidate{PRNumber: int32(d.PullRequest), Decision: d.Decision, RejectedAlternative: d.RejectedAlternative, ConventionConformance: d.ConventionConformance}
	}
	return a.render()
}

// orNull is s, nil for "".
func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

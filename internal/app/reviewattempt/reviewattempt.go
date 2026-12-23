// Package reviewattempt composes a review attempt (technical plan §8.2,
// §26.4): from a pull request already read and the words that asked for the
// review, everything the turn of that attempt is created with. The four
// lanes that create one call it: the GitHub mention and label, the web's
// re-review button, the automatic re-review and the re-run of a request owed
// to a person. What differs between them stays theirs: who may ask, when to
// decline, and which session the turn joins.
package reviewattempt

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	appreviewtriage "github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/reposource"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

// Composer composes review attempts from what its lane is wired with. A nil
// fetcher leaves its block out of the prompt.
type Composer struct {
	// Findings lists the pull request's findings already answered (§22.1).
	Findings reviewcontext.FindingsFetcher
	// Patterns lists the repository's learned false positives (§22.3).
	Patterns reviewcontext.FalsePositivePatternsFetcher
	// Decisions lists the repository's prior architecture decisions
	// (§31.6), and Ranker orders them; nil is the recency order.
	Decisions reviewcontext.ArchDecisionsFetcher
	Ranker    ports.KnowledgeRanker
	// Triage is what the depth decision reads (§26.3), and DeepModel the
	// deployment's model for a deep review, "" for none.
	Triage    appreviewtriage.Deps
	DeepModel string
	Timeouts  platform.Timeouts
}

// TriggerMention is the trigger of a review a person's mention asks for,
// whose turn records none (turns.request_trigger).
const TriggerMention = "mention"

// Request is one review asked for.
type Request struct {
	RepoFullName string
	PRNumber     int32
	// Trigger is what asked: TriggerMention, or the lane's own mark
	// (turn.RequestTriggerAuto, Label or Button).
	Trigger string
	// Text is what the prompt opens with after the context blocks: the
	// mention as written, or the lane's fixed sentence.
	Text string
	// PullRequest is what Read returned.
	PullRequest
}

// HeadSHA is the head a's diff was read at (turns.review_head_sha), nil when
// none was read.
func (a *Attempt) HeadSHA() *string {
	if a.Context.HeadSHA == "" {
		return nil
	}
	return &a.Context.HeadSHA
}

// PullRequest is a pull request as Read read it for a review, with its
// repository's conventions.
type PullRequest struct {
	Context review.PreFetchedContext
	// Read is whether it was read at all: with none, the prompt is the
	// blocks and the request's text alone, with no context and no verdict
	// instruction.
	Read bool
	// Conventions are the repository's, and ConventionsErr why they were
	// not read: no prompt shows them, so the review goes on without its
	// bundle (RefusedConventions). Neither is read without a head.
	Conventions    Conventions
	ConventionsErr error
}

// Host is the code host as a review attempt reads it (githubapi.Adapter).
type Host interface {
	reviewcontext.Fetcher
	ConventionsReader
}

// Attempt is a composed review attempt: what its prompt shows, that prompt,
// and what the turn that carries it records.
type Attempt struct {
	Request Request
	// Findings are the pull request's findings already answered, each
	// marked when its file left the diff, Patterns the repository's learned
	// false positives, and Decisions its prior architecture decisions, each
	// in the order its block lists them.
	Findings  []reviewpost.ReconciledFinding
	Patterns  []falsepositive.Pattern
	Decisions []knowledge.Candidate
	// Cuts is what was left out of them, and of the request and the
	// context, to stay within a bundle's bounds (Bound).
	Cuts Cuts
	// Prompt is what render makes of them.
	Prompt string
	// Context is the request's, with the three fields the depth sets
	// (reviewcontext.ApplyReviewDepth).
	Context review.PreFetchedContext
	// Depth is turns.review_depth and DepthDecision its record.
	Depth         string
	DepthDecision []byte
	// AuthoringModel is the model that wrote the pull request, "" when none
	// is known: what a deep review's counter-reviewer opposes (§26.4).
	AuthoringModel string
	// ModelID and Effort are the depth's, nil for the session's default.
	ModelID, Effort *string
	// KnowledgeMode and KnowledgeDecision record what prior decisions the
	// prompt shows; the latter is nil with no Decisions fetcher.
	KnowledgeMode     string
	KnowledgeDecision []byte
	// VerdictContext is the pull request's context a verdict is bound to
	// (§21.1), and GivenFindings the identities the already-answered block
	// lists, in its order, never nil (§22.1.2).
	VerdictContext []byte
	GivenFindings  []string
}

// errConventionsNotAsked is why a pull request read for no review attempt
// has no conventions.
var errConventionsNotAsked = errors.New("reviewattempt: the conventions were not read: no review attempt was asked for")

// Read reads repoFullName's pull request prNumber for a review
// (reviewcontext.Fetch), and, for a review attempt, its repository's
// conventions while the diff is fetched: only an attempt has a bundle, which
// alone carries them. attempt is whether the turn will be one, asked for by
// somebody who may. Its Read is false, with the context that says no read was made
// (review.InputReadNotFetched), when there is no host or the repository's
// name is not owner/name. A read that was made and failed is true, and its
// context says so.
func Read(ctx context.Context, logger *slog.Logger, host Host, timeouts platform.Timeouts, repoFullName string, prNumber int32, token string, stack *review.StackContext, attempt bool) PullRequest {
	notRead := PullRequest{Context: review.PreFetchedContext{InputRead: review.InputReadNotFetched}}
	if host == nil {
		return notRead
	}
	owner, repo, ok := reposource.SplitFullName(repoFullName)
	if !ok {
		logger.Warn("reviewattempt: could not split repo_full_name into owner/repo, the pull request is not read",
			"repo_full_name", repoFullName, "pr_number", prNumber)
		return notRead
	}
	pr := PullRequest{Read: true}
	if !attempt {
		pr.Context = reviewcontext.Fetch(ctx, logger, host, timeouts, owner, repo, prNumber, token, stack)
		pr.ConventionsErr = errConventionsNotAsked
		return pr
	}
	pr.Context = reviewcontext.Fetch(ctx, logger, host, timeouts, owner, repo, prNumber, token, stack, func(ctx context.Context, known review.PreFetchedContext) {
		pr.Conventions, pr.ConventionsErr = ReadConventions(ctx, host, timeouts, repoFullName, token, known)
	})
	return pr
}

// Compose composes the attempt req asks for. It never fails: each read
// degrades to a block left out, logged. Call it with no transaction open:
// listing the false-positive patterns counts a use of each
// (reviewcontext.FetchFalsePositivePatterns), which must not roll back with
// the turn.
//
// The depth is decided on req.Context, then floored at the depth the pull
// request was last reviewed at, "once deep, stays deep" (§24), unless an
// administrator set the repository to always_light: that choice outranks
// the history. It is applied to the context before the prompt is rendered,
// so the prompt asks for exactly what the verdict endpoint will require of
// the depth the turn records.
func (c Composer) Compose(ctx context.Context, logger *slog.Logger, req Request) Attempt {
	log := logger.With("repo_full_name", req.RepoFullName, "pr_number", req.PRNumber)
	pr := req.Context
	out := Attempt{Request: req, KnowledgeMode: knowledge.ModeA}

	decision, config, prior := appreviewtriage.ComputeDecision(ctx, c.Triage, req.RepoFullName, req.PRNumber, pr)
	provenance := appreviewtriage.ResolveProvenance(ctx, c.Triage, req.RepoFullName, req.PRNumber)
	out.AuthoringModel = provenance.AuthoringModel
	depth := decision.Depth
	if decision.Reason != reviewtriage.ReasonAlwaysLightConfig {
		depth = reviewtriage.Floor(depth, prior)
	}
	out.Depth = string(depth)
	out.ModelID, out.Effort = reviewtriage.ModelAndEffort(depth, c.DeepModel)
	if depth == reviewtriage.DepthDeep && c.DeepModel == "" {
		log.Info("reviewattempt: review routed deep but no deep-tier model configured (NARVI_REVIEW_MODEL_DEEP unset), it runs on the default model at forced high effort")
	}

	// The key prior decisions are matched on (§31.6), derived from the
	// changed paths once: the record a verdict's own decisions are stamped
	// from, and the query below, never disagree.
	tags := autoapproval.TagStrings(autoapproval.ClassifyChangedPaths(pr.ChangedPaths))
	roots := autoapproval.ClassifyChangedRoots(pr.ChangedPaths)
	out.DepthDecision = encode(log, "the depth decision", reviewtriage.NewDecisionRecord(decision, config, depth, provenance,
		out.ModelID, out.Effort, pr.ChangedFilesCount, pr.Diff == "", pr.DiffTruncated, tags, roots))
	out.VerdictContext = encode(log, "the verdict's context", reviewverdict.Context{
		BaseRef: pr.BaseRef, BaseSHA: pr.BaseSHA, AncestorChain: pr.AncestorChain, PolicyVersion: pr.PolicyVersion,
	})

	out.Patterns = reviewcontext.FetchFalsePositivePatterns(ctx, logger, c.Patterns, req.RepoFullName)
	if c.Decisions != nil {
		var injected knowledge.InjectedRecord
		out.Decisions, injected = reviewcontext.FetchPriorArchDecisions(ctx, logger, c.Decisions, c.Ranker, c.Timeouts, knowledge.Query{
			RepoFullName: req.RepoFullName, Tags: tags, Roots: roots, ChangedPaths: pr.ChangedPaths, Title: pr.Title, PRNumber: req.PRNumber,
		})
		out.KnowledgeDecision = encode(log, "the prior decisions shown", injected)
	}
	out.Findings = reviewpost.MarkRetired(reviewcontext.FetchAlreadyAnswered(ctx, logger, c.Findings, req.RepoFullName, req.PRNumber), pr.ChangedPaths, pr.DiffTruncated)
	out.Context = reviewcontext.ApplyReviewDepth(pr, config, depth)

	blocks := out.blocks()
	// Recorded for an empty prompt too, so the distribution is not that of
	// the turns that had something to show (§31.2).
	reviewcontext.RecordKnowledgeBlockTokens(ctx, blocks.Advisory, blocks.PriorDecisions)
	// One text for one attempt, with a bundle or without.
	out, out.Cuts = out.Bound()
	if !out.Cuts.none() {
		log.Warn("reviewattempt: the attempt was cut to a review engine bundle's bounds", "cuts", out.Cuts)
	}
	return out
}

// blocks are the context blocks a's prompt opens with.
func (a Attempt) blocks() reviewcontext.ReviewPromptBlocks {
	return reviewcontext.ReviewPromptBlocks{
		AlreadyAnswered: reviewpost.RenderAlreadyAnsweredFacts(a.Findings),
		PriorDecisions:  knowledge.RenderPriorDecisionsBlock(a.Decisions),
		Advisory:        falsepositive.RenderAdvisoryBlock(a.Patterns),
	}
}

// render is a's prompt, from its request, its lists and its context alone.
func (a Attempt) render() string {
	if !a.Request.Read {
		return reviewcontext.PrependReviewBlocks(a.blocks(), a.Request.Text)
	}
	return reviewcontext.ComposeReviewTurnPrompt(a.blocks(), a.Request.Text, a.Context)
}

// identities are findings' identity hashes, in order, never nil.
func identities(findings []reviewpost.ReconciledFinding) []string {
	out := make([]string, len(findings))
	for i, f := range findings {
		out[i] = f.IdentityHash
	}
	return out
}

// encode is v as JSON for one of the turn's records, nil, logged, when it
// does not encode: the turn is then created without that record.
func encode(logger *slog.Logger, what string, v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		logger.Warn("reviewattempt: encoding failed, the turn will not record it", "what", what, "error", err)
		return nil
	}
	return raw
}

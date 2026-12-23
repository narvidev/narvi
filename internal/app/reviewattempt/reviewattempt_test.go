package reviewattempt_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/app/reviewattempt"
	"github.com/narvidev/narvi/internal/app/reviewcontext"
	"github.com/narvidev/narvi/internal/domain/falsepositive"
	"github.com/narvidev/narvi/internal/domain/knowledge"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

// stores answers each list the composer reads, and keeps what the prior
// decisions were asked for.
type stores struct {
	tags, roots []string
	askedPR     int32
}

var (
	finding  = sqlcgen.ReviewFinding{IdentityHash: "h-live", FilePath: "internal/live.go", Description: "No upper bound.", Status: "open"}
	gone     = sqlcgen.ReviewFinding{IdentityHash: "h-gone", FilePath: "internal/gone.go", Description: "Left the diff.", Status: "open"}
	decision = knowledge.Candidate{ID: "v1:0", PRNumber: 7, Decision: "Retries live in one helper.", RejectedAlternative: "A loop per call.", ConventionConformance: "Follows it."}
)

func (s *stores) ListOpenAndRebutted(context.Context, string, int32) ([]sqlcgen.ReviewFinding, error) {
	return []sqlcgen.ReviewFinding{gone, finding}, nil
}

func (s *stores) ListActive(context.Context, string) ([]sqlcgen.ReviewFalsePositivePattern, error) {
	return []sqlcgen.ReviewFalsePositivePattern{{Reason: "A bounded loop is not unbounded."}}, nil
}

func (s *stores) IncrementHitCount(context.Context, []pgtype.UUID) error { return nil }

func (s *stores) ListGatedArchDecisions(_ context.Context, _ string, excludePR int32, tags, roots []string, _ int32) ([]knowledge.Candidate, error) {
	s.askedPR, s.tags, s.roots = excludePR, tags, roots
	return []knowledge.Candidate{decision}, nil
}

func (s *stores) ListRecentArchDecisions(context.Context, string, int32, int32) ([]knowledge.Candidate, error) {
	return nil, errors.New("the gate answered; the fallback must not be asked")
}

// TestCompose pins what an attempt is composed of: the one composition every
// lane's prompt is, at the depth the turn records; the blocks and the
// request alone when the pull request was not read; and records that agree
// with the prompt and with each other.
func TestCompose(t *testing.T) {
	small := review.PreFetchedContext{
		Diff:  "diff --git a/internal/live.go b/internal/live.go\n--- a/internal/live.go\n+++ b/internal/live.go\n@@ -1 +1 @@\n-a\n+b\n",
		Title: "feat: retry", Body: "Adds a retry.", HeadSHA: "head", BaseRef: "main", BaseSHA: "base", PolicyVersion: 3,
		AncestorChain: []review.AncestorLink{{Ref: "main", SHA: "ancestor"}},
		Additions:     1, Deletions: 1, ChangedFilesCount: 1, ChangedPaths: []string{"internal/live.go"}, InputRead: review.InputReadComplete,
	}
	cut := small
	cut.DiffTruncated, cut.InputRead = true, review.InputReadDiffTruncated
	unread := review.PreFetchedContext{InputRead: review.InputReadNotFetched}
	const deepModel = "anthropic/claude-opus-4-5"
	for _, tc := range []struct {
		name      string
		pr        review.PreFetchedContext
		read      bool
		noStores  bool
		deepModel string
		wantDepth reviewtriage.ReviewDepth
		wantModel string // "" for the session's default
	}{
		{name: "a small change", pr: small, read: true, deepModel: deepModel, wantDepth: reviewtriage.DepthLight},
		{name: "a diff cut short", pr: cut, read: true, deepModel: deepModel, wantDepth: reviewtriage.DepthDeep, wantModel: deepModel},
		{name: "a read that failed", pr: unread, read: true, deepModel: deepModel, wantDepth: reviewtriage.DepthDeep, wantModel: deepModel},
		{name: "a read that failed, no deep model", pr: unread, read: true, wantDepth: reviewtriage.DepthDeep},
		{name: "not read", pr: unread, deepModel: deepModel, wantDepth: reviewtriage.DepthDeep, wantModel: deepModel},
		{name: "no list to read", pr: small, read: true, noStores: true, wantDepth: reviewtriage.DepthLight},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lists := &stores{}
			composer := reviewattempt.Composer{DeepModel: tc.deepModel, Timeouts: platform.DefaultTimeouts()}
			var blocks reviewcontext.ReviewPromptBlocks
			if !tc.noStores {
				composer.Findings, composer.Patterns, composer.Decisions = lists, lists, lists
				blocks = reviewcontext.ReviewPromptBlocks{
					AlreadyAnswered: reviewpost.RenderAlreadyAnsweredFacts(reviewpost.MarkRetired([]reviewpost.ReconciledFinding{
						{IdentityHash: gone.IdentityHash, FilePath: gone.FilePath, Description: gone.Description, Status: reviewpost.FindingStatusOpen},
						{IdentityHash: finding.IdentityHash, FilePath: finding.FilePath, Description: finding.Description, Status: reviewpost.FindingStatusOpen},
					}, tc.pr.ChangedPaths, tc.pr.DiffTruncated)),
					PriorDecisions: knowledge.RenderPriorDecisionsBlock([]knowledge.Candidate{decision}),
					Advisory:       falsepositive.RenderAdvisoryBlock([]falsepositive.Pattern{{Reason: "A bounded loop is not unbounded."}}),
				}
			}
			got := composer.Compose(context.Background(), discard, reviewattempt.Request{RepoFullName: "acme/widgets", PRNumber: 12, Text: "please review", PullRequest: reviewattempt.PullRequest{Context: tc.pr, Read: tc.read}})

			if got.Depth != string(tc.wantDepth) || (got.ModelID == nil) != (tc.wantModel == "") || (got.ModelID != nil && *got.ModelID != tc.wantModel) || (got.Effort != nil) != (tc.wantDepth == reviewtriage.DepthDeep) {
				t.Errorf("depth %s, model %v, effort %v; want %s, %q and an effort on the deep path alone", got.Depth, got.ModelID, got.Effort, tc.wantDepth, tc.wantModel)
			}
			at := reviewcontext.ApplyReviewDepth(tc.pr, reviewtriage.DefaultConfig(), tc.wantDepth)
			if !reflect.DeepEqual(got.Context, at) {
				t.Errorf("context = %+v, want the request's at the depth: %+v", got.Context, at)
			}
			want := reviewcontext.PrependReviewBlocks(blocks, "please review")
			if tc.read {
				want = reviewcontext.ComposeReviewTurnPrompt(blocks, "please review", at)
			}
			if got.Prompt != want {
				t.Errorf("prompt =\n%s\nwant\n%s", got.Prompt, want)
			}

			var depth reviewtriage.DecisionRecord
			var verdict reviewverdict.Context
			if err := errors.Join(json.Unmarshal(got.DepthDecision, &depth), json.Unmarshal(got.VerdictContext, &verdict)); err != nil {
				t.Fatal(err)
			}
			if string(depth.Depth) != got.Depth || depth.ChangedFilesCount != tc.pr.ChangedFilesCount || depth.DiffEmpty != (tc.pr.Diff == "") || depth.DiffTruncated != tc.pr.DiffTruncated ||
				depth.ResolvedModelID != tc.wantModel || (depth.ResolvedEffort != "") != (got.Effort != nil) {
				t.Errorf("the depth decision records %+v", depth)
			}
			if want := (reviewverdict.Context{BaseRef: tc.pr.BaseRef, BaseSHA: tc.pr.BaseSHA, AncestorChain: tc.pr.AncestorChain, PolicyVersion: tc.pr.PolicyVersion}); !reflect.DeepEqual(verdict, want) {
				t.Errorf("the verdict's context is %+v, want %+v", verdict, want)
			}
			if got.KnowledgeMode != knowledge.ModeA || got.GivenFindings == nil {
				t.Errorf("knowledge mode %q, given findings %#v; want A and never nil", got.KnowledgeMode, got.GivenFindings)
			}
			if tc.noStores {
				if got.KnowledgeDecision != nil || len(got.GivenFindings) != 0 {
					t.Errorf("with no list, recorded decisions %s and findings %v", got.KnowledgeDecision, got.GivenFindings)
				}
				return
			}
			var shown knowledge.InjectedRecord
			if err := json.Unmarshal(got.KnowledgeDecision, &shown); err != nil || !slices.Equal(shown.IDs, []string{decision.ID}) {
				t.Errorf("recorded decisions %s (%v), want %s", got.KnowledgeDecision, err, decision.ID)
			}
			if !slices.Equal(got.GivenFindings, []string{gone.IdentityHash, finding.IdentityHash}) {
				t.Errorf("given findings %v, want both, in the block's order", got.GivenFindings)
			}
			if lists.askedPR != 12 || !slices.Equal(lists.tags, depth.ArchDecisionTags) || !slices.Equal(lists.roots, depth.ArchDecisionRoots) {
				t.Errorf("decisions asked for #%d by %v and %v; the turn records %v and %v", lists.askedPR, lists.tags, lists.roots, depth.ArchDecisionTags, depth.ArchDecisionRoots)
			}
		})
	}
}

// lastFirst is a ranker of its own order: the last candidate first.
type lastFirst struct{}

func (lastFirst) Name() string { return "last-first" }

func (lastFirst) Score(_ context.Context, _ knowledge.Query, cands []knowledge.Candidate) ([]float64, error) {
	scores := make([]float64, len(cands))
	for i := range scores {
		scores[i] = float64(i)
	}
	return scores, nil
}

// twoDecisions is stores with a second decision to order.
type twoDecisions struct{ stores }

func (*twoDecisions) ListGatedArchDecisions(context.Context, string, int32, []string, []string, int32) ([]knowledge.Candidate, error) {
	return []knowledge.Candidate{decision, {ID: "v2:0", PRNumber: 9, Decision: "One queue."}}, nil
}

// TestCompose_ItsRanker pins that the decisions are ordered by the ranker
// the composer was given, in the prompt and in the record, which names it.
func TestCompose_ItsRanker(t *testing.T) {
	got := reviewattempt.Composer{Decisions: &twoDecisions{}, Ranker: lastFirst{}, Timeouts: platform.DefaultTimeouts()}.
		Compose(context.Background(), discard, reviewattempt.Request{RepoFullName: "acme/widgets", PRNumber: 12, Text: "please review"})
	var shown knowledge.InjectedRecord
	if err := json.Unmarshal(got.KnowledgeDecision, &shown); err != nil || shown.Ranker != "last-first" || !slices.Equal(shown.IDs, []string{"v2:0", decision.ID}) {
		t.Errorf("recorded %s (%v), want last-first's order", got.KnowledgeDecision, err)
	}
	if queue, helper := strings.Index(got.Prompt, "One queue."), strings.Index(got.Prompt, decision.Decision); queue < 0 || helper < queue {
		t.Errorf("the prompt shows the decisions at %d and %d, want last-first's order", queue, helper)
	}
}

// TestCompose_RecordsItsBlocksSize pins the gauge of the knowledge blocks
// (§31.2): one point for each component per composition, sized on the blocks
// rendered.
func TestCompose_RecordsItsBlocksSize(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	before := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(before); _ = provider.Shutdown(context.Background()) })

	lists := &stores{}
	reviewattempt.Composer{Patterns: lists, Decisions: lists, Timeouts: platform.DefaultTimeouts()}.
		Compose(context.Background(), discard, reviewattempt.Request{RepoFullName: "acme/widgets", PRNumber: 12, Text: "please review"})

	advisory := int64(len(falsepositive.RenderAdvisoryBlock([]falsepositive.Pattern{{Reason: "A bounded loop is not unbounded."}})) / 4)
	decisions := int64(len(knowledge.RenderPriorDecisionsBlock([]knowledge.Candidate{decision})) / 4)
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if histogram, ok := m.Data.(metricdata.Histogram[int64]); ok && m.Name == "knowledge_block_tokens_estimated" {
				for _, point := range histogram.DataPoints {
					for _, attribute := range point.Attributes.ToSlice() {
						got[attribute.Value.AsString()] = point.Sum
					}
				}
			}
		}
	}
	if got["false_positive_patterns"] != advisory || got["arch_decisions"] != decisions || got["total"] < advisory+decisions || advisory == 0 || decisions == 0 {
		t.Errorf("recorded %v, want %d for the patterns, %d for the decisions and at least their sum in all", got, advisory, decisions)
	}
}

// reader is a code host that answers one pull request, or err.
type reader struct {
	err         error
	filesErr    error
	owner, repo string
	number      int32
	token       string
	files       atomic.Int32 // how many were asked for
}

func (r *reader) GetPullRequest(_ context.Context, owner, repo string, number int32, token string) (githubapi.PullRequest, error) {
	r.owner, r.repo, r.number, r.token = owner, repo, number, token
	return githubapi.PullRequest{HeadSHA: "head", BaseRef: "main", Title: "t"}, r.err
}

func (*reader) GetCompareDiff(context.Context, string, string, string, string, string) (string, bool, error) {
	return "", false, nil
}

func (*reader) ResolveBranchSHA(context.Context, ports.ResolveBranchSHASpec) (string, string, error) {
	return "base", "main", nil
}

func (r *reader) GetTextFile(_ context.Context, _, _, path, ref, token string, _ int) (githubapi.TextFile, bool, error) {
	r.files.Add(1)
	if r.filesErr != nil {
		return githubapi.TextFile{}, false, r.filesErr
	}
	return githubapi.TextFile{BlobSHA: ref + " as " + token, Content: "Rules.\n", Whole: true}, path == "AGENTS.md", nil
}

// TestRead_Conventions pins that a pull request read for a review comes with
// its repository's conventions, or with why they could not be read, and that
// neither is asked for once its head is unknown, or for no review attempt.
func TestRead_Conventions(t *testing.T) {
	read := func(host *reader) reviewattempt.PullRequest {
		return reviewattempt.Read(context.Background(), discard, host, platform.DefaultTimeouts(), "acme/widgets", 12, "bot-token", nil, true)
	}
	if pr := read(&reader{}); pr.ConventionsErr != nil || pr.Conventions.SHA != "base" || len(pr.Conventions.Files) != 1 || pr.Conventions.Files[0].BlobSHA != "base as bot-token" {
		t.Errorf("read %+v (%v), want AGENTS.md at the default branch, as the bot", pr.Conventions, pr.ConventionsErr)
	}
	failed := errors.New("502")
	if pr := read(&reader{filesErr: failed}); !errors.Is(pr.ConventionsErr, failed) || pr.Context.HeadSHA != "head" || !pr.Read {
		t.Errorf("a failed read of the conventions gives %+v", pr)
	}
	if pr := read(&reader{err: failed, filesErr: failed}); pr.ConventionsErr != nil || !pr.Read {
		t.Errorf("with no head, the conventions are read too: %+v", pr)
	}
	host := &reader{}
	pr := reviewattempt.Read(context.Background(), discard, host, platform.DefaultTimeouts(), "acme/widgets", 12, "bot-token", nil, false)
	if pr.ConventionsErr == nil || host.files.Load() != 0 || pr.Context.HeadSHA != "head" || !pr.Read {
		t.Errorf("for no attempt, %d files are read, and the pull request is %+v; want none, and the reason", host.files.Load(), pr)
	}
}

// silentFiles is a code host that never answers for a file, and answers for
// the diff once a file was asked for.
type silentFiles struct {
	reader
	asked chan struct{}
	once  sync.Once
}

func (s *silentFiles) GetTextFile(ctx context.Context, _, _, _, _, _ string, _ int) (githubapi.TextFile, bool, error) {
	s.once.Do(func() { close(s.asked) })
	<-ctx.Done()
	return githubapi.TextFile{}, false, ctx.Err()
}

func (s *silentFiles) GetCompareDiff(ctx context.Context, _, _, _, _, _ string) (string, bool, error) {
	select {
	case <-s.asked:
		return "diff --git a/x.go b/x.go\n", false, nil
	case <-ctx.Done():
		return "", false, ctx.Err()
	}
}

// TestRead_ConventionsThatNeverCome pins that the conventions are read while
// the diff is, and that a code host that never answers for them costs the
// review their own bound and nothing else.
func TestRead_ConventionsThatNeverCome(t *testing.T) {
	timeouts := platform.DefaultTimeouts()
	timeouts.GitHubConventionsTimeout, timeouts.GitHubPRDiffTimeout = 50*time.Millisecond, 10*time.Second
	start := time.Now()
	pr := reviewattempt.Read(context.Background(), discard, &silentFiles{asked: make(chan struct{})}, timeouts, "acme/widgets", 12, "bot-token", nil, true)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the read took %v, so the diff waited for the conventions or they were not bounded", took)
	}
	if pr.Context.Diff == "" || pr.Context.HeadSHA != "head" || !errors.Is(pr.ConventionsErr, context.DeadlineExceeded) {
		t.Errorf("read %+v (%v), want the pull request, and conventions out of time", pr.Context, pr.ConventionsErr)
	}
}

// composedWith is the attempt text asks for, on the lists of stores.
func composedWith(t *testing.T, text string) reviewattempt.Attempt {
	t.Helper()
	lists := &stores{}
	return reviewattempt.Composer{Findings: lists, Patterns: lists, Decisions: lists, Timeouts: platform.DefaultTimeouts()}.
		Compose(context.Background(), discard, reviewattempt.Request{RepoFullName: "acme/widgets", PRNumber: 12, Text: text, PullRequest: reviewattempt.PullRequest{Read: true}})
}

// TestRead pins when a pull request counts as read: whenever the code host
// could be asked, whatever it answered.
func TestRead(t *testing.T) {
	for _, tc := range []struct {
		name      string
		host      *reader
		repo      string
		wantRead  bool
		wantInput review.InputRead
		wantHead  string
	}{
		{"read", &reader{}, "acme/widgets", true, review.InputReadEmpty, "head"},
		{"the read fails", &reader{err: errors.New("502")}, "acme/widgets", true, review.InputReadPRUnreadable, ""},
		{"no code host", nil, "acme/widgets", false, review.InputReadNotFetched, ""},
		{"not owner/name", &reader{}, "widgets", false, review.InputReadNotFetched, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var host reviewattempt.Host
			if tc.host != nil {
				host = tc.host
			}
			stack := &review.StackContext{Position: 1, Size: 2}
			pr := reviewattempt.Read(context.Background(), discard, host, platform.DefaultTimeouts(), tc.repo, 12, "bot-token", stack, true)
			got, read := pr.Context, pr.Read
			if read != tc.wantRead || got.InputRead != tc.wantInput || got.HeadSHA != tc.wantHead {
				t.Fatalf("read %v, input %s, head %q; want %v, %s, %q", read, got.InputRead, got.HeadSHA, tc.wantRead, tc.wantInput, tc.wantHead)
			}
			if tc.wantRead && (tc.host.owner != "acme" || tc.host.repo != "widgets" || tc.host.number != 12 || tc.host.token != "bot-token" || got.Stack != stack) {
				t.Errorf("asked %+v with stack %v", tc.host, got.Stack)
			}
		})
	}
}

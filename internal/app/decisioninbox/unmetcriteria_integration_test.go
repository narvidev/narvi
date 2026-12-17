//go:build integration

package decisioninbox_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	decisioninboxdomain "github.com/narvidev/narvi/internal/domain/decisioninbox"
	"github.com/narvidev/narvi/internal/domain/handoff"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
)

var unmetTokenKey = []byte("01234567890123456789012345678901")

// unmetRig is one subtest's world: its own fake code host, its own actor,
// so a Build lists that subtest's rows alone and its degraded flag is that
// subtest's.
type unmetRig struct {
	*revalidateStores
	actorGitHubID string
	actor         sqlcgen.User
	repoFullName  string
}

func newUnmetRig(ctx context.Context, t *testing.T, pool *pgxpool.Pool, name string) *unmetRig {
	t.Helper()
	rs := newRevalidateStores(pool)
	actorGitHubID := "unmet-" + name
	return &unmetRig{
		revalidateStores: rs,
		actorGitHubID:    actorGitHubID,
		actor:            decisionInboxActorFixture(ctx, t, pool, actorGitHubID+"@example.com", actorGitHubID, unmetTokenKey),
		repoFullName:     "acme/unmet-" + name,
	}
}

func (r *unmetRig) build(ctx context.Context, t *testing.T, host ports.SourceControl) decisioninbox.Result {
	t.Helper()
	deps := r.deps
	deps.SCMCache = decisioninbox.NewSCMCache(host, platform.DefaultTimeouts())
	deps.TokenEncryptionKey = unmetTokenKey
	result, err := decisioninbox.Build(ctx, deps, r.actor.ID, authz.RoleMaintainer, time.Now())
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	return result
}

func (r *unmetRig) row(t *testing.T, result decisioninbox.Result, number int) *decisioninbox.Item {
	t.Helper()
	item := findItemByPR(result.Items, number)
	if item == nil {
		t.Fatalf("PR #%d missing from the inbox", number)
	}
	return item
}

func listedCriteria(unmet []autoapproval.UnmetCriterion) []string {
	out := make([]string, 0, len(unmet))
	for _, u := range unmet {
		entry := string(u.Criterion) + "/" + string(u.Kind)
		if u.Waived {
			entry += "/waived"
		}
		out = append(out, entry)
	}
	return out
}

// closedPool is a pool on the test database, already closed: a store
// built on it fails every read.
func closedPool(ctx context.Context, t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	closed, err := pgxpool.New(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a second pool: %v", err)
	}
	closed.Close()
	return closed
}

func seedOpenFinding(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repoFullName string, prNumber int) {
	t.Helper()
	if _, err := narvipg.NewReviewFindingStore(pool).Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName, PrNumber: int32(prNumber), IdentityHash: "open-" + strconv.Itoa(prNumber),
		Severity: "high", FilePath: "internal/foo.go", Description: "an open finding",
	}); err != nil {
		t.Fatalf("seed open finding: %v", err)
	}
}

func acceptLatestVerdict(ctx context.Context, t *testing.T, pool *pgxpool.Pool, rs *revalidateStores, repoFullName string, prNumber int, acceptedBy pgtype.UUID) {
	t.Helper()
	record, hasVerdict, err := appreviewverdict.GetLatest(ctx, rs.deps.ReviewVerdict, repoFullName, int32(prNumber))
	if err != nil || !hasVerdict {
		t.Fatalf("GetLatest: hasVerdict=%v err=%v", hasVerdict, err)
	}
	var verdictID pgtype.UUID
	if err := verdictID.Scan(record.ID); err != nil {
		t.Fatalf("scan verdict id: %v", err)
	}
	if _, _, err := appreviewverdict.Accept(ctx, rs.deps.ReviewVerdict.Acceptances, appreviewverdict.AcceptInput{
		RepoFullName: repoFullName, PRNumber: int32(prNumber), VerdictID: verdictID,
		AttemptID: seedReviewAttemptTurn(ctx, t, pool), HeadSHA: record.HeadSHA, Context: record.Context,
		Reason: string(autoapproval.ReasonNotShippableAuto), Justification: "Accepted for this one pull request.",
		AcceptedBy: acceptedBy,
	}); err != nil {
		t.Fatalf("Accept() error = %v", err)
	}
}

func seedReleaseCut(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repoFullName string, prNumber int) {
	t.Helper()
	session, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	if _, err := narvipg.NewReleaseManifestCheckStore(pool).Insert(ctx, sqlcgen.InsertReleaseManifestCheckParams{
		SessionID: session.ID, RepoFullName: repoFullName, PrNumber: int32(prNumber), BaseRef: "main", HeadRef: "release/2026.12.16",
		AggregateReviewTriggerReasons: []byte(`[]`), Findings: []byte(`[]`), MergedPrs: []byte(`[]`),
	}); err != nil {
		t.Fatalf("insert release manifest check: %v", err)
	}
}

// TestBuild_UnmetCriteria pins the read model's one merge assessment per
// row (§21.2): what each row lists, and every field read from that list.
func TestBuild_UnmetCriteria(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	// The row's exit: CI still running and an open finding are both
	// listed, the finding from the review, CI as waiting.
	t.Run("RunningCIAndOpenFindingRowListsBoth", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "running-ci-and-finding")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 1)
		pr.CIConclusion = ports.CIConclusionPending
		r.replaceTargetPR(r.actorGitHubID, pr)
		seedOpenFinding(ctx, t, pool, r.repoFullName, pr.Number)

		item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
		if item.Kind != decisioninboxdomain.KindNeedsReview {
			t.Errorf("Kind = %s, want needs_review", item.Kind)
		}
		if got, want := listedCriteria(item.UnmetCriteria), []string{"open_findings/review", "ci/waiting"}; !slices.Equal(got, want) {
			t.Errorf("UnmetCriteria = %v, want %v", got, want)
		}
	})

	t.Run("ReadyRowListsNothing", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "ready")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 2)
		item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
		if item.Kind != decisioninboxdomain.KindReadyToMerge || len(item.UnmetCriteria) != 0 {
			t.Errorf("Kind = %s, UnmetCriteria = %v, want ready_to_merge and nothing listed", item.Kind, listedCriteria(item.UnmetCriteria))
		}
	})

	// An accepted pull request lists what its acceptance waived, so it
	// stays needs_review, its Merge offered through AcceptanceMergeable.
	t.Run("AcceptedRowListsWaivedEntries", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "accepted")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 3)
		seedNotShippableAutoVerdict(ctx, t, pool, r.repoFullName, int32(pr.Number), pr.HeadSHA)
		acceptLatestVerdict(ctx, t, pool, r.revalidateStores, r.repoFullName, pr.Number, r.actor.ID)

		item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
		if got, want := listedCriteria(item.UnmetCriteria), []string{"shippable/review/waived"}; !slices.Equal(got, want) {
			t.Errorf("UnmetCriteria = %v, want %v", got, want)
		}
		if item.Kind != decisioninboxdomain.KindNeedsReview || !item.AcceptanceMergeable || item.AcceptanceMergeBlockedReason != "" {
			t.Errorf("Kind = %s, AcceptanceMergeable = %v, blocked %q; want needs_review, mergeable, no reason", item.Kind, item.AcceptanceMergeable, item.AcceptanceMergeBlockedReason)
		}
	})

	// The read model is marked degraded when a failed read is all that
	// refuses a row, so a retry could decide it -- and not when something
	// else the engine decides refuses it too.
	t.Run("DegradedOnlyWhenARetryCouldDecide", func(t *testing.T) {
		for _, tc := range []struct {
			name             string
			requiredMissing  bool
			wantDegraded     bool
			wantListedSuffix []string
		}{
			{"a failed live read alone", false, true, nil},
			{"a failed live read beside a required check not reported", true, false, []string{"required_check/waiting"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := newUnmetRig(ctx, t, pool, "degraded-"+strconv.FormatBool(tc.requiredMissing))
				pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 4)
				r.sourceControl.resolveBranchSHAErr = errors.New("code host: http 502")
				if tc.requiredMissing {
					r.sourceControl.requiredChecksByBranch = map[string][]ports.RequiredCheck{pr.BaseRef: {{Name: "ci/slow-external"}}}
				}
				result := r.build(ctx, t, r.sourceControl)
				item := r.row(t, result, pr.Number)
				want := append([]string{"verdict_current/unread"}, tc.wantListedSuffix...)
				if got := listedCriteria(item.UnmetCriteria); !slices.Equal(got, want) {
					t.Errorf("UnmetCriteria = %v, want %v", got, want)
				}
				if result.SCMFetchFailed != tc.wantDegraded {
					t.Errorf("SCMFetchFailed = %v, want %v", result.SCMFetchFailed, tc.wantDegraded)
				}
			})
		}
	})

	// A pull request no platform session authored needs a person; only a
	// store error reads as not read.
	t.Run("NotPlatformAuthoredNeedsAPerson", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "not-platform-authored")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 10)
		pr.HTMLURL = "https://github.com/" + r.repoFullName + "/pull/never-recorded"
		r.replaceTargetPR(r.actorGitHubID, pr)

		item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
		if got, want := listedCriteria(item.UnmetCriteria), []string{"platform_authored/needs_person"}; !slices.Equal(got, want) {
			t.Errorf("UnmetCriteria = %v, want %v", got, want)
		}
	})

	// A store error reading platform authorship is listed as not read,
	// never as "not authored by a platform session".
	t.Run("PlatformAuthorshipStoreErrorIsUnread", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "authorship-store-error")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 5)
		r.deps.Artifacts = narvipg.NewArtifactStore(closedPool(ctx, t, pool))

		item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
		if got, want := listedCriteria(item.UnmetCriteria), []string{"platform_authored/unread"}; !slices.Equal(got, want) {
			t.Errorf("UnmetCriteria = %v, want %v", got, want)
		}
	})

	// A store error counting the open findings fails closed: on a row
	// that is otherwise ready, the count is listed as not read, alone,
	// and the row is never offered as ready to merge.
	t.Run("FindingsCountStoreErrorIsListedUnread", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "findings-store-error")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 15)
		r.deps.ReviewFindings = narvipg.NewReviewFindingStore(closedPool(ctx, t, pool))

		item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
		if got, want := listedCriteria(item.UnmetCriteria), []string{"open_findings/unread"}; !slices.Equal(got, want) {
			t.Errorf("UnmetCriteria = %v, want %v", got, want)
		}
		if item.Kind != decisioninboxdomain.KindNeedsReview {
			t.Errorf("Kind = %s, want needs_review", item.Kind)
		}
	})

	// A store error reading the verdict, or the settings it is judged
	// by, is listed as the verdict not read, never as "no verdict". With
	// the settings unread, the built-in settings judge the size and the
	// paths, for the display only: a pull request with a few files under
	// the built-in threshold lists the verdict alone, never its size.
	t.Run("VerdictStoreErrorIsListedUnread", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			breakStore func(r *unmetRig, closed *pgxpool.Pool)
			want       string
		}{
			{"the verdict", func(r *unmetRig, closed *pgxpool.Pool) {
				r.deps.ReviewVerdict.ReviewVerdicts = narvipg.NewReviewVerdictStore(closed)
			}, "this pull request's review verdict could not be read"},
			{"the eligibility settings", func(r *unmetRig, closed *pgxpool.Pool) {
				r.deps.ReviewVerdict.RepoSettings = narvipg.NewRepoSettingsStore(closed)
			}, "this repository's auto-approval settings could not be read"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := newUnmetRig(ctx, t, pool, "store-error-"+strings.ReplaceAll(tc.name, " ", "-"))
				pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 9)
				pr.ChangedFiles = []string{"internal/foo/foo.go", "internal/foo/foo_test.go", "docs/notes.md"}
				pr.ChangedFilesCount = len(pr.ChangedFiles)
				r.replaceTargetPR(r.actorGitHubID, pr)
				tc.breakStore(r, closedPool(ctx, t, pool))

				item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
				if len(item.UnmetCriteria) != 1 || item.UnmetCriteria[0].Criterion != autoapproval.CriterionVerdictCurrent ||
					item.UnmetCriteria[0].Kind != autoapproval.CriterionKindUnread || string(item.UnmetCriteria[0].Reason) != tc.want {
					t.Errorf("UnmetCriteria = %+v, want verdict_current unread %q alone", item.UnmetCriteria, tc.want)
				}
				if item.Kind != decisioninboxdomain.KindNeedsReview {
					t.Errorf("Kind = %s, want needs_review", item.Kind)
				}
			})
		}
	})

	// A verdict about an earlier commit has no base worth comparing: the
	// live freshness read is never made for it.
	t.Run("NoLiveFreshnessReadForStaleVerdict", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "stale")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 6)
		pr.HeadSHA = "sha-pushed-since-the-verdict"
		r.replaceTargetPR(r.actorGitHubID, pr)
		host := newCountingCodeHost(r.sourceControl)

		item := r.row(t, r.build(ctx, t, host), pr.Number)
		if got, want := listedCriteria(item.UnmetCriteria), []string{"verdict_current/review"}; !slices.Equal(got, want) {
			t.Errorf("UnmetCriteria = %v, want %v", got, want)
		}
		reads := host.take()
		if reads["ResolveBranchSHA"] != 0 || reads["IsAncestor"] != 0 {
			t.Errorf("freshness reads = %v, want none for a stale verdict", reads)
		}
	})

	t.Run("ReleaseCutRowListsItAlone", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "release-cut")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 7)
		pr.CIConclusion = ports.CIConclusionFailure
		r.replaceTargetPR(r.actorGitHubID, pr)
		seedReleaseCut(ctx, t, pool, r.repoFullName, pr.Number)
		r.deps.ReleaseManifestChecks = narvipg.NewReleaseManifestCheckStore(pool)

		item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
		if got, want := listedCriteria(item.UnmetCriteria), []string{"release_cut/needs_person"}; !slices.Equal(got, want) {
			t.Errorf("UnmetCriteria = %v, want %v", got, want)
		}
		if item.Kind != decisioninboxdomain.KindNeedsReview {
			t.Errorf("Kind = %s, want needs_review", item.Kind)
		}
	})

	t.Run("HandoffRowListsItAlone", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "handoff")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 8)
		pr.Labels = append(pr.Labels, handoff.Label)
		pr.CIConclusion = ports.CIConclusionFailure
		r.replaceTargetPR(r.actorGitHubID, pr)

		item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
		if got, want := listedCriteria(item.UnmetCriteria), []string{"handoff/needs_person"}; !slices.Equal(got, want) {
			t.Errorf("UnmetCriteria = %v, want %v", got, want)
		}
		if item.Kind != decisioninboxdomain.KindAwaitingApproval {
			t.Errorf("Kind = %s, want awaiting_approval", item.Kind)
		}
	})
}

// getOpenPRHost serves GetOpenPR from the fake's open pull requests, so
// the auto-merge worker's revalidation runs against the same rows.
type getOpenPRHost struct {
	*fakeDecisionInboxSourceControl
}

func (h getOpenPRHost) GetOpenPR(_ context.Context, owner, repo string, number int, _ string) (ports.OpenPR, bool, error) {
	for _, prs := range h.openPRsByExternalID {
		for _, pr := range prs {
			if pr.Owner == owner && pr.Repo == repo && pr.Number == number {
				return pr, true, nil
			}
		}
	}
	return ports.OpenPR{}, false, nil
}

// TestRevalidate_UnmetCriteria pins the Merge click's and the auto-merge
// worker's one merge assessment: every unmet criterion named, and the
// release cut refused on both (owner decision, 2026-12-16).
func TestRevalidate_UnmetCriteria(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	// A release cut that meets every other criterion merged on a click or
	// a worker tick before: both now refuse it, naming it alone.
	t.Run("ReleaseCutRefusedOnClickAndWorker", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "release-cut-merge")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 11)
		deps := r.deps
		ok, _, _, _, _, err := revalidateForMerge(ctx, deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
		if err != nil || !ok {
			t.Fatalf("fixture: RevalidateForMerge() = (%v, %v), want an eligible pull request before the release cut", ok, err)
		}
		seedReleaseCut(ctx, t, pool, r.repoFullName, pr.Number)
		deps.ReleaseManifestChecks = narvipg.NewReleaseManifestCheckStore(pool)

		click, err := decisioninbox.RevalidateForMerge(ctx, deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
		if err != nil {
			t.Fatalf("RevalidateForMerge() error = %v", err)
		}
		worker, err := decisioninbox.RevalidateForAutoMerge(ctx, deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
		if err != nil {
			t.Fatalf("RevalidateForAutoMerge() error = %v", err)
		}
		wantReason := "this pull request does not meet the merge criteria: " + string(autoapproval.ReasonReleaseCut)
		for name, res := range map[string]decisioninbox.RevalidateResult{"the click": click, "the worker": worker} {
			if res.OK || res.Reason != wantReason {
				t.Errorf("%s: OK = %v, reason %q; want refused with %q", name, res.OK, res.Reason, wantReason)
			}
			if got, want := listedCriteria(res.Assessment.Unmet), []string{"release_cut/needs_person"}; !slices.Equal(got, want) {
				t.Errorf("%s: listed %v, want %v", name, got, want)
			}
		}
	})

	// An acceptance authorises the person's own next Merge click, never
	// the unattended worker (finding F4, adversarial review): a diff over
	// the threshold, accepted, merges on the click and is refused, listed
	// unwaived, on the worker's tick.
	t.Run("WorkerNeverHonoursAnAcceptance", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "worker-acceptance")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 14)
		pr.ChangedFilesCount = 9999
		r.replaceTargetPR(r.actorGitHubID, pr)
		acceptLatestVerdict(ctx, t, pool, r.revalidateStores, r.repoFullName, pr.Number, r.actor.ID)

		click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
		if err != nil || !click.OK || !click.ViaAcceptance {
			t.Fatalf("the click: OK = %v, via acceptance %v, err %v, reason %q; want merged through the acceptance", click.OK, click.ViaAcceptance, err, click.Reason)
		}
		worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
		if err != nil {
			t.Fatalf("RevalidateForAutoMerge() error = %v", err)
		}
		if got, want := listedCriteria(worker.Assessment.Unmet), []string{"diff_size/needs_person"}; worker.OK || !slices.Equal(got, want) {
			t.Errorf("the worker: OK = %v, listed %v; want refused, %v", worker.OK, got, want)
		}
	})

	// A live base read that failed is listed beside CI still running:
	// both remain, and a retry decides the first.
	t.Run("LiveReadFailureListedBesideRunningCI", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "live-read-and-running-ci")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 12)
		pr.CIConclusion = ports.CIConclusionPending
		r.replaceTargetPR(r.actorGitHubID, pr)
		r.sourceControl.resolveBranchSHAErr = errors.New("code host: http 502")

		res, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
		if err != nil {
			t.Fatalf("RevalidateForMerge() error = %v", err)
		}
		if got, want := listedCriteria(res.Assessment.Unmet), []string{"verdict_current/unread", "ci/waiting"}; res.OK || !slices.Equal(got, want) {
			t.Errorf("OK = %v, listed %v; want refused, %v", res.OK, got, want)
		}
	})

	// A store error reading whether the pull request is a release cut
	// fails closed on the click and on the worker: an error, never read
	// as "not a release cut".
	t.Run("ReleaseCutStoreErrorFailsClosed", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "release-cut-store-error")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 16)
		r.deps.ReleaseManifestChecks = narvipg.NewReleaseManifestCheckStore(closedPool(ctx, t, pool))

		click, clickErr := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
		worker, workerErr := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
		if clickErr == nil || click.OK {
			t.Errorf("the click: OK = %v, err %v; want an error", click.OK, clickErr)
		}
		if workerErr == nil || worker.OK {
			t.Errorf("the worker: OK = %v, err %v; want an error", worker.OK, workerErr)
		}
	})

	// A store error reading platform authorship refuses on the click and
	// on the worker, listed as not read, never read as authored.
	t.Run("PlatformAuthorshipStoreErrorRefusesOnClickAndWorker", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "authorship-store-error-merge")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 17)
		r.deps.Artifacts = narvipg.NewArtifactStore(closedPool(ctx, t, pool))

		click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
		if err != nil {
			t.Fatalf("RevalidateForMerge() error = %v", err)
		}
		worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
		if err != nil {
			t.Fatalf("RevalidateForAutoMerge() error = %v", err)
		}
		for name, res := range map[string]decisioninbox.RevalidateResult{"the click": click, "the worker": worker} {
			if got, want := listedCriteria(res.Assessment.Unmet), []string{"platform_authored/unread"}; res.OK || !slices.Equal(got, want) {
				t.Errorf("%s: OK = %v, listed %v; want refused, %v", name, res.OK, got, want)
			}
		}
	})

	// A verdict about another head has no base worth comparing: neither
	// the click nor the worker's tick reads the live base for it.
	t.Run("NoLiveFreshnessReadForStaleVerdict", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "stale-merge")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 18)
		pr.HeadSHA = "sha-pushed-since-the-verdict"
		r.replaceTargetPR(r.actorGitHubID, pr)

		r.sourceControl.resolveBranchSHACalls, r.sourceControl.isAncestorCalls = nil, nil
		worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
		if err != nil {
			t.Fatalf("RevalidateForAutoMerge() error = %v", err)
		}
		if got, want := listedCriteria(worker.Assessment.Unmet), []string{"verdict_current/review"}; worker.OK || !slices.Equal(got, want) {
			t.Errorf("the worker: OK = %v, listed %v; want refused, %v", worker.OK, got, want)
		}
		if n, m := len(r.sourceControl.resolveBranchSHACalls), len(r.sourceControl.isAncestorCalls); n != 0 || m != 0 {
			t.Errorf("the worker: ResolveBranchSHA called %d times, IsAncestor %d; want none for a verdict about another head", n, m)
		}

		r.sourceControl.resolveBranchSHACalls, r.sourceControl.isAncestorCalls = nil, nil
		click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
		if err != nil {
			t.Fatalf("RevalidateForMerge() error = %v", err)
		}
		if click.OK {
			t.Errorf("the click: OK = true, want refused for a verdict about another head")
		}
		if n, m := len(r.sourceControl.resolveBranchSHACalls), len(r.sourceControl.isAncestorCalls); n != 0 || m != 0 {
			t.Errorf("the click: ResolveBranchSHA called %d times, IsAncestor %d; want none for a verdict about another head", n, m)
		}
	})

	// Every criterion is named in the refusal, never only the first.
	t.Run("RefusalNamesEveryCriterion", func(t *testing.T) {
		r := newUnmetRig(ctx, t, pool, "every-criterion")
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 13)
		pr.CIConclusion = ports.CIConclusionPending
		pr.HasChangesRequested = true
		r.replaceTargetPR(r.actorGitHubID, pr)
		seedOpenFinding(ctx, t, pool, r.repoFullName, pr.Number)

		ok, _, reason, _, _, err := revalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
		if err != nil || ok {
			t.Fatalf("RevalidateForMerge() = (%v, %v), want refused", ok, err)
		}
		want := "this pull request does not meet the merge criteria: " + strings.Join([]string{
			string(autoapproval.ReasonChangesRequested), string(autoapproval.ReasonOpenFinding), string(autoapproval.ReasonCIPending),
		}, "; ")
		if reason != want {
			t.Errorf("reason = %q, want %q", reason, want)
		}
	})
}

// TestBuild_ReadCost_TwentyRowsInMixedStates counts the code-host reads
// one inbox load makes for twenty pull requests in mixed states on three
// base branches, every base moved forward since the verdicts: on main and
// release, rows that clear everything, rows whose CI is still running or
// failed, and a row labelled needs-human; on hotfix, only rows whose CI is
// running or failed. The read model reads every row's facts, but through
// the cache, once per base branch (§16.2): the reads stay one per base
// whatever the rows' states.
func TestBuild_ReadCost_TwentyRowsInMixedStates(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	const actorGitHubID = "read-cost-actor"
	const repoFullName = "acme/read-cost"
	actor := decisionInboxActorFixture(ctx, t, pool, "read-cost@example.com", actorGitHubID, unmetTokenKey)
	rs := newRevalidateStores(pool)

	type shape struct {
		ci    ports.CIConclusion
		label bool
	}
	eligible := shape{ci: ports.CIConclusionSuccess}
	pending := shape{ci: ports.CIConclusionPending}
	failed := shape{ci: ports.CIConclusionFailure}
	labelled := shape{ci: ports.CIConclusionSuccess, label: true}
	mixed := []shape{eligible, eligible, eligible, pending, pending, failed, failed, labelled}
	bases := []struct {
		ref    string
		shapes []shape
	}{
		{"main", mixed},
		{"release", mixed},
		{"hotfix", []shape{pending, pending, failed, failed}},
	}
	live := map[string]string{}
	var prs []ports.OpenPR
	number := 960
	for _, base := range bases {
		live[base.ref] = "new-" + base.ref
		for _, s := range base.shapes {
			number++
			pr := seedPRWithVerdictContext(ctx, t, pool, rs, actorGitHubID, repoFullName, number, reviewverdict.Context{
				BaseRef: base.ref, BaseSHA: "old-" + base.ref, PolicyVersion: autoapproval.CurrentPolicyVersion,
			})
			pr.BaseRef = base.ref
			pr.BaseSHA = "a-cached-sha-never-read"
			pr.CIConclusion = s.ci
			if s.label {
				pr.Labels = append(pr.Labels, "review:needs-human")
			}
			pr.CreatedAt = time.Now()
			prs = append(prs, pr)
		}
	}
	if len(prs) != 20 {
		t.Fatalf("fixture: %d pull requests, want 20", len(prs))
	}
	rs.sourceControl.openPRsByExternalID[actorGitHubID] = prs
	rs.sourceControl.resolveBranchSHAByBranch = live
	rs.sourceControl.isAncestorResult = true

	host := newCountingCodeHost(rs.sourceControl)
	deps := rs.deps
	deps.SCMCache = decisioninbox.NewSCMCache(host, platform.DefaultTimeouts())
	deps.TokenEncryptionKey = unmetTokenKey
	result, err := decisioninbox.Build(ctx, deps, actor.ID, authz.RoleMember, time.Now())
	if err != nil {
		t.Fatalf("Build() error = %v", err)
	}
	got := host.take()
	t.Logf("one load, 20 pull requests on 3 base branches: %v", got)
	want := map[string]int{
		"ListOpenPRsForUser": 1,
		"ResolveCodeOwners":  len(bases),
		"ListRequiredChecks": len(bases),
		"ResolveBranchSHA":   len(bases),
		"IsAncestor":         len(bases),
	}
	if !maps.Equal(got, want) {
		t.Errorf("code-host reads = %v, want %v", got, want)
	}
	ready := 0
	for _, item := range result.Items {
		if item.Kind == decisioninboxdomain.KindReadyToMerge {
			ready++
		}
	}
	if ready != 6 {
		t.Errorf("%d rows ready to merge, want 6", ready)
	}
}

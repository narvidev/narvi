//go:build integration

package decisioninbox_test

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// guardMetrics is a reader on the global meter provider, set once per test
// process: the case counters (internal/app/guardcount) are built from the
// global provider, which hands every instrument made before a provider is
// set over to the first one set.
var guardMetrics = sync.OnceValue(func() *sdkmetric.ManualReader {
	reader := sdkmetric.NewManualReader()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	return reader
})

// guardCounter is the sum of the named case counter's points whose labels
// include every one of match. The counters are the process's, so a test
// reads them before and after what it does.
func guardCounter(ctx context.Context, t *testing.T, name string, match map[string]string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := guardMetrics().Collect(ctx, &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var total int64
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != "narvi/guardcount" {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s is a %T, want an int64 sum", name, m.Data)
			}
			for _, p := range sum.DataPoints {
				matches := true
				for k, want := range match {
					if got, ok := p.Attributes.Value(attribute.Key(k)); !ok || got.AsString() != want {
						matches = false
					}
				}
				if matches {
					total += p.Value
				}
			}
		}
	}
	return total
}

// criterionCounts is one host's case counters: every evaluation, every
// refusal, its host cases, and one criterion's evaluations and refusals for
// one reason.
type criterionCounts struct {
	evaluated, refused, hostCases        int64
	criterionEvaluated, criterionRefused int64
}

func readCriterionCounts(ctx context.Context, t *testing.T, host guard.Host, criterion guard.Key, reason guard.Reason) criterionCounts {
	t.Helper()
	h := map[string]string{"host": string(host)}
	return criterionCounts{
		evaluated:          guardCounter(ctx, t, "guard_cases_evaluated_total", h),
		refused:            guardCounter(ctx, t, "guard_cases_refused_total", h),
		hostCases:          guardCounter(ctx, t, "guard_host_cases_total", h),
		criterionEvaluated: guardCounter(ctx, t, "guard_cases_evaluated_total", map[string]string{"host": string(host), "guard": string(criterion)}),
		criterionRefused:   guardCounter(ctx, t, "guard_cases_refused_total", map[string]string{"host": string(host), "guard": string(criterion), "reason": string(reason)}),
	}
}

func (c criterionCounts) minus(b criterionCounts) criterionCounts {
	return criterionCounts{
		evaluated: c.evaluated - b.evaluated, refused: c.refused - b.refused, hostCases: c.hostCases - b.hostCases,
		criterionEvaluated: c.criterionEvaluated - b.criterionEvaluated, criterionRefused: c.criterionRefused - b.criterionRefused,
	}
}

// criterionRows is every guard_cases row of a pull request's case at head
// under host, by guard: its refusal's reason, empty when it did not refuse.
func criterionRows(ctx context.Context, t *testing.T, pool *pgxpool.Pool, host guard.Host, repoFullName string, prNumber int, head string) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT guard, COALESCE(refused_reason, '') FROM guard_cases WHERE host = $1 AND subject_kind = 'pull_request' AND subject_ref = $2 AND subject_rev = $3`,
		string(host), guard.PullRequestSubject(repoFullName, prNumber, head).Ref, head)
	if err != nil {
		t.Fatalf("query guard_cases: %v", err)
	}
	out := map[string]string{}
	var scanErr error
	for rows.Next() {
		var g, reason string
		if scanErr = rows.Scan(&g, &reason); scanErr != nil {
			break
		}
		out[g] = reason
	}
	rows.Close()
	if scanErr != nil || rows.Err() != nil {
		t.Fatalf("read guard_cases: %v %v", scanErr, rows.Err())
	}
	return out
}

// TestRevalidateForMerge_EachCriterionRefusesOnce drives every merge
// criterion to refuse through the Merge click's re-validation, the
// production caller, with the default configuration (§33.6): each is
// counted refused once with its reason, at the host merge_click, and a
// second click on the same head counts nothing again. The sentinel-fix
// follow-up, whose only kind is waiting, is evaluated and never refused.
func TestRevalidateForMerge_EachCriterionRefusesOnce(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	guardMetrics()
	needsPerson, reviewKind, failed := guard.Reason(autoapproval.CriterionKindNeedsPerson), guard.Reason(autoapproval.CriterionKindReview), guard.Reason(autoapproval.CriterionKindFailed)

	for i, tc := range []struct {
		criterion guard.Key
		reason    guard.Reason // empty: evaluated, never refused
		edit      func(ctx context.Context, t *testing.T, r *unmetRig, pr *ports.OpenPR)
	}{
		{guard.CriterionDraft, needsPerson, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) { pr.Draft = true }},
		{guard.CriterionSentinelFixFollowUp, "", func(ctx context.Context, t *testing.T, r *unmetRig, pr *ports.OpenPR) {
			seedSentinelFixFollowUp(ctx, t, pool, r, pr.Number)
		}},
		{guard.CriterionHandoff, needsPerson, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.Labels = []string{"review:low-risk", "handoff"}
		}},
		{guard.CriterionReleaseCut, needsPerson, func(ctx context.Context, t *testing.T, r *unmetRig, pr *ports.OpenPR) {
			seedReleaseCut(ctx, t, pool, r.repoFullName, pr.Number)
			r.deps.ReleaseManifestChecks = narvipg.NewReleaseManifestCheckStore(pool)
		}},
		{guard.CriterionReviewDecision, guard.ReasonUnread, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.ReviewDecisionDegraded = true
		}},
		{guard.CriterionChangesRequested, needsPerson, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.HasChangesRequested = true
		}},
		{guard.CriterionPlatformAuthored, needsPerson, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.HTMLURL += "-not-a-platform-session"
		}},
		{guard.CriterionPlatformAuthored, guard.ReasonUnread, func(ctx context.Context, t *testing.T, r *unmetRig, _ *ports.OpenPR) {
			r.deps.Artifacts = narvipg.NewArtifactStore(closedPool(ctx, t, pool))
		}},
		{guard.CriterionOpenFindings, reviewKind, func(ctx context.Context, t *testing.T, r *unmetRig, pr *ports.OpenPR) {
			seedOpenFinding(ctx, t, pool, r.repoFullName, pr.Number)
		}},
		{guard.CriterionCouldNotReadFindings, needsPerson, func(ctx context.Context, t *testing.T, r *unmetRig, pr *ports.OpenPR) {
			seedCouldNotReadVerdict(ctx, t, pool, r.repoFullName, int32(pr.Number), pr.HeadSHA)
		}},
		{guard.CriterionDismissedFindings, needsPerson, func(ctx context.Context, t *testing.T, r *unmetRig, pr *ports.OpenPR) {
			seedDismissedFinding(ctx, t, pool, r.repoFullName, pr.Number, "guard-dismissed", pr.HeadSHA, r.actor.ID)
		}},
		{guard.CriterionNeedsHumanLabel, needsPerson, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.Labels = []string{"review:low-risk", reviewpost.LabelNeedsHuman}
		}},
		{guard.CriterionVerdictCurrent, reviewKind, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.HeadSHA += "-pushed-since"
		}},
		{guard.CriterionCIRead, guard.ReasonUnread, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.CIConclusionDegraded = true
		}},
		{guard.CriterionRequiredChecksRead, guard.ReasonUnread, func(_ context.Context, _ *testing.T, r *unmetRig, _ *ports.OpenPR) {
			r.sourceControl.requiredChecksErr = errors.New("code host: http 502")
		}},
		{guard.CriterionRequiredCheck, failed, func(_ context.Context, _ *testing.T, r *unmetRig, pr *ports.OpenPR) {
			r.sourceControl.requiredChecksByBranch = map[string][]ports.RequiredCheck{pr.BaseRef: {{Name: "build"}}}
			pr.HeadChecks = []ports.HeadCheck{{Name: "build", Source: ports.HeadCheckSourceCheckRun, AppID: 15368, Poster: ports.HeadCheckPosterApp, State: ports.HeadCheckStateFailed}}
		}},
		{guard.CriterionCI, failed, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.CIConclusion = ports.CIConclusionFailure
		}},
		{guard.CriterionShippable, reviewKind, func(ctx context.Context, t *testing.T, r *unmetRig, pr *ports.OpenPR) {
			seedQuestionablePremiseVerdict(ctx, t, pool, r.repoFullName, int32(pr.Number), pr.HeadSHA)
		}},
		{guard.CriterionDiffSize, needsPerson, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.ChangedFilesCount = 9999
		}},
		{guard.CriterionBlastRadiusRead, guard.ReasonUnread, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.ChangedFilesListDegraded = true
		}},
		{guard.CriterionSensitivePath, needsPerson, func(_ context.Context, _ *testing.T, _ *unmetRig, pr *ports.OpenPR) {
			pr.ChangedFiles = []string{"migrations/000001_init.up.sql"}
			pr.ChangedFilesCount = 1
		}},
	} {
		t.Run(string(tc.criterion)+"/"+string(tc.reason), func(t *testing.T) {
			r := newUnmetRig(ctx, t, pool, "guard-"+string(tc.criterion)[len("criterion."):]+"-"+string(rune('a'+i)))
			r.deps.GuardCount = guardcount.NewRecorder(pool)
			pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 300+i)
			tc.edit(ctx, t, r, &pr)
			r.replaceTargetPR(r.actorGitHubID, pr)

			before := readCriterionCounts(ctx, t, guard.HostMergeClick, tc.criterion, tc.reason)
			for click := 1; click <= 2; click++ {
				res, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
				if err != nil || res.OK {
					t.Fatalf("click %d: OK = %v, err %v, reason %q; want refused", click, res.OK, err, res.Reason)
				}
			}
			got := readCriterionCounts(ctx, t, guard.HostMergeClick, tc.criterion, tc.reason).minus(before)
			rows := criterionRows(ctx, t, pool, guard.HostMergeClick, r.repoFullName, pr.Number, pr.HeadSHA)
			if got.hostCases != 1 || got.criterionEvaluated != 1 || int(got.evaluated) != len(rows)-1 {
				t.Errorf("counted %+v with %d rows, want one host case, the criterion evaluated once, and one evaluation per row", got, len(rows))
			}
			reason, evaluated := rows[string(tc.criterion)]
			if !evaluated || reason != string(tc.reason) {
				t.Errorf("rows %v: %s recorded %v with reason %q, want reason %q", rows, tc.criterion, evaluated, reason, tc.reason)
			}
			wantRefused := int64(0)
			if tc.reason != "" {
				wantRefused = 1
			}
			if got.criterionRefused != wantRefused {
				t.Errorf("%s counted refused %d times for %q, want %d (once, whichever click)", tc.criterion, got.criterionRefused, tc.reason, wantRefused)
			}
		})
	}
}

// TestRevalidate_ClickAndTickAreSeparateHosts: the click and the worker's
// tick on the same pull request and head are two cases, one per host; a
// tick repeated on the head is one; a new head is a new case.
func TestRevalidate_ClickAndTickAreSeparateHosts(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	guardMetrics()
	r := newUnmetRig(ctx, t, pool, "guard-hosts")
	r.deps.GuardCount = guardcount.NewRecorder(pool)
	pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 401)
	pr.CIConclusion = ports.CIConclusionFailure
	r.replaceTargetPR(r.actorGitHubID, pr)
	failed := guard.Reason(autoapproval.CriterionKindFailed)

	click0 := readCriterionCounts(ctx, t, guard.HostMergeClick, guard.CriterionCI, failed)
	tick0 := readCriterionCounts(ctx, t, guard.HostAutoMergeTick, guard.CriterionCI, failed)
	if res, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok"); err != nil || res.OK {
		t.Fatalf("the click: OK = %v, err %v", res.OK, err)
	}
	for range 3 {
		if res, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken); err != nil || res.OK {
			t.Fatalf("the tick: OK = %v, err %v", res.OK, err)
		}
	}
	click := readCriterionCounts(ctx, t, guard.HostMergeClick, guard.CriterionCI, failed).minus(click0)
	tick := readCriterionCounts(ctx, t, guard.HostAutoMergeTick, guard.CriterionCI, failed).minus(tick0)
	for name, got := range map[string]criterionCounts{"the click": click, "three ticks": tick} {
		if got.hostCases != 1 || got.criterionEvaluated != 1 || got.criterionRefused != 1 || got.refused != 1 {
			t.Errorf("%s counted %+v, want one case, CI evaluated and refused once, nothing else refused", name, got)
		}
	}

	newHead := pr
	newHead.HeadSHA += "-next"
	r.replaceTargetPR(r.actorGitHubID, newHead)
	if res, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken); err != nil || res.OK {
		t.Fatalf("the tick at the new head: OK = %v, err %v", res.OK, err)
	}
	if got := readCriterionCounts(ctx, t, guard.HostAutoMergeTick, guard.CriterionCI, failed).minus(tick0); got.hostCases != 2 || got.criterionRefused != 2 {
		t.Errorf("after a new head, the tick counted %+v, want two cases and CI refused in each", got)
	}
	for _, head := range []string{pr.HeadSHA, newHead.HeadSHA} {
		if rows := criterionRows(ctx, t, pool, guard.HostAutoMergeTick, r.repoFullName, pr.Number, head); rows[string(guard.CriterionCI)] != string(failed) {
			t.Errorf("head %s: rows %v, want CI refused %q", head, rows, failed)
		}
	}
}

// failingGuardStore is a case store whose every record fails.
type failingGuardStore struct{}

func (failingGuardStore) Record(context.Context, narvipg.GuardCase) ([]narvipg.GuardCaseChange, error) {
	return nil, errors.New("guard_cases unavailable")
}

// TestRevalidate_CountingNeverDecides proves decision 15 of §33.6 through
// both hosts: with the recorder working, with its store failing on every
// record, and with no recorder, the click's answer and the worker's are
// the same -- an eligible pull request merges, an ineligible one is refused
// with the same reason and the same list.
func TestRevalidate_CountingNeverDecides(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	guardMetrics()
	type answer struct {
		OK      bool
		HeadSHA string
		Reason  string
		Unmet   []autoapproval.UnmetCriterion
	}
	recorders := []struct {
		name     string
		recorder *guardcount.Recorder
	}{
		{"working", guardcount.NewRecorder(pool)},
		{"store failing", guardcount.NewRecorderWithStore(failingGuardStore{})},
		{"absent", nil},
	}
	answers := map[string][4]answer{}
	for i, rc := range recorders {
		r := newUnmetRig(ctx, t, pool, "guard-never-decides-"+string(rune('a'+i)))
		r.deps.GuardCount = rc.recorder
		eligible := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 501)
		ineligible := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 502)
		ineligible.CIConclusion = ports.CIConclusionFailure
		ineligible.HasChangesRequested = true
		r.sourceControl.openPRsByExternalID[r.actorGitHubID] = []ports.OpenPR{eligible, ineligible}

		var got [4]answer
		for j, number := range []int{eligible.Number, ineligible.Number} {
			click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, number, "tok")
			if err != nil {
				t.Fatalf("%s: the click on #%d: %v", rc.name, number, err)
			}
			tick, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, number, testBotToken)
			if err != nil {
				t.Fatalf("%s: the tick on #%d: %v", rc.name, number, err)
			}
			got[2*j] = answer{click.OK, click.HeadSHA, click.Reason, click.Assessment.Unmet}
			got[2*j+1] = answer{tick.OK, tick.HeadSHA, tick.Reason, tick.Assessment.Unmet}
		}
		answers[rc.name] = got
	}

	working := answers["working"]
	if !working[0].OK || !working[1].OK || working[2].OK || working[3].OK {
		t.Fatalf("fixture: with the recorder working, the eligible pull request should merge on both hosts and the ineligible one be refused: %+v", working)
	}
	for _, name := range []string{"store failing", "absent"} {
		if !reflect.DeepEqual(answers[name], working) {
			t.Errorf("recorder %s: the hosts answered\n%+v\nwith the recorder working:\n%+v", name, answers[name], working)
		}
	}
}

// seedSentinelFixFollowUp registers prNumber as a sentinel-auto-fix
// follow-up of the rig's repository, as TestRevalidateForMerge_NegativeCases
// does.
func seedSentinelFixFollowUp(ctx context.Context, t *testing.T, pool *pgxpool.Pool, r *unmetRig, prNumber int) {
	t.Helper()
	origin, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatalf("create origin session: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin tx: %v", err)
	}
	fix, err := r.deps.SentinelFixes.WithTx(tx).Claim(ctx, r.repoFullName, 999, origin.ID, "origin-branch")
	if err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("claim sentinel fix: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	if _, err := r.deps.SentinelFixes.UpdateOpened(ctx, fix.ID, int32(prNumber)); err != nil {
		t.Fatalf("update sentinel fix opened: %v", err)
	}
}

// seedQuestionablePremiseVerdict records a newer verdict at headSHA whose
// questionable premise holds its class at needs_human, everything else as
// seedAutoApprovedVerdict's.
func seedQuestionablePremiseVerdict(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repoFullName string, prNumber int32, headSHA string) {
	t.Helper()
	verdict := review.Verdict{
		RiskLevel: review.RiskLevelLow, Premise: review.PremiseStateQuestionable, TestsCoverage: review.TestsCoverageStateAdequate,
		DocsDrift: review.DocsDriftStateNone, ProposedShippable: review.ProposedShippableAuto, FilesChanged: 3,
	}
	verdict.Shippable = review.ComputeShippable(verdict.RiskLevel, verdict.TestsCoverage, verdict.Premise, review.DescriptionAdequacyOK, review.CounterReviewDone, review.OpenFindings{Known: true}, review.ContestedPointsNone).Class()
	if verdict.Shippable != review.ShippableNeedsHuman {
		t.Fatalf("fixture: a questionable premise gives %q, want needs_human", verdict.Shippable)
	}
	verdictContext := reviewverdict.Context{BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, PolicyVersion: autoapproval.CurrentPolicyVersion}
	if _, err := appreviewverdict.Insert(ctx, narvipg.NewReviewVerdictStore(pool), narvipg.NewRepoSettingsStore(pool), false, repoFullName, prNumber, headSHA, pgtype.UUID{}, verdict, reviewpost.Digest{Summary: "Test-seeded verdict."}, "", review.CounterReviewDone, reviewpost.FactCheckDone, 0, reviewpost.SecondFactCheck{}, nil, nil, "", false, verdictContext, pgtype.UUID{}, reviewverdict.CounterReviewRecord{}, appreviewverdict.Header{}, ""); err != nil {
		t.Fatalf("seed the questionable-premise verdict for %s#%d: %v", repoFullName, prNumber, err)
	}
}

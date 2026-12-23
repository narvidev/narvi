//go:build integration

package decisioninbox_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	decisioninboxdomain "github.com/narvidev/narvi/internal/domain/decisioninbox"
)

// seedDismissedFinding stores one high finding on repoFullName#prNumber and
// rebuts it through the rebut endpoint's own write, at the pull request's
// head, by rebutter: a dismissed finding (§26.1). It returns its hash.
func seedDismissedFinding(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repoFullName string, prNumber int, hash, headSHA string, rebutter pgtype.UUID) string {
	t.Helper()
	findings := narvipg.NewReviewFindingStore(pool)
	if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName, PrNumber: int32(prNumber), IdentityHash: hash,
		Severity: "high", FilePath: "internal/auth/" + hash + ".go", Description: "Logs the refresh token (" + hash + ").",
	}); err != nil {
		t.Fatalf("seed finding %s: %v", hash, err)
	}
	head := headSHA
	if _, err := findings.MarkRebuttedAt(ctx, repoFullName, int32(prNumber), hash, "The value is redacted before this call.", rebutter, &head); err != nil {
		t.Fatalf("rebut finding %s: %v", hash, err)
	}
	return hash
}

// mergeAnswers is what the decision inbox, a person's Merge click and the
// auto-merge worker answer for one pull request.
type mergeAnswers struct {
	Kind                 decisioninboxdomain.Kind
	Listed               []string
	Findings             int
	CouldNotReadFindings int
	UnverifiedAdditions  int
	ClickOK              bool
	ClickReason          string
	ClickListed          []string
	WorkerOK             bool
	WorkerReason         string
	WorkerListed         []string
}

// TestDismissedFinding_NoDismissedFindingAnswersAsBefore is the half of
// the change that must not move (§26.1): a pull request with no dismissed
// finding -- none at all, or one whose suggested fix was applied, resolved
// as before -- gets the same inbox row, Merge click and worker answer, the
// ones it got before the dismissed_findings criterion: ready, nothing
// listed, no dismissed finding offered; and so do the two beside an open
// finding, which holds each of them alike.
func TestDismissedFinding_NoDismissedFindingAnswersAsBefore(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()

	answers := func(t *testing.T, name string, number int, applied, withOpen bool) mergeAnswers {
		t.Helper()
		r := newUnmetRig(ctx, t, pool, name)
		r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, number)
		if applied {
			findings := narvipg.NewReviewFindingStore(pool)
			if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
				RepoFullName: r.repoFullName, PrNumber: int32(number), IdentityHash: "applied",
				Severity: "high", FilePath: "internal/auth/token.go", Description: "Logs the refresh token.",
			}); err != nil {
				t.Fatalf("seed the finding: %v", err)
			}
			if _, err := findings.MarkFixApplied(ctx, r.repoFullName, int32(number), "applied", ""); err != nil {
				t.Fatalf("apply the finding's fix: %v", err)
			}
		}
		if withOpen {
			seedOpenFinding(ctx, t, pool, r.repoFullName, number)
		}
		item := r.row(t, r.build(ctx, t, r.sourceControl), number)
		if item.DismissedFindings != nil || item.DismissedMergeable {
			t.Errorf("a row with no dismissed finding offers %+v, mergeable %v; want none", item.DismissedFindings, item.DismissedMergeable)
		}
		click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, number, "tok")
		if err != nil {
			t.Fatalf("RevalidateForMerge() error = %v", err)
		}
		worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, number, testBotToken)
		if err != nil {
			t.Fatalf("RevalidateForAutoMerge() error = %v", err)
		}
		return mergeAnswers{
			Kind: item.Kind, Listed: listedCriteria(item.UnmetCriteria),
			Findings: item.Findings, CouldNotReadFindings: item.CouldNotReadFindings, UnverifiedAdditions: item.UnverifiedAdditions,
			ClickOK: click.OK, ClickReason: click.Reason, ClickListed: listedCriteria(click.Assessment.Unmet),
			WorkerOK: worker.OK, WorkerReason: worker.Reason, WorkerListed: listedCriteria(worker.Assessment.Unmet),
		}
	}

	ready := mergeAnswers{Kind: decisioninboxdomain.KindReadyToMerge, Listed: []string{}, ClickOK: true, ClickListed: []string{}, WorkerOK: true, WorkerListed: []string{}}
	for i, withOpen := range []bool{false, true} {
		t.Run(fmt.Sprintf("beside an open finding: %v", withOpen), func(t *testing.T) {
			base := 40 + 2*i
			none := answers(t, fmt.Sprintf("dismissed-none-%d", i), base, false, withOpen)
			applied := answers(t, fmt.Sprintf("dismissed-applied-%d", i), base+1, true, withOpen)
			if !reflect.DeepEqual(none, applied) {
				t.Errorf("answers differ:\nno finding  %+v\nfix applied %+v", none, applied)
			}
			if !withOpen && !reflect.DeepEqual(none, ready) {
				t.Errorf("no finding = %+v, want %+v", none, ready)
			}
			if withOpen && (none.Kind == decisioninboxdomain.KindReadyToMerge || none.ClickOK || none.WorkerOK || !slices.Contains(none.Listed, "open_findings/review")) {
				t.Errorf("beside an open finding: %+v; want the row held by open_findings, click and worker refused", none)
			}
		})
	}
}

// TestDismissedFinding_HoldsTheWorkerUntilAPersonNamesIt is the row's exit
// for half (2) through the real store, inbox, click and worker (§26.1):
// with the code unchanged, a rebutted finding never leads the worker to
// merge. An otherwise eligible pull request with two dismissed findings is
// listed needs_review with dismissed_findings, its Merge offered through
// the confirmation, which lists both with their rebuttal and its author;
// the worker refuses it, naming the criterion, and so does a click naming
// none or one of the two; a click naming both merges it. With an
// applicable acceptance the click merges without naming any, and the
// worker still refuses.
func TestDismissedFinding_HoldsTheWorkerUntilAPersonNamesIt(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	r := newUnmetRig(ctx, t, pool, "dismissed-hold")
	pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 60)
	h1 := seedDismissedFinding(ctx, t, pool, r.repoFullName, pr.Number, "dismissed-one", pr.HeadSHA, r.actor.ID)
	h2 := seedDismissedFinding(ctx, t, pool, r.repoFullName, pr.Number, "dismissed-two", pr.HeadSHA, pgtype.UUID{})
	held := []string{"dismissed_findings/needs_person"}

	item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
	if got := listedCriteria(item.UnmetCriteria); item.Kind != decisioninboxdomain.KindNeedsReview || !slices.Equal(got, held) || !item.DismissedMergeable {
		t.Errorf("row: kind %s, listed %v, mergeable through the confirmation %v; want needs_review, %v, true", item.Kind, got, item.DismissedMergeable, held)
	}
	wantDetails := []decisioninbox.DismissedFinding{
		{IdentityHash: h1, FilePath: "internal/auth/dismissed-one.go", Description: "Logs the refresh token (dismissed-one).", RebuttalText: "The value is redacted before this call.", RebuttedBy: r.actor.ID.String(), RebuttedByName: "Actor"},
		{IdentityHash: h2, FilePath: "internal/auth/dismissed-two.go", Description: "Logs the refresh token (dismissed-two).", RebuttalText: "The value is redacted before this call."},
	}
	if !reflect.DeepEqual(item.DismissedFindings, wantDetails) {
		t.Errorf("the confirmation lists %+v, want %+v", item.DismissedFindings, wantDetails)
	}

	worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
	if err != nil || worker.OK || !slices.Equal(listedCriteria(worker.Assessment.Unmet), held) {
		t.Errorf("the worker: OK %v, err %v, listed %v; want refused, %v", worker.OK, err, listedCriteria(worker.Assessment.Unmet), held)
	}
	for _, tc := range []struct {
		name   string
		named  []string
		wantOK bool
	}{
		{"a click naming none", nil, false},
		{"a click naming one of the two", []string{h2}, false},
		{"a click naming another pull request's finding", []string{"dismissed-elsewhere"}, false},
		{"a click naming both", []string{h2, h1}, true},
	} {
		click, err := decisioninbox.RevalidateForMergeNaming(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok", tc.named)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if tc.wantOK {
			if !click.OK || click.ViaAcceptance || len(click.Assessment.Unmet) != 0 || !slices.Equal(click.NamedDismissed, []string{h1, h2}) {
				t.Errorf("%s: OK %v, via acceptance %v, listed %v, named %v; want merged, nothing listed, both named in the store's order", tc.name, click.OK, click.ViaAcceptance, listedCriteria(click.Assessment.Unmet), click.NamedDismissed)
			}
			continue
		}
		if click.OK || !slices.Equal(listedCriteria(click.Assessment.Unmet), held) {
			t.Errorf("%s: OK %v, listed %v; want refused, %v", tc.name, click.OK, listedCriteria(click.Assessment.Unmet), held)
		}
	}

	// The acceptance (§21.1b): the click's exception, never the worker's.
	seedNotShippableAutoVerdict(ctx, t, pool, r.repoFullName, int32(pr.Number), pr.HeadSHA)
	acceptLatestVerdict(ctx, t, pool, r.revalidateStores, r.repoFullName, pr.Number, r.actor.ID)
	click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
	wantWaived := []string{"dismissed_findings/needs_person/waived", "shippable/review/waived"}
	if err != nil || !click.OK || !click.ViaAcceptance || !slices.Equal(listedCriteria(click.Assessment.Unmet), wantWaived) {
		t.Errorf("an accepted click naming none: OK %v, via acceptance %v, err %v, listed %v; want merged through the acceptance, %v", click.OK, click.ViaAcceptance, err, listedCriteria(click.Assessment.Unmet), wantWaived)
	}
	worker, err = decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
	if want := []string{"dismissed_findings/needs_person", "shippable/review"}; err != nil || worker.OK || !slices.Equal(listedCriteria(worker.Assessment.Unmet), want) {
		t.Errorf("the worker with an acceptance on file: OK %v, err %v, listed %v; want refused, %v", worker.OK, err, listedCriteria(worker.Assessment.Unmet), want)
	}
}

// TestDismissedFinding_RebuttedOptionalHoldsNothing is the owner's first
// decision of 2026-12-18 through the real store, inbox, click and worker
// (§26.1): a rebutted finding that held nothing open -- an optional low
// rated under the rubric, a test suggestion -- keeps that standing, is not
// dismissed, and holds nothing: the row is ready, offers no confirmation,
// and the click and the worker both merge, as before its rebuttal.
func TestDismissedFinding_RebuttedOptionalHoldsNothing(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	r := newUnmetRig(ctx, t, pool, "dismissed-optional")
	pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 70)
	findings := narvipg.NewReviewFindingStore(pool)
	coverage := "coverage"
	for _, p := range []sqlcgen.UpsertReviewFindingParams{
		{IdentityHash: "optional", Severity: "low", FilePath: "internal/auth/token.go", Description: "A nit.", SeverityRubric: 2},
		{IdentityHash: "suggestion", SentinelKind: &coverage, Severity: "low", FilePath: "internal/auth/token_test.go", Description: "A test may help."},
	} {
		p.RepoFullName, p.PrNumber = r.repoFullName, int32(pr.Number)
		if _, err := findings.Upsert(ctx, p); err != nil {
			t.Fatalf("seed %s: %v", p.IdentityHash, err)
		}
		head := pr.HeadSHA
		if _, err := findings.MarkRebuttedAt(ctx, r.repoFullName, int32(pr.Number), p.IdentityHash, "Not worth it.", r.actor.ID, &head); err != nil {
			t.Fatalf("rebut %s: %v", p.IdentityHash, err)
		}
	}

	item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
	if item.Kind != decisioninboxdomain.KindReadyToMerge || len(item.UnmetCriteria) != 0 || item.DismissedFindings != nil || item.DismissedMergeable {
		t.Errorf("row: kind %s, listed %v, confirmation %+v; want ready, nothing listed, no confirmation", item.Kind, listedCriteria(item.UnmetCriteria), item.DismissedFindings)
	}
	click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
	if err != nil || !click.OK || len(click.Assessment.Unmet) != 0 {
		t.Errorf("a click naming none: OK %v, err %v, listed %v; want merged", click.OK, err, listedCriteria(click.Assessment.Unmet))
	}
	worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
	if err != nil || !worker.OK || len(worker.Assessment.Unmet) != 0 {
		t.Errorf("the worker: OK %v, err %v, listed %v; want merged", worker.OK, err, listedCriteria(worker.Assessment.Unmet))
	}
}

// TestDismissedFinding_AcceptanceWaivesOnlyEarlierRebuttals is the owner's
// second decision of 2026-12-18 (§26.1, §21.1b): an acceptance waives the
// rebuttals recorded at or before it, never one recorded after. A verdict
// accepted while a finding is open leaves the click refused by the open
// finding; once the finding is rebutted after the acceptance, a click that
// names nothing is refused, dismissed_findings listed unwaived, the row
// offering the confirmation, and a click naming the finding merges through
// the acceptance. The worker is refused throughout.
func TestDismissedFinding_AcceptanceWaivesOnlyEarlierRebuttals(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	r := newUnmetRig(ctx, t, pool, "dismissed-after-acceptance")
	pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 80)
	seedNotShippableAutoVerdict(ctx, t, pool, r.repoFullName, int32(pr.Number), pr.HeadSHA)
	acceptLatestVerdict(ctx, t, pool, r.revalidateStores, r.repoFullName, pr.Number, r.actor.ID)
	seedOpenFinding(ctx, t, pool, r.repoFullName, pr.Number)
	hash := "open-" + fmt.Sprint(pr.Number)

	click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
	if want := []string{"open_findings/review", "shippable/review/waived"}; err != nil || click.OK || !slices.Equal(listedCriteria(click.Assessment.Unmet), want) {
		t.Fatalf("the finding open: OK %v, err %v, listed %v; want refused, %v", click.OK, err, listedCriteria(click.Assessment.Unmet), want)
	}

	head := pr.HeadSHA
	if _, err := narvipg.NewReviewFindingStore(pool).MarkRebuttedAt(ctx, r.repoFullName, int32(pr.Number), hash, "Not a defect.", r.actor.ID, &head); err != nil {
		t.Fatalf("rebut the finding: %v", err)
	}
	held := []string{"dismissed_findings/needs_person", "shippable/review/waived"}
	click, err = decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok")
	if err != nil || click.OK || !slices.Equal(listedCriteria(click.Assessment.Unmet), held) {
		t.Errorf("rebutted after the acceptance, a click naming nothing: OK %v, err %v, listed %v; want refused, %v", click.OK, err, listedCriteria(click.Assessment.Unmet), held)
	}
	item := r.row(t, r.build(ctx, t, r.sourceControl), pr.Number)
	if got := listedCriteria(item.UnmetCriteria); !slices.Equal(got, held) || item.AcceptanceMergeable || !item.DismissedMergeable {
		t.Errorf("row: listed %v, acceptance mergeable %v, confirmation mergeable %v; want %v, false, true", got, item.AcceptanceMergeable, item.DismissedMergeable, held)
	}
	click, err = decisioninbox.RevalidateForMergeNaming(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, pr.Number, "tok", []string{hash})
	if want := []string{"shippable/review/waived"}; err != nil || !click.OK || !click.ViaAcceptance || !slices.Equal(listedCriteria(click.Assessment.Unmet), want) {
		t.Errorf("a click naming it: OK %v, via acceptance %v, err %v, listed %v; want merged through the acceptance, %v", click.OK, click.ViaAcceptance, err, listedCriteria(click.Assessment.Unmet), want)
	}
	worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, pr.Number, testBotToken)
	if want := []string{"dismissed_findings/needs_person", "shippable/review"}; err != nil || worker.OK || !slices.Equal(listedCriteria(worker.Assessment.Unmet), want) {
		t.Errorf("the worker: OK %v, err %v, listed %v; want refused, %v", worker.OK, err, listedCriteria(worker.Assessment.Unmet), want)
	}
}

//go:build integration

package decisioninbox_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/decisioninbox"
	decisioninboxdomain "github.com/narvidev/narvi/internal/domain/decisioninbox"
)

// TestConfirmedFix_HoldsNothingForTheInboxTheClickAndTheWorker drives the
// real store, inbox, click and worker over a finding's confirmed fix
// (technical plan §22.1.2): an otherwise eligible pull request with an
// open high finding is held by it; once a later whole review confirms the
// fix (the verdict endpoint's guarded write) the row is ready and the
// click and the worker both merge; when the confirmation lapses (the
// endpoint's reopen) the finding holds again. A rebutted finding confirmed
// fixed is no longer dismissed: dismissed_findings holds nothing.
func TestConfirmedFix_HoldsNothingForTheInboxTheClickAndTheWorker(t *testing.T) {
	pool := newTestPool(t)
	ctx := context.Background()
	r := newUnmetRig(ctx, t, pool, "confirmed-fix")
	findings := narvipg.NewReviewFindingStore(pool)

	answers := func(t *testing.T, number int) (ready, clickOK, workerOK bool) {
		t.Helper()
		item := r.row(t, r.build(ctx, t, r.sourceControl), number)
		click, err := decisioninbox.RevalidateForMerge(ctx, r.deps, r.sourceControl, r.actorGitHubID, r.repoFullName, number, "tok")
		if err != nil {
			t.Fatalf("the click: %v", err)
		}
		worker, err := decisioninbox.RevalidateForAutoMerge(ctx, r.deps, getOpenPRHost{r.sourceControl}, nil, r.repoFullName, number, testBotToken)
		if err != nil {
			t.Fatalf("the worker: %v", err)
		}
		return item.Kind == decisioninboxdomain.KindReadyToMerge && len(item.UnmetCriteria) == 0, click.OK, worker.OK
	}
	confirm := func(t *testing.T, number int, hash, from string, rebutted *string) {
		t.Helper()
		lastSeen, fixedHead := "sha-raised", "sha-confirmed"
		moved, err := findings.MarkFixed(ctx, sqlcgen.MarkReviewFindingFixedParams{RepoFullName: r.repoFullName, PrNumber: int32(number), IdentityHash: hash, FixedHeadSha: &fixedHead, FromStatus: from, LastSeenHeadSha: &lastSeen, RebuttedHeadSha: rebutted})
		if err != nil || !moved {
			t.Fatalf("confirm %s: moved %v, %v", hash, moved, err)
		}
	}
	seed := func(t *testing.T, number int, hash string) {
		t.Helper()
		lastSeen := "sha-raised"
		if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: r.repoFullName, PrNumber: int32(number), IdentityHash: hash, Severity: "high", FilePath: "internal/auth/token.go", Description: "Logs the refresh token.", LastSeenHeadSha: &lastSeen}); err != nil {
			t.Fatalf("seed %s: %v", hash, err)
		}
	}

	t.Run("an open finding confirmed fixed, then lapsed", func(t *testing.T) {
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 80)
		seed(t, pr.Number, "open-then-fixed")
		if ready, click, worker := answers(t, pr.Number); ready || click || worker {
			t.Fatalf("open: ready %v, click %v, worker %v; want held", ready, click, worker)
		}
		confirm(t, pr.Number, "open-then-fixed", "open", nil)
		if ready, click, worker := answers(t, pr.Number); !ready || !click || !worker {
			t.Errorf("confirmed fixed: ready %v, click %v, worker %v; want ready, both merge", ready, click, worker)
		}
		if moved, err := findings.Reopen(ctx, r.repoFullName, int32(pr.Number), "open-then-fixed", "fixed"); err != nil || !moved {
			t.Fatalf("lapse: moved %v, %v", moved, err)
		}
		if ready, click, worker := answers(t, pr.Number); ready || click || worker {
			t.Errorf("lapsed: ready %v, click %v, worker %v; want held again", ready, click, worker)
		}
	})

	t.Run("a rebutted finding confirmed fixed", func(t *testing.T) {
		pr := r.eligiblePR(ctx, t, pool, r.actorGitHubID, r.repoFullName, 81)
		seed(t, pr.Number, "rebutted-then-fixed")
		head := "sha-rebutted"
		if _, err := findings.MarkRebuttedAt(ctx, r.repoFullName, int32(pr.Number), "rebutted-then-fixed", "Redacted upstream of the call.", pgtype.UUID{}, &head); err != nil {
			t.Fatalf("rebut: %v", err)
		}
		if ready, _, worker := answers(t, pr.Number); ready || worker {
			t.Fatalf("dismissed: ready %v, worker %v; want held for the worker", ready, worker)
		}
		confirm(t, pr.Number, "rebutted-then-fixed", "rebutted", &head)
		if ready, click, worker := answers(t, pr.Number); !ready || !click || !worker {
			t.Errorf("confirmed fixed: ready %v, click %v, worker %v; want ready, both merge with nothing named", ready, click, worker)
		}
	})
}

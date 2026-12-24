//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestVerdictReads_OnlyAWholeVerdictStandsForThePullRequest records a whole
// verdict, one before the kind column among them, then a newer one of
// another kind that says the opposite, and pins that every read of a pull
// request's or a repository's verdicts answers with the first, but the one
// that asks which request judged last. Read the
// other way round, a whole verdict that holds its pull request is never
// lifted by a question answered after it.
func TestVerdictReads_OnlyAWholeVerdictStandsForThePullRequest(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	verdicts, turns := narvipg.NewReviewVerdictStore(pool), narvipg.NewTurnStore(pool)
	session, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceGithub})
	if err != nil {
		t.Fatal(err)
	}
	since := pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}
	str := func(s string) *string { return &s }
	insert := func(repo string, pr int32, head string, kind *string, shippable, path string) sqlcgen.ReviewVerdict {
		t.Helper()
		attempt, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusCompleted})
		if err != nil {
			t.Fatal(err)
		}
		row, err := verdicts.Insert(ctx, sqlcgen.InsertReviewVerdictParams{
			RepoFullName: repo, PrNumber: pr, HeadSha: head, RiskLevel: "low", Premise: "ok", BlastRadius: []byte("[]"), FilesChanged: 1,
			TestsCoverage: "adequate", DocsDrift: "none", ProposedShippable: "auto", Shippable: shippable, AttemptID: attempt.ID, ReviewPath: &path, Kind: kind,
			DigestArchDecisions: []byte(`[{"decision": "` + head + `"}]`), ArchDecisionTags: []byte(`["auth"]`), ArchDecisionRoots: []byte(`[]`), AncestorChain: []byte(`[]`),
		})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	for i, whole := range []*string{str("whole"), nil} {
		for j, other := range []string{"narrowed", "delta", "unknown", "a later kind"} {
			for k, held := range []bool{false, true} {
				name := other + " after a verdict of kind " + map[bool]string{true: "NULL", false: "whole"}[whole == nil]
				repo, pr := "acme/kinds-"+string(rune('a'+i))+string(rune('a'+j))+string(rune('a'+k)), int32(7)
				if _, err := narvipg.NewRepoSettingsStore(pool).UpsertLiveEgressEnabled(ctx, repo, true); err != nil {
					t.Fatal(err)
				}
				first, second := "auto", "needs_human"
				if held {
					first, second = second, first
				}
				want := insert(repo, pr, "sha-whole", whole, first, "deep")
				insert(repo, pr, "sha-other", str(other), second, "light")

				latest, err := verdicts.GetLatest(ctx, repo, pr)
				if err != nil || latest.ID != want.ID {
					t.Errorf("%s: the latest verdict is %s's (%v), want the whole one", name, latest.HeadSha, err)
				}
				if latest, err = verdicts.GetLatestNonShadow(ctx, repo, pr); err != nil || latest.ID != want.ID {
					t.Errorf("%s: the latest live verdict is %s's (%v), want the whole one", name, latest.HeadSha, err)
				}
				if path, err := verdicts.GetLatestFloorReviewPath(ctx, repo, pr, []string{"none"}); err != nil || path == nil || *path != "deep" {
					t.Errorf("%s: the depth floor is %v (%v), want the whole review's", name, path, err)
				}
				candidates, err := verdicts.ListLatestAutoApproved(ctx, repo, since, 20)
				if err != nil {
					t.Fatal(err)
				}
				if held && len(candidates) != 0 {
					t.Errorf("%s: auto-merge takes %s's verdict, but the whole one holds the pull request", name, candidates[0].HeadSha)
				}
				if !held && (len(candidates) != 1 || candidates[0].ID != want.ID) {
					t.Errorf("%s: auto-merge finds %d candidates, want the whole verdict", name, len(candidates))
				}
				for list, read := range map[string]func() ([]sqlcgen.ReviewVerdict, error){
					"history":     func() ([]sqlcgen.ReviewVerdict, error) { return verdicts.ListForPR(ctx, repo, pr, 20) },
					"window":      func() ([]sqlcgen.ReviewVerdict, error) { return verdicts.ListInWindow(ctx, repo, since, 20) },
					"live window": func() ([]sqlcgen.ReviewVerdict, error) { return verdicts.ListNonShadowInWindow(ctx, repo, since, 20) },
				} {
					if rows, err := read(); err != nil || len(rows) != 1 || rows[0].ID != want.ID {
						t.Errorf("%s: the %s lists %d verdicts (%v), want the whole one", name, list, len(rows), err)
					}
				}
				if gated, err := verdicts.ListGatedArchDecisions(ctx, repo, 99, []string{"auth"}, []string{}, 20); err != nil || len(gated) != 1 {
					t.Errorf("%s: %d gated decisions (%v), want the whole review's", name, len(gated), err)
				}
				if recent, err := verdicts.ListRecentArchDecisions(ctx, repo, 99, 20); err != nil || len(recent) != 1 {
					t.Errorf("%s: %d recent decisions (%v), want the whole review's", name, len(recent), err)
				}

				// Whether a newer request already judged the pull request is
				// asked of every verdict: a review attempt created before
				// the other verdict's turn is not the newest.
				var between pgtype.Timestamptz
				if err := pool.QueryRow(ctx, `SELECT max(t.created_at) - interval '1 microsecond' FROM turns t JOIN review_verdicts v ON v.attempt_id = t.id WHERE v.repo_full_name = $1`, repo).Scan(&between); err != nil {
					t.Fatal(err)
				}
				if newest, err := verdicts.IsNewestAttempt(ctx, repo, pr, between); err != nil || newest {
					t.Errorf("%s: a review attempt created before the other verdict's turn reads as the newest (%v)", name, err)
				}
			}
		}
	}
}

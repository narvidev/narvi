//go:build integration

package reviewverdict_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestApplyFindingStatuses pins the decision's writes in the verdict's
// transaction, through the real store (§22.1.2's amendment): a confirmation
// is written only when the status and the baselines the reads before the
// transaction judged are still those of the row; a read whose baseline
// moved since, or that misses a head stated since, reads unread and
// confirms nothing; a verdict that is not whole confirms nothing; a fix
// applied at a head where the finding was stated lapses whatever the
// verdict's kind, even when a review attempt was created since; a verdict
// whose attempt is older than one already recorded neither confirms nor
// lapses anything; and one whose session holds a review attempt created
// since confirms nothing.
func TestApplyFindingStatuses(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	findings := narvipg.NewReviewFindingStore(pool)
	verdicts := narvipg.NewReviewVerdictStore(pool)
	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	const repo = "acme/apply-statuses"
	stateAt := func(t *testing.T, pr int32, hash, head string, first bool) {
		t.Helper()
		var verdictID string
		if err := pool.QueryRow(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
			VALUES ($1, $2, $3, 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto') RETURNING id::text`, repo, pr, head).Scan(&verdictID); err != nil {
			t.Fatalf("seed the verdict: %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO review_verdict_findings (verdict_id, identity_hash, presence, severity, first_publication) VALUES ($1::uuid, $2, 'reported', 'high', $3)`, verdictID, hash, first); err != nil {
			t.Fatalf("seed the history: %v", err)
		}
	}
	seed := func(t *testing.T, pr int32, hash string) {
		t.Helper()
		lastSeen := "sha-1"
		if _, err := findings.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{RepoFullName: repo, PrNumber: pr, IdentityHash: hash, Severity: "high", FilePath: "a.go", Description: "A finding.", LastSeenHeadSha: &lastSeen}); err != nil {
			t.Fatalf("seed: %v", err)
		}
		stateAt(t, pr, hash, "sha-1", true)
	}
	// The seeded verdicts carry no attempt, so they rank by their post
	// time: an attempt created an hour from now is the newest, one created
	// in 2000 is older than every one of them.
	newest := pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}
	older := pgtype.Timestamptz{Time: time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true}
	// createdSince is a review attempt created after everything seeded so
	// far, read at its own creation time, in a session where another review
	// attempt is created after it.
	createdSince := pgtype.Timestamptz{}
	// attempt is a review attempt in a session of its own, read as created
	// at createdAt, or, for createdSince, as created when it was with a
	// newer attempt in its session.
	attempt := func(t *testing.T, createdAt pgtype.Timestamptz) sqlcgen.Turn {
		t.Helper()
		session, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
		if err != nil {
			t.Fatalf("create the session: %v", err)
		}
		a, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusPending, IsReviewAttempt: true})
		if err != nil {
			t.Fatalf("create the attempt: %v", err)
		}
		if createdAt.Valid {
			a.CreatedAt = createdAt
		} else if _, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusPending, IsReviewAttempt: true}); err != nil {
			t.Fatalf("create the newer attempt: %v", err)
		}
		return a
	}
	applyAs := func(t *testing.T, pr int32, createdAt pgtype.Timestamptz, whole bool, head string, reads map[string]appreviewverdict.CodeRead, hash string) []reviewpost.StatusChange {
		t.Helper()
		stored, err := appreviewverdict.ReadStoredFindings(ctx, findings, repo, pr)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		changes, err := appreviewverdict.ApplyFindingStatuses(ctx, findings, verdicts, turns, repo, pr, attempt(t, createdAt), whole, head, stored, nil,
			[]reviewpost.MatchedOutcome{{IdentityHash: hash, Outcome: reviewpost.OutcomeFixed}}, reads)
		if err != nil {
			t.Fatalf("ApplyFindingStatuses: %v", err)
		}
		return changes
	}
	status := func(t *testing.T, pr int32, hash string) string {
		t.Helper()
		row, err := findings.Get(ctx, repo, pr, hash)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		return row.Status
	}
	changed := func(baselines ...string) map[string]appreviewverdict.CodeRead {
		return map[string]appreviewverdict.CodeRead{"f": {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusOpen, Baselines: baselines}}
	}

	for i, tc := range []struct {
		name    string
		whole   bool
		stated  string
		attempt pgtype.Timestamptz
		reads   map[string]appreviewverdict.CodeRead
		want    string
	}{
		{"the baselines read are the row's", true, "", newest, changed("sha-1"), "fixed"},
		{"a baseline moved since the read", true, "", newest, changed("sha-0"), "open"},
		{"read for another status", true, "", newest, map[string]appreviewverdict.CodeRead{"f": {Change: reviewpost.CodeChanged, Status: reviewpost.FindingStatusRebutted, Baselines: []string{"sha-1"}}}, "open"},
		{"never read", true, "", newest, nil, "open"},
		{"not whole", false, "", newest, changed("sha-1"), "open"},
		{"a head stated since the read", true, "sha-0", newest, changed("sha-1"), "open"},
		{"read against every stated head", true, "sha-0", newest, changed("sha-0", "sha-1"), "fixed"},
		{"an older attempt than a recorded verdict", true, "", older, changed("sha-1"), "open"},
		{"a review attempt created since", true, "", createdSince, changed("sha-1"), "open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := int32(10 + i)
			seed(t, pr, "f")
			if tc.stated != "" {
				stateAt(t, pr, "f", tc.stated, false)
			}
			changes := applyAs(t, pr, tc.attempt, tc.whole, "sha-2", tc.reads, "f")
			if got := status(t, pr, "f"); got != tc.want {
				t.Errorf("status = %s, want %s (changes %+v)", got, tc.want, changes)
			}
			wantChanges := []reviewpost.StatusChange(nil)
			if tc.want == "fixed" {
				wantChanges = []reviewpost.StatusChange{{IdentityHash: "f", From: reviewpost.FindingStatusOpen, To: reviewpost.FindingStatusFixed}}
			}
			if !reflect.DeepEqual(changes, wantChanges) {
				t.Errorf("changes = %+v, want %+v", changes, wantChanges)
			}
		})
	}

	t.Run("a fix applied lapses at a stated head, whatever the kind", func(t *testing.T) {
		const pr = 30
		seed(t, pr, "f")
		if _, err := findings.MarkFixApplied(ctx, repo, pr, "f", ""); err != nil {
			t.Fatalf("apply: %v", err)
		}
		if changes := applyAs(t, pr, older, false, "sha-1", nil, "f"); changes != nil || status(t, pr, "f") != "fix_applied" {
			t.Errorf("an older attempt: changes %+v, status %s; want nothing moved", changes, status(t, pr, "f"))
		}
		if changes := applyAs(t, pr, createdSince, false, "sha-1", nil, "f"); len(changes) != 1 || status(t, pr, "f") != "open" {
			t.Errorf("changes %+v, status %s; want the lapse to open", changes, status(t, pr, "f"))
		}
	})
}

// TestIsNewestAttempt pins the read the newest-verdict rule rests on,
// against GetLatest itself: an attempt is the newest exactly when the
// verdict it is about to record is the one GetLatest returns; a verdict
// already recorded for a later attempt, or for the same attempt time at a
// later post time, ranks above it, and so does a tie on both keys; another
// pull request's verdicts, those
// of the same number in another repository, and an attempt with no
// creation time do not count.
func TestIsNewestAttempt(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	verdicts := narvipg.NewReviewVerdictStore(pool)
	const repo = "acme/newest-attempt"
	at := func(d time.Duration) pgtype.Timestamptz {
		return pgtype.Timestamptz{Time: time.Now().Add(d), Valid: true}
	}
	recordIn := func(t *testing.T, repo string, pr int32, postedAt pgtype.Timestamptz) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable, created_at)
			VALUES ($1, $2, 'sha-1', 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto', $3)`, repo, pr, postedAt); err != nil {
			t.Fatalf("record a verdict: %v", err)
		}
	}
	record := func(t *testing.T, pr int32, postedAt pgtype.Timestamptz) { recordIn(t, repo, pr, postedAt) }
	newest := func(t *testing.T, pr int32, attempt pgtype.Timestamptz) bool {
		t.Helper()
		got, err := verdicts.IsNewestAttempt(ctx, repo, pr, attempt)
		if err != nil {
			t.Fatalf("IsNewestAttempt: %v", err)
		}
		return got
	}
	if !newest(t, 1, at(0)) {
		t.Error("with no verdict recorded, an attempt is not the newest")
	}
	record(t, 2, at(-time.Hour))
	record(t, 3, at(time.Hour))
	if !newest(t, 2, at(0)) {
		t.Error("an attempt created after the recorded verdict is not the newest")
	}
	if newest(t, 3, at(0)) {
		t.Error("an attempt created before a recorded verdict reads as the newest")
	}
	if newest(t, 2, pgtype.Timestamptz{}) {
		t.Error("an attempt with no creation time reads as the newest")
	}
	// Later verdicts of another pull request, and of the same pull request
	// number in another repository, do not count.
	recordIn(t, repo+"-elsewhere", 2, at(2*time.Hour))
	if !newest(t, 2, at(0)) || !newest(t, 1, at(0)) {
		t.Error("another pull request's or another repository's later verdict ranks above")
	}
	// Same attempt time: the later post ranks first. A row posted in the
	// future outranks this transaction's now(); one posted before it does
	// not.
	tie, later := at(-time.Minute), at(time.Hour)
	record(t, 4, later)
	if newest(t, 4, later) {
		t.Error("a recorded verdict with the same attempt time and a later post time reads as below")
	}
	record(t, 5, tie)
	if !newest(t, 5, tie) {
		t.Error("a recorded verdict with the same attempt time and an earlier post time reads as above")
	}
	// A tie on both keys, which only the random id would break: a verdict
	// recorded in this very transaction, with no attempt, at its now().
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var postedAt pgtype.Timestamptz
	if err := tx.QueryRow(ctx, `INSERT INTO review_verdicts (repo_full_name, pr_number, head_sha, risk_level, premise, blast_radius, files_changed, tests_coverage, docs_drift, proposed_shippable, shippable)
		VALUES ($1, 6, 'sha-1', 'low', 'ok', '[]', 1, 'adequate', 'none', 'auto', 'auto') RETURNING created_at`, repo).Scan(&postedAt); err != nil {
		t.Fatalf("record a verdict in the transaction: %v", err)
	}
	if got, err := verdicts.WithTx(tx).IsNewestAttempt(ctx, repo, 6, postedAt); err != nil || got {
		t.Errorf("a tie on both keys reads as the newest (%v, %v)", got, err)
	}
}

// TestReviewAttemptCreatedSince pins the read the confirmation's newest
// created attempt rests on: another review attempt of the session created
// after the attempt, or at the same instant, counts; the attempt itself, an
// earlier attempt, a turn that is no review attempt, an attempt ended for a
// reason of its own and an attempt of another session do not; an attempt
// with no session, id or creation time reads as one created since.
func TestReviewAttemptCreatedSince(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	sessions := narvipg.NewSessionStore(pool)
	turns := narvipg.NewTurnStore(pool)
	newSession := func(t *testing.T) pgtype.UUID {
		t.Helper()
		s, err := sessions.Create(ctx, sqlcgen.CreateSessionParams{SpawnSource: sqlcgen.SessionSpawnSourceWeb})
		if err != nil {
			t.Fatalf("create a session: %v", err)
		}
		return s.ID
	}
	create := func(t *testing.T, session pgtype.UUID, reviewAttempt bool) sqlcgen.Turn {
		t.Helper()
		turn, err := turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session, Status: sqlcgen.TurnStatusPending, IsReviewAttempt: reviewAttempt})
		if err != nil {
			t.Fatalf("create a turn: %v", err)
		}
		return turn
	}
	since := func(t *testing.T, attempt sqlcgen.Turn) bool {
		t.Helper()
		got, err := turns.ReviewAttemptCreatedSince(ctx, attempt)
		if err != nil {
			t.Fatalf("ReviewAttemptCreatedSince: %v", err)
		}
		return got
	}
	for _, tc := range []struct {
		name  string
		after func(t *testing.T, attempt sqlcgen.Turn)
		want  bool
	}{
		{"the attempt alone", func(*testing.T, sqlcgen.Turn) {}, false},
		{"a review attempt created after", func(t *testing.T, a sqlcgen.Turn) { create(t, a.SessionID, true) }, true},
		{"a review attempt created at the same instant", func(t *testing.T, a sqlcgen.Turn) {
			tie := create(t, a.SessionID, true)
			if _, err := pool.Exec(ctx, `UPDATE turns SET created_at = $2 WHERE id = $1`, tie.ID, a.CreatedAt); err != nil {
				t.Fatalf("tie the creation times: %v", err)
			}
		}, true},
		{"a review attempt created before", func(t *testing.T, a sqlcgen.Turn) {
			earlier := create(t, a.SessionID, true)
			if _, err := pool.Exec(ctx, `UPDATE turns SET created_at = $2::timestamptz - interval '1 minute' WHERE id = $1`, earlier.ID, a.CreatedAt); err != nil {
				t.Fatalf("move the creation time back: %v", err)
			}
		}, false},
		{"a turn that is no review attempt, created after", func(t *testing.T, a sqlcgen.Turn) { create(t, a.SessionID, false) }, false},
		{"a review attempt ended for a reason of its own, created after", func(t *testing.T, a sqlcgen.Turn) {
			ended := create(t, a.SessionID, true)
			if _, err := pool.Exec(ctx, `UPDATE turns SET end_reason = 'context_moved' WHERE id = $1`, ended.ID); err != nil {
				t.Fatalf("end the attempt: %v", err)
			}
		}, false},
		{"a review attempt of another session, created after", func(t *testing.T, _ sqlcgen.Turn) { create(t, newSession(t), true) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempt := create(t, newSession(t), true)
			tc.after(t, attempt)
			if got := since(t, attempt); got != tc.want {
				t.Errorf("ReviewAttemptCreatedSince = %v, want %v", got, tc.want)
			}
		})
	}
	attempt := create(t, newSession(t), true)
	for name, edit := range map[string]func(*sqlcgen.Turn){
		"no session":       func(a *sqlcgen.Turn) { a.SessionID = pgtype.UUID{} },
		"no id":            func(a *sqlcgen.Turn) { a.ID = pgtype.UUID{} },
		"no creation time": func(a *sqlcgen.Turn) { a.CreatedAt = pgtype.Timestamptz{} },
	} {
		unknown := attempt
		edit(&unknown)
		if !since(t, unknown) {
			t.Errorf("an attempt with %s reads as the newest created", name)
		}
	}
}

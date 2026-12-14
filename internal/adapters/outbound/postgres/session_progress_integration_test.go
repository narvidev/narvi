//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// This file is a session's last observable progress on a real database
// (technical plan §40.3's amendment, migrations/000199): the merge writer
// marks the build sessions that opened a pull request and the review
// sessions claiming it, at the code host's closed_at; a redelivery changes
// nothing; no writer ever moves a mark back; and deliveries touching
// overlapping sessions, beside the per-session mark, never deadlock.

// progressEpoch is the instant a test rewinds a session's mark to, so any
// writer's instant after it is a visible move.
var progressEpoch = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

// rewindProgress sets sessionID's mark to at with kind.
func rewindProgress(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, at time.Time, kind string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = $2, progress_observed_kind = $3 WHERE id = $1`, sessionID, at, kind); err != nil {
		t.Fatalf("rewind the session's mark: %v", err)
	}
}

// readProgress reads sessionID's mark: its instant, and its kind ("" for
// NULL).
func readProgress(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) (time.Time, string) {
	t.Helper()
	var at time.Time
	var kind *string
	if err := pool.QueryRow(ctx, `SELECT progress_observed_at, progress_observed_kind FROM sessions WHERE id = $1`, sessionID).Scan(&at, &kind); err != nil {
		t.Fatalf("read the session's mark: %v", err)
	}
	if kind == nil {
		return at, ""
	}
	return at, *kind
}

// buildSessionWithPR creates a session whose 'pr' artifact records url, as
// recordPRArtifact writes it.
func buildSessionWithPR(ctx context.Context, t *testing.T, pool *pgxpool.Pool, url string) pgtype.UUID {
	t.Helper()
	id := guardTestSession(ctx, t, pool)
	if _, err := narvipg.NewArtifactStore(pool).Create(ctx, sqlcgen.CreateArtifactParams{
		SessionID: id, Type: sqlcgen.ArtifactTypePr, Url: url, Metadata: []byte(`{}`),
	}); err != nil {
		t.Fatalf("create the pr artifact: %v", err)
	}
	return id
}

// reviewSessionClaiming creates a session claiming repo#number, as the
// GitHub ingress's coalescer attaches it.
func reviewSessionClaiming(ctx context.Context, t *testing.T, pool *pgxpool.Pool, repo string, number int32) pgtype.UUID {
	t.Helper()
	id := guardTestSession(ctx, t, pool)
	prSessions := narvipg.NewGitHubPRSessionStore(pool)
	if err := prSessions.EnsureRow(ctx, repo, number); err != nil {
		t.Fatalf("ensure the claim row: %v", err)
	}
	if err := prSessions.SetSessionID(ctx, repo, number, id); err != nil {
		t.Fatalf("attach the review session: %v", err)
	}
	return id
}

// TestProgressMark_MergeWebhookMarksBuildAndReviewSessions (the store's
// half; the webhook's is in internal/adapters/inbound/github): a merged
// pull request marks the build session whose 'pr' artifact has its URL and
// the review session claiming it, at closed_at, kind pr_merged; a session
// whose pull request is another, a claim on another pull request, and a
// claim row with no session are untouched; a session both opened and
// claims it is marked once.
func TestProgressMark_MergeWebhookMarksBuildAndReviewSessions(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	const repo = "acme/progress-merge"
	url := "https://github.com/" + repo + "/pull/7"

	build := buildSessionWithPR(ctx, t, pool, url)
	review := reviewSessionClaiming(ctx, t, pool, repo, 7)
	both := buildSessionWithPR(ctx, t, pool, "https://github.com/"+repo+"/pull/8")
	if err := narvipg.NewGitHubPRSessionStore(pool).EnsureRow(ctx, repo, 8); err != nil {
		t.Fatal(err)
	}
	if err := narvipg.NewGitHubPRSessionStore(pool).SetSessionID(ctx, repo, 8, both); err != nil {
		t.Fatal(err)
	}
	otherPR := buildSessionWithPR(ctx, t, pool, "https://github.com/"+repo+"/pull/9")
	otherClaim := reviewSessionClaiming(ctx, t, pool, repo, 10)
	if err := narvipg.NewGitHubPRSessionStore(pool).EnsureRow(ctx, repo, 11); err != nil {
		t.Fatal(err)
	}
	for _, id := range []pgtype.UUID{build, review, both, otherPR, otherClaim} {
		rewindProgress(ctx, t, pool, id, progressEpoch, "session_started")
	}

	closedAt := time.Date(2026, 1, 15, 12, 30, 0, 0, time.UTC)
	store := narvipg.NewGitHubPRSessionStore(pool)
	if n, err := store.MarkSessionsProgressForMergedPR(ctx, repo, 7, url, closedAt); err != nil || n != 2 {
		t.Fatalf("merge of #7 marked %d sessions (%v), want the build and the review session", n, err)
	}
	if n, err := store.MarkSessionsProgressForMergedPR(ctx, repo, 8, "https://github.com/"+repo+"/pull/8", closedAt); err != nil || n != 1 {
		t.Fatalf("merge of #8 marked %d sessions (%v), want the one that opened and claims it, once", n, err)
	}
	if n, err := store.MarkSessionsProgressForMergedPR(ctx, repo, 11, "", closedAt); err != nil || n != 0 {
		t.Fatalf("merge of #11 (a claim with no session, no URL) marked %d sessions (%v), want none", n, err)
	}
	for _, tc := range []struct {
		name string
		id   pgtype.UUID
		at   time.Time
		kind string
	}{
		{"the build session", build, closedAt, "pr_merged"},
		{"the review session", review, closedAt, "pr_merged"},
		{"the session that opened and claims it", both, closedAt, "pr_merged"},
		{"a session whose pull request is another", otherPR, progressEpoch, "session_started"},
		{"a claim on another pull request", otherClaim, progressEpoch, "session_started"},
	} {
		if at, kind := readProgress(ctx, t, pool, tc.id); !at.Equal(tc.at) || kind != tc.kind {
			t.Errorf("%s: mark %v %q, want %v %q", tc.name, at, kind, tc.at, tc.kind)
		}
	}
}

// TestProgressMark_MergeRedeliveryIsIdempotent: the same merge delivered
// again writes the same closed_at, which moves nothing -- not the instant,
// not the kind, even after a later mark of another kind -- and the window
// opens at the code host's closed_at, never at the delivery's instant.
func TestProgressMark_MergeRedeliveryIsIdempotent(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	const repo = "acme/progress-redelivery"
	url := "https://github.com/" + repo + "/pull/3"
	build := buildSessionWithPR(ctx, t, pool, url)
	rewindProgress(ctx, t, pool, build, progressEpoch, "session_started")
	store := narvipg.NewGitHubPRSessionStore(pool)
	closedAt := time.Date(2026, 2, 1, 9, 0, 0, 0, time.UTC)

	for i := range 2 {
		if n, err := store.MarkSessionsProgressForMergedPR(ctx, repo, 3, url, closedAt); err != nil || n != 1 {
			t.Fatalf("delivery %d marked %d sessions (%v), want 1", i+1, n, err)
		}
		if at, kind := readProgress(ctx, t, pool, build); !at.Equal(closedAt) || kind != "pr_merged" {
			t.Fatalf("after delivery %d: mark %v %q, want the code host's closed_at %v, pr_merged", i+1, at, kind, closedAt)
		}
	}

	// A person resumes the session after the merge; the merge redelivered
	// once more names the earlier instant and changes nothing.
	if err := narvipg.NewSessionStore(pool).MarkSessionProgress(ctx, build, sessionguard.ProgressPersonResumed); err != nil {
		t.Fatal(err)
	}
	resumedAt, kind := readProgress(ctx, t, pool, build)
	if !resumedAt.After(closedAt) || kind != "person_resumed" {
		t.Fatalf("after a person's act: mark %v %q, want after %v, person_resumed", resumedAt, kind, closedAt)
	}
	if _, err := store.MarkSessionsProgressForMergedPR(ctx, repo, 3, url, closedAt); err != nil {
		t.Fatal(err)
	}
	if at, kind := readProgress(ctx, t, pool, build); !at.Equal(resumedAt) || kind != "person_resumed" {
		t.Fatalf("after a redelivery behind a person's act: mark %v %q, want %v person_resumed kept", at, kind, resumedAt)
	}
}

// TestProgressMark_OlderInstantNeverMovesTheMark: neither writer moves a
// mark back, nor renames its kind: a merge whose closed_at is before the
// mark, and a mark at a transaction's now() behind one already in the
// future, leave instant and kind as they were. A later instant moves both.
func TestProgressMark_OlderInstantNeverMovesTheMark(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	const repo = "acme/progress-older"
	url := "https://github.com/" + repo + "/pull/4"
	session := buildSessionWithPR(ctx, t, pool, url)
	store := narvipg.NewGitHubPRSessionStore(pool)
	sessions := narvipg.NewSessionStore(pool)

	marked := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	rewindProgress(ctx, t, pool, session, marked, "pr_created")
	if _, err := store.MarkSessionsProgressForMergedPR(ctx, repo, 4, url, marked.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if at, kind := readProgress(ctx, t, pool, session); !at.Equal(marked) || kind != "pr_created" {
		t.Fatalf("after an older merge: mark %v %q, want %v pr_created kept", at, kind, marked)
	}
	if _, err := store.MarkSessionsProgressForMergedPR(ctx, repo, 4, url, marked); err != nil {
		t.Fatal(err)
	}
	if at, kind := readProgress(ctx, t, pool, session); !at.Equal(marked) || kind != "pr_created" {
		t.Fatalf("after a merge at the mark's own instant: mark %v %q, want %v pr_created kept: the kind follows the instant", at, kind, marked)
	}

	future := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Microsecond)
	rewindProgress(ctx, t, pool, session, future, "pr_merged")
	if err := sessions.MarkSessionProgress(ctx, session, sessionguard.ProgressPersonResumed); err != nil {
		t.Fatal(err)
	}
	if at, kind := readProgress(ctx, t, pool, session); !at.Equal(future) || kind != "pr_merged" {
		t.Fatalf("after a mark at now() behind a later one: mark %v %q, want %v pr_merged kept", at, kind, future)
	}

	rewindProgress(ctx, t, pool, session, progressEpoch, "session_started")
	if err := sessions.MarkSessionProgress(ctx, session, sessionguard.ProgressPRCreated); err != nil {
		t.Fatal(err)
	}
	if at, kind := readProgress(ctx, t, pool, session); !at.After(progressEpoch) || kind != "pr_created" {
		t.Fatalf("after a later mark: mark %v %q, want moved past %v, pr_created", at, kind, progressEpoch)
	}
}

// TestProgressMark_ConcurrentMergesNeverDeadlock: merge deliveries whose
// sessions overlap, run at once beside per-session marks taken in their
// own transactions under the session's row lock (as the session actor and
// the guard take them), all commit: the merge locks its sessions in id
// order before it writes any. Each session ends at its latest instant.
func TestProgressMark_ConcurrentMergesNeverDeadlock(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	const repo = "acme/progress-concurrent"
	const sessionsPerPR = 6
	urls := []string{"https://github.com/" + repo + "/pull/1", "https://github.com/" + repo + "/pull/2"}

	// PR 1 belongs to sessions 0..5, PR 2 to sessions 3..8: three shared.
	var ids []pgtype.UUID
	for i := range sessionsPerPR + 3 {
		id := guardTestSession(ctx, t, pool)
		ids = append(ids, id)
		rewindProgress(ctx, t, pool, id, progressEpoch, "session_started")
		for pr, url := range urls {
			lo := pr * 3
			if i >= lo && i < lo+sessionsPerPR {
				if _, err := narvipg.NewArtifactStore(pool).Create(ctx, sqlcgen.CreateArtifactParams{SessionID: id, Type: sqlcgen.ArtifactTypePr, Url: url, Metadata: []byte(`{}`)}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	store := narvipg.NewGitHubPRSessionStore(pool)
	sessions := narvipg.NewSessionStore(pool)
	closedAt := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)

	for round := range 20 {
		g, gctx := errgroup.WithContext(ctx)
		for pr, url := range urls {
			g.Go(func() error {
				n, err := store.MarkSessionsProgressForMergedPR(gctx, repo, int32(pr+1), url, closedAt.Add(time.Duration(round)*time.Second))
				if err == nil && n != sessionsPerPR {
					return fmt.Errorf("merge of #%d marked %d sessions, want %d", pr+1, n, sessionsPerPR)
				}
				return err
			})
		}
		for _, id := range []pgtype.UUID{ids[3], ids[5], ids[4]} {
			g.Go(func() error {
				return pgx.BeginFunc(gctx, pool, func(tx pgx.Tx) error {
					if _, err := sessions.WithTx(tx).GetActorEpochForUpdate(gctx, id); err != nil {
						return err
					}
					return sessions.WithTx(tx).MarkSessionProgress(gctx, id, sessionguard.ProgressPersonResumed)
				})
			})
		}
		if err := g.Wait(); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
				t.Fatalf("round %d: a deadlock between overlapping merge deliveries: %v", round, err)
			}
			t.Fatalf("round %d: %v", round, err)
		}
	}
	last := closedAt.Add(19 * time.Second)
	for i, id := range ids {
		at, kind := readProgress(ctx, t, pool, id)
		switch i {
		case 3, 4, 5:
			if kind != "person_resumed" || !at.After(last) {
				t.Errorf("shared session %d: mark %v %q, want a person's act after %v", i, at, kind, last)
			}
		default:
			if !at.Equal(last) || kind != "pr_merged" {
				t.Errorf("session %d: mark %v %q, want the last merge %v pr_merged", i, at, kind, last)
			}
		}
	}
}

// TestProgressMark_MergeLocksItsSessionsInIdOrder: the merge locks every
// session it marks in id order before it writes any, which is what keeps
// two deliveries with overlapping sessions from deadlocking. With the
// lowest-id session held by another transaction, the merge waits on it
// holding no other session's lock: each of the others can still be locked
// NOWAIT. The sessions are inserted, and their pull requests recorded, in
// descending id order, so a merge that locked them in the order it reads
// them would hold some before it reached the lowest.
func TestProgressMark_MergeLocksItsSessionsInIdOrder(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	const repo = "acme/progress-lock-order"
	url := "https://github.com/" + repo + "/pull/5"

	const n = 8
	prefix := uuid.NewString()[2:]
	ids := make([]pgtype.UUID, n)
	for i := n - 1; i >= 0; i-- {
		var id pgtype.UUID
		if err := id.Scan(fmt.Sprintf("%02x%s", 0x10*(i+1), prefix)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO sessions (id, spawn_source, repos) VALUES ($1, 'web', '[]'::jsonb)`, id); err != nil {
			t.Fatalf("insert session %d: %v", i, err)
		}
		if _, err := narvipg.NewArtifactStore(pool).Create(ctx, sqlcgen.CreateArtifactParams{SessionID: id, Type: sqlcgen.ArtifactTypePr, Url: url, Metadata: []byte(`{}`)}); err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}

	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT 1 FROM sessions WHERE id = $1 FOR UPDATE`, ids[0]); err != nil {
		t.Fatal(err)
	}

	g, gctx := errgroup.WithContext(ctx)
	var marked int64
	g.Go(func() error {
		var err error
		marked, err = narvipg.NewGitHubPRSessionStore(pool).MarkSessionsProgressForMergedPR(gctx, repo, 5, url, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
		return err
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		var waiting int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE wait_event_type = 'Lock' AND query LIKE '%name: MarkSessionsProgressForMergedPR%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the merge never waited on the held session")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for i := 1; i < n; i++ {
		probe, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = probe.Exec(ctx, `SELECT 1 FROM sessions WHERE id = $1 FOR UPDATE NOWAIT`, ids[i])
		_ = probe.Rollback(ctx)
		if err != nil {
			t.Errorf("session %d is locked while the merge waits on the lowest id (%v): it locked out of id order", i, err)
		}
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := g.Wait(); err != nil || marked != n {
		t.Fatalf("the merge marked %d sessions (%v), want %d", marked, err, n)
	}
}

//go:build integration

package slack_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestProgressMark_ChatReplyIsAResumption: a linked person's reply in a
// session's thread is a person's act the session guard admits, so it
// resumes the session (person_resumed, technical plan §40.3's amendment),
// in the transaction that creates its turn. The mention that created the
// session is one too: the chat surface creates the session bare, then asks
// the guard for its first turn, as for any reply.
func TestProgressMark_ChatReplyIsAResumption(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	auditLog := narvipg.NewAuditLogStore(pool)
	recordingServer, recordedBodies := newFakeSlackRecordingWithUsersInfo(t, "unused", "unused@example.com")
	linkSlackIdentityForTest(ctx, t, pool, "U0TESTUSER", sqlcgen.UserRoleMaintainer)
	linkSlackIdentityForTest(ctx, t, pool, "U0OTHERUSER", sqlcgen.UserRoleMaintainer)
	rig := newSlackPlanGateTestRig(t, pool, recordingServer, auditLog)
	drain := func() {
		for {
			select {
			case <-recordedBodies:
			case <-time.After(50 * time.Millisecond):
				return
			}
		}
	}

	rec := httptest.NewRecorder()
	rig.handler(rec, signedSlackRequest(t, appMentionEnvelope("Ev0PROGRESS001", "C0PROGRESS", "1700000070.000100", "", "start this task")))
	if rec.Code != http.StatusOK {
		t.Fatalf("first mention: status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	drain()
	mapping, err := rig.threads.Get(ctx, "C0PROGRESS", "1700000070.000100")
	if err != nil {
		t.Fatalf("Get thread mapping: %v", err)
	}
	var kind *string
	if err := pool.QueryRow(ctx, `SELECT progress_observed_kind FROM sessions WHERE id = $1`, mapping.SessionID).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind == nil || *kind != "person_resumed" {
		t.Fatalf("a session the mention created reads kind %v, want person_resumed: its first turn is a person's act the guard admitted", kind)
	}
	// The first turn ends, so the reply is not dropped behind it; under
	// the session's row lock, as every writer of its turns is.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := narvipg.NewSessionStore(pool).WithTx(tx).GetActorEpochForUpdate(ctx, mapping.SessionID); err != nil {
		t.Fatalf("lock the session: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE turns SET status = 'completed', dispatched_at = now(), completed_at = now() WHERE session_id = $1`, mapping.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE sessions SET progress_observed_at = '2020-01-01T00:00:00Z', progress_observed_kind = 'session_started' WHERE id = $1`, mapping.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	rec = httptest.NewRecorder()
	rig.handler(rec, signedSlackRequest(t, messageEnvelope("Ev0PROGRESS002", "C0PROGRESS", "1700000071.000200", "1700000070.000100", "one more thing please")))
	if rec.Code != http.StatusOK {
		t.Fatalf("reply: status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	drain()
	var turns int
	var newest, at time.Time
	if err := pool.QueryRow(ctx, `SELECT count(*), max(created_at) FROM turns WHERE session_id = $1`, mapping.SessionID).Scan(&turns, &newest); err != nil {
		t.Fatal(err)
	}
	if turns != 2 {
		t.Fatalf("turns = %d, want the reply's turn", turns)
	}
	if err := pool.QueryRow(ctx, `SELECT progress_observed_at, progress_observed_kind FROM sessions WHERE id = $1`, mapping.SessionID).Scan(&at, &kind); err != nil {
		t.Fatal(err)
	}
	if kind == nil || *kind != "person_resumed" || !at.Equal(newest) {
		t.Fatalf("after a person's reply: mark %v %v, want person_resumed at its turn's creation %v", at, kind, newest)
	}
}

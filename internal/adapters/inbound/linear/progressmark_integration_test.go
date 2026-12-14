//go:build integration

package linear_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/adapters/inbound/linear"
	"github.com/narvidev/narvi/internal/adapters/outbound/linearapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
)

// TestProgressMark_IssueTrackerPromptIsAResumption: a linked person's prompt
// on a session's agent session in the issue tracker is a person's act the
// session guard admits, so it resumes the session (person_resumed,
// technical plan §40.3's amendment), in the transaction that creates its
// turn.
func TestProgressMark_IssueTrackerPromptIsAResumption(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	deps := newHandlerDeps(t, pool)
	deps.Plans = narvipg.NewPlanStore(pool)
	deps.Events = narvipg.NewEventStore(pool)
	deps.PlanDocuments = narvipg.NewPlanDocumentStore(pool)
	deps.Outbox = narvipg.NewOutboxStore(pool, false)
	deps.Participants = narvipg.NewParticipantStore(pool)

	const agentSessionID = "agent-session-progress"
	const organizationID = "org-progress"
	installLinearFixture(ctx, t, pool, organizationID, deps.TokenEncryptionKey)
	stub, _ := newGenericLinearGraphQLStub(t)
	deps.LinearClient = linearapi.New(stub.Client(), stub.URL)
	deps.IdentityLink = newIdentityLinkDepsForTest(pool, deps.AuditLog)
	const replierID = "linear-progress-1"
	linkLinearIdentityForTest(ctx, t, pool, replierID, sqlcgen.UserRoleMaintainer)
	handler := linear.NewWebhookHandler(deps)

	session, err := narvipg.NewSessionStore(pool).Create(ctx, sqlcgen.CreateSessionParams{
		SpawnSource: sqlcgen.SessionSpawnSourceLinear,
		Repos:       []byte(`[{"url": "https://github.com/acme/linear-progress.git"}]`),
	})
	if err != nil {
		t.Fatalf("create linear-origin session: %v", err)
	}
	agentSessions := narvipg.NewLinearAgentSessionStore(pool)
	if _, err := agentSessions.Claim(ctx, agentSessionID, organizationID); err != nil {
		t.Fatalf("claim agent session: %v", err)
	}
	if err := agentSessions.SetSessionID(ctx, agentSessionID, session.ID); err != nil {
		t.Fatalf("attach session id: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = '2020-01-01T00:00:00Z', progress_observed_kind = 'session_started' WHERE id = $1`, session.ID); err != nil {
		t.Fatal(err)
	}

	rec := postWebhook(t, handler, agentSessionPromptedPayloadWithUser(agentSessionID, organizationID, replierID, "one more change please"), "delivery-progress")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	var turns int
	var newest, at time.Time
	var kind *string
	if err := pool.QueryRow(ctx, `SELECT count(*), max(created_at) FROM turns WHERE session_id = $1`, session.ID).Scan(&turns, &newest); err != nil {
		t.Fatal(err)
	}
	if turns != 1 {
		t.Fatalf("turns = %d, want the prompt's turn", turns)
	}
	if err := pool.QueryRow(ctx, `SELECT progress_observed_at, progress_observed_kind FROM sessions WHERE id = $1`, session.ID).Scan(&at, &kind); err != nil {
		t.Fatal(err)
	}
	if kind == nil || *kind != "person_resumed" || !at.Equal(newest) {
		t.Fatalf("after a person's prompt: mark %v %v, want person_resumed at its turn's creation %v", at, kind, newest)
	}
}

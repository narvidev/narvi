//go:build integration

package httpapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/turnguard"
)

// This file is a session's last observable progress as the REST routes
// meet it (technical plan §40.3's amendment): a person's act the session
// guard admits -- a prompt, the review button, a plan approval, a workflow
// decision -- resumes the session (person_resumed) in the transaction that
// creates its turn; a refused act, and an admitted one whose transaction
// rolls back, mark nothing; and nothing the agent posts about its own work
// -- a workflow step's outcome, a review verdict, an epistemic outcome,
// composition findings -- moves it.

// progressMarkEpoch is the instant a test rewinds a session's mark to, so
// any writer's instant after it is a visible move.
var progressMarkEpoch = time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)

func rewindProgressMark(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `UPDATE sessions SET progress_observed_at = $2, progress_observed_kind = 'session_started' WHERE id = $1`, sessionID, progressMarkEpoch); err != nil {
		t.Fatalf("rewind the session's mark: %v", err)
	}
}

func progressMark(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) (time.Time, string) {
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

// assertProgressUnmoved fails unless sessionID's mark is still the rewound
// one.
func assertProgressUnmoved(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID, what string) {
	t.Helper()
	if at, kind := progressMark(ctx, t, pool, sessionID); !at.Equal(progressMarkEpoch) || kind != "session_started" {
		t.Fatalf("after %s: mark %v %q, want it unmoved (%v session_started)", what, at, kind, progressMarkEpoch)
	}
}

// assertResumedWithItsTurn fails unless sessionID's mark is person_resumed
// at its newest turn's creation: the act's own transaction wrote both.
func assertResumedWithItsTurn(ctx context.Context, t *testing.T, pool *pgxpool.Pool, sessionID pgtype.UUID) {
	t.Helper()
	var newest time.Time
	if err := pool.QueryRow(ctx, `SELECT max(created_at) FROM turns WHERE session_id = $1`, sessionID).Scan(&newest); err != nil {
		t.Fatalf("read the session's newest turn: %v", err)
	}
	if at, kind := progressMark(ctx, t, pool, sessionID); kind != "person_resumed" || !at.Equal(newest) {
		t.Fatalf("mark %v %q, want person_resumed at its turn's creation %v", at, kind, newest)
	}
}

// TestProgressMark_APersonsActIsAResumption (the REST half; the chat
// surface's, the issue tracker's and the code host's are in their own
// packages): every person's act the guard admits resumes the session, in
// the transaction that creates the turn it asks for.
func TestProgressMark_APersonsActIsAResumption(t *testing.T) {
	ctx := context.Background()

	t.Run("a REST prompt", func(t *testing.T) {
		rig := newTestRig(t)
		owner, token := rig.createAuthenticatedUser(ctx, t)
		session := createSessionForUser(ctx, t, rig, owner.ID, nil)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", turnBody("go on"), nil, token); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		assertResumedWithItsTurn(ctx, t, rig.pool, session.ID)
	})

	t.Run("the review button", func(t *testing.T) {
		rig := newTestRig(t)
		owner, _ := rig.createAuthenticatedUser(ctx, t)
		_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
		session := rig.createOwnedGitHubReviewSession(ctx, t, owner.ID, "acme/progress-button", 61)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/review/retrigger", nil, nil, token); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		assertResumedWithItsTurn(ctx, t, rig.pool, session.ID)
	})

	t.Run("a plan approval", func(t *testing.T) {
		rig := newTestRig(t)
		owner, token := rig.createAuthenticatedUser(ctx, t)
		session := createSessionForUser(ctx, t, rig, owner.ID, nil)
		plan := seedAwaitingApprovalPlan(ctx, t, rig, session.ID, 1)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/plans/"+plan.ID.String()+"/approve", nil, nil, token); status != http.StatusOK {
			t.Fatalf("status %d, want 200", status)
		}
		assertResumedWithItsTurn(ctx, t, rig.pool, session.ID)
	})

	for _, tc := range []struct{ name, body string }{
		{"a workflow step approved", `{"verdict":"approve","text":null}`},
		{"a workflow step revised", `{"verdict":"revise","text":"try again"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			owner, token := rig.createAuthenticatedUser(ctx, t)
			session := createSessionForUser(ctx, t, rig, owner.ID, nil)
			runID, stepRunID, _ := seedAwaitingDecisionRun(ctx, t, rig, session.ID, 2, "ok")
			rewindProgressMark(ctx, t, rig.pool, session.ID)
			if status := rig.doJSON(t, http.MethodPost, decidePath(runID, stepRunID), []byte(tc.body), nil, token); status != http.StatusOK {
				t.Fatalf("status %d, want 200", status)
			}
			assertResumedWithItsTurn(ctx, t, rig.pool, session.ID)
		})
	}
}

// TestProgressMark_ARefusedActMarksNothing: a person's act the guard
// refuses -- a prompt, a plan approval, a workflow decision on a session
// past its cap -- marks nothing; nor does an act the guard admitted whose
// transaction then rolls back (a prompt naming an attachment that is not
// the session's): the mark is written in the act's own transaction.
func TestProgressMark_ARefusedActMarksNothing(t *testing.T) {
	ctx := context.Background()
	seed := spendCapSeed{repo: "acme/progress-refused", cap: "1.00", spent: "1.000000"}

	t.Run("a refused prompt", func(t *testing.T) {
		rig := newTestRig(t)
		owner, token := rig.createAuthenticatedUser(ctx, t)
		session := createSessionForUser(ctx, t, rig, owner.ID, nil)
		seedSpendCap(ctx, t, rig.pool, session.ID, seed, false)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", turnBody("go on"), nil, token); status != http.StatusConflict {
			t.Fatalf("status %d, want 409", status)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "a refused prompt")
	})

	t.Run("a refused plan approval", func(t *testing.T) {
		rig := newTestRig(t)
		owner, token := rig.createAuthenticatedUser(ctx, t)
		session := createSessionForUser(ctx, t, rig, owner.ID, nil)
		seedSpendCap(ctx, t, rig.pool, session.ID, seed, false)
		plan := seedAwaitingApprovalPlan(ctx, t, rig, session.ID, 1)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/plans/"+plan.ID.String()+"/approve", nil, nil, token); status != http.StatusConflict {
			t.Fatalf("status %d, want 409", status)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "a refused plan approval")
	})

	t.Run("a refused workflow decision", func(t *testing.T) {
		rig := newTestRig(t)
		owner, token := rig.createAuthenticatedUser(ctx, t)
		session := createSessionForUser(ctx, t, rig, owner.ID, nil)
		seedSpendCap(ctx, t, rig.pool, session.ID, seed, false)
		runID, stepRunID, _ := seedAwaitingDecisionRun(ctx, t, rig, session.ID, 2, "ok")
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status := rig.doJSON(t, http.MethodPost, decidePath(runID, stepRunID), []byte(`{"verdict":"approve","text":null}`), nil, token); status != http.StatusConflict {
			t.Fatalf("status %d, want 409", status)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "a refused workflow decision")
	})

	// The chat surface (a plan button, a verdict typed in the thread) and
	// the issue tracker (a verdict on the agent session) approve a plan
	// through DecidePlan. Approving a plan that a revision superseded
	// decides nothing: the guard admits the person's act, the guarded
	// update touches no row, and the transaction must not commit.
	t.Run("a chat or issue-tracker approval of a superseded plan", func(t *testing.T) {
		rig := newTestRig(t)
		owner, _ := rig.createAuthenticatedUser(ctx, t)
		session := createSessionForUser(ctx, t, rig, owner.ID, nil)
		plan := seedAwaitingApprovalPlan(ctx, t, rig, session.ID, 1)
		if _, err := rig.pool.Exec(ctx, `UPDATE plans SET status = 'superseded' WHERE id = $1`, plan.ID); err != nil {
			t.Fatal(err)
		}
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		turnsBefore := countSessionTurns(ctx, t, rig.pool, session.ID)
		outcome, err := httpapi.DecidePlan(ctx, rig.pool, rig.sessions, rig.turns, rig.plans, rig.events, rig.planDocuments, rig.outbox, rig.linearAgentSessions, rig.auditLog, rig.registry,
			turnguard.New(rig.pool, nil, false), session.ID, plan.ID, httpapi.PlanVerdictApprove, owner.ID, false)
		if err != nil || outcome.Won {
			t.Fatalf("DecidePlan = %+v, %v; want nothing decided, no error", outcome, err)
		}
		if n := countSessionTurns(ctx, t, rig.pool, session.ID); n != turnsBefore {
			t.Fatalf("turns = %d, want the %d it had", n, turnsBefore)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "an approval that decided nothing")
	})

	t.Run("an admitted prompt rolled back", func(t *testing.T) {
		rig := newTestRig(t)
		owner, token := rig.createAuthenticatedUser(ctx, t)
		session := createSessionForUser(ctx, t, rig, owner.ID, nil)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		body := []byte(`{"prompt":"see the file","modelId":null,"effort":null,"planMode":false,"attachmentIds":["` + uuid.NewString() + `"]}`)
		if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", body, nil, token); status != http.StatusBadRequest {
			t.Fatalf("status %d, want 400: the attachment is not the session's", status)
		}
		if n := countSessionTurns(ctx, t, rig.pool, session.ID); n != 0 {
			t.Fatalf("turns = %d, want none", n)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "an admitted prompt whose transaction rolled back")
	})
}

// TestProgressMark_AgentPostsNeverMove (the agent's HTTP posts; the
// session actor's events are in internal/app/sessionactor): each post the
// sandbox makes about its own work is accepted and recorded, and none
// moves the session's mark -- an agent's own claim of progress is not
// progress.
func TestProgressMark_AgentPostsNeverMove(t *testing.T) {
	ctx := context.Background()

	t.Run("a workflow step's outcome", func(t *testing.T) {
		rig := newTestRig(t)
		session := bareSessionWithSandbox(ctx, t, rig, "progress-step-outcome")
		if _, _, cerr := httpapi.CreateTurnCore(ctx, rig.pool, rig.sessions, rig.turns, rig.plans, nil, rig.auditLog, rig.registry, turnguard.New(rig.pool, nil, false), session.ID, "do the thing", nil, false, false, pgtype.UUID{}, httpapi.RejectIfOpen); cerr != nil {
			t.Fatalf("CreateTurnCore: %d %q", cerr.Status, cerr.Message)
		}
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status, _ := postWorkflowStepOutcome(t, rig, session.ID.String(), "progress-step-outcome", "1", `{"status":"ok","summary":"all done, it works"}`); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "a step outcome")
	})

	t.Run("a review verdict", func(t *testing.T) {
		rig := newTestRig(t)
		session := setupReviewSessionWithSandbox(ctx, t, rig, "acme/progress-verdict", 62)
		seedDispatchedTurn(ctx, t, rig, session.ID)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, validVerdictRequestJSON()); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "a review verdict")
	})

	t.Run("an epistemic outcome", func(t *testing.T) {
		rig := newTestRig(t)
		session := bareSessionWithSandbox(ctx, t, rig, "progress-epistemic")
		createProcessingTurn(ctx, t, rig, session.ID, false)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status, _ := postEpistemicOutcome(t, rig, session.ID.String(), "progress-epistemic", "1", validEpistemicOutcomeRequestJSON("none")); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "an epistemic outcome")
	})

	t.Run("composition findings", func(t *testing.T) {
		rig := newTestRig(t)
		session := bareSessionWithSandbox(ctx, t, rig, "progress-composition")
		createReleaseManifestCheck(ctx, t, rig, session.ID)
		rewindProgressMark(ctx, t, rig.pool, session.ID)
		if status, _ := postReleaseCompositionFindings(t, rig, session.ID.String(), "progress-composition", "1", validCompositionFindingsRequestJSON("")); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		assertProgressUnmoved(ctx, t, rig.pool, session.ID, "composition findings")
	})
}

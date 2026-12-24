//go:build integration

package sessionactor

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// This file proves technical plan §36.2 at a turn's end, against real
// Postgres: a whole review attempt that completed with no verdict gets one
// follow-up turn asking for the verdict, and its not-assessed emission
// waits for that follow-up; a follow-up that misses too, or a reminder
// something drops, fails the turn with its missing artifact; a narrowed
// request that ended without an answer tells its requester; and evidence
// that cannot be read never fails a turn.

const artifactRigRepo = "acme/widgets"

// artifactRigOptions shapes the processing turn an artifactRig starts
// with: a whole review attempt by default.
type artifactRigOptions struct {
	notAttempt bool    // a turn no review was asked of
	narrowed   bool    // a narrowed request: a mention, no review attempt
	noHead     bool    // a turn with no review head recorded
	prompt     string  // its stored prompt, "" for none
	depth      string  // its review depth, "" for none
	trigger    *string // its request trigger
}

type artifactRig struct {
	pool      *pgxpool.Pool
	sessionID pgtype.UUID
	turnID    pgtype.UUID
	actor     *Actor
	turns     *narvipg.TurnStore
}

func newArtifactRig(ctx context.Context, t *testing.T, opts artifactRigOptions) *artifactRig {
	t.Helper()
	pool := newTestPool(t)
	sessionID := createTestSessionWithSpawnSource(ctx, t, pool, sqlcgen.SessionSpawnSourceGithub)
	if _, err := narvipg.NewSandboxStore(pool).Create(ctx, sessionID); err != nil {
		t.Fatalf("create sandbox: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO github_pr_sessions (repo_full_name, pr_number, session_id) VALUES ($1, 7, $2)`, artifactRigRepo, sessionID); err != nil {
		t.Fatalf("claim the pull request: %v", err)
	}
	params := sqlcgen.CreateTurnParams{
		SessionID:       sessionID,
		Status:          sqlcgen.TurnStatusProcessing,
		IsReviewAttempt: !opts.notAttempt && !opts.narrowed,
		RequestTrigger:  opts.trigger,
		ModelID:         strPtr("provider/review-model"),
		Effort:          strPtr("high"),
	}
	if mode := turn.ReviewModeOf(params.IsReviewAttempt, opts.narrowed); mode != "" {
		params.ReviewMode = strPtr(string(mode))
	}
	if !opts.noHead {
		params.ReviewHeadSha = strPtr("cafef00d")
	}
	if opts.prompt != "" {
		params.Prompt = &opts.prompt
	}
	if opts.depth != "" {
		params.ReviewDepth = &opts.depth
	}
	turns := narvipg.NewTurnStore(pool)
	created, err := turns.Create(ctx, params)
	if err != nil {
		t.Fatalf("create the processing turn: %v", err)
	}
	r, err := NewRegistry(ctx, pool, platform.DefaultTimeouts(), nil, nil, nil, "", nil, nil, "", nil, false)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	t.Cleanup(func() { _ = r.Shutdown() })
	a, err := r.GetOrSpawn(ctx, sessionID)
	if err != nil {
		t.Fatalf("GetOrSpawn: %v", err)
	}
	return &artifactRig{pool: pool, sessionID: sessionID, turnID: created.ID, actor: a, turns: turns}
}

// end sends the agent's execution_complete with outcome, and returns the
// raw frame so a test can redeliver it.
func (r *artifactRig) end(ctx context.Context, t *testing.T, outcome sandboxws.ExecutionCompleteOutcome) json.RawMessage {
	t.Helper()
	raw := executionCompleteRaw(t, r.sessionID.String(), 1, outcome)
	r.send(ctx, t, raw)
	return raw
}

func (r *artifactRig) send(ctx context.Context, t *testing.T, raw json.RawMessage) {
	t.Helper()
	var peek struct {
		MessageID string `json:"messageId"`
	}
	_ = json.Unmarshal(raw, &peek)
	sendSandboxEventForTest(ctx, t, r.actor, SandboxEvent{Type: "execution_complete", Gen: 1, MessageID: peek.MessageID, Raw: raw})
	barrier(ctx, t, r.actor)
}

func (r *artifactRig) turn(ctx context.Context, t *testing.T, id pgtype.UUID) sqlcgen.Turn {
	t.Helper()
	got, err := r.turns.Get(ctx, id)
	if err != nil {
		t.Fatalf("get turn: %v", err)
	}
	return got
}

// followUps lists the turns reminding the rig's turn.
func (r *artifactRig) followUps(ctx context.Context, t *testing.T) []sqlcgen.Turn {
	t.Helper()
	all, err := r.turns.ListForSession(ctx, r.sessionID)
	if err != nil {
		t.Fatalf("list turns: %v", err)
	}
	var out []sqlcgen.Turn
	for _, tt := range all {
		if tt.ReminderOf.Valid {
			out = append(out, tt)
		}
	}
	return out
}

// startFollowUp moves the sole follow-up to processing, as its dispatch
// would.
func (r *artifactRig) startFollowUp(ctx context.Context, t *testing.T) sqlcgen.Turn {
	t.Helper()
	f := r.followUps(ctx, t)
	if len(f) != 1 {
		t.Fatalf("follow-ups = %d, want 1", len(f))
	}
	if _, err := r.pool.Exec(ctx, `UPDATE turns SET status = 'processing', dispatched_at = now() - interval '2 hours', dispatched_sandbox_gen = 1 WHERE id = $1`, f[0].ID); err != nil {
		t.Fatalf("start the follow-up: %v", err)
	}
	return f[0]
}

// postVerdictFor records a verdict attributed to turnID, as the verdict
// endpoint does: its review_verdicts row and the turn's evidence.
func (r *artifactRig) postVerdictFor(ctx context.Context, t *testing.T, turnID pgtype.UUID) {
	t.Helper()
	if _, err := narvipg.NewReviewVerdictStore(r.pool).Insert(ctx, sqlcgen.InsertReviewVerdictParams{
		RepoFullName: artifactRigRepo, PrNumber: 7, HeadSha: "cafef00d", RiskLevel: "low", Premise: "ok",
		BlastRadius: []byte("[]"), FilesChanged: 1, TestsCoverage: "adequate", DocsDrift: "none",
		ProposedShippable: "auto", Shippable: "auto", SessionID: r.sessionID,
		ArchDecisionTags: []byte("[]"), ArchDecisionRoots: []byte("[]"), AncestorChain: []byte("[]"), AttemptID: turnID,
	}); err != nil {
		t.Fatalf("insert the verdict: %v", err)
	}
	if n, err := r.turns.StampVerdictPosted(ctx, turnID); err != nil || n != 1 {
		t.Fatalf("stamp the verdict: %d rows, %v", n, err)
	}
}

// reviewChecks returns the review-check emissions enqueued for the
// session, oldest first.
func (r *artifactRig) reviewChecks(ctx context.Context, t *testing.T) []ports.ReviewCheckPayload {
	t.Helper()
	rows, err := r.pool.Query(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY id`, r.sessionID, string(ports.NotificationKindGitHubReviewCheck))
	if err != nil {
		t.Fatalf("query review checks: %v", err)
	}
	var raws [][]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			t.Fatalf("scan: %v", err)
		}
		raws = append(raws, raw)
	}
	rows.Close()
	out := make([]ports.ReviewCheckPayload, 0, len(raws))
	for _, raw := range raws {
		var p ports.ReviewCheckPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("unmarshal review check: %v", err)
		}
		out = append(out, p)
	}
	return out
}

func (r *artifactRig) verdictComments(ctx context.Context, t *testing.T) []githubapi.VerdictPayload {
	t.Helper()
	rows, err := r.pool.Query(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY id`, r.sessionID, string(ports.NotificationKindGitHubVerdict))
	if err != nil {
		t.Fatalf("query verdict rows: %v", err)
	}
	var raws [][]byte
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			rows.Close()
			t.Fatalf("scan: %v", err)
		}
		raws = append(raws, raw)
	}
	rows.Close()
	out := make([]githubapi.VerdictPayload, 0, len(raws))
	for _, raw := range raws {
		var p githubapi.VerdictPayload
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatalf("unmarshal verdict payload: %v", err)
		}
		out = append(out, p)
	}
	return out
}

func (r *artifactRig) warnings(ctx context.Context, t *testing.T, contains string) int {
	t.Helper()
	return countRows(ctx, t, r.pool, `SELECT count(*) FROM events WHERE session_id = $1 AND type = 'warning' AND payload->>'message' LIKE '%' || $2 || '%'`, r.sessionID, contains)
}

func missingOf(tt sqlcgen.Turn) string {
	if tt.MissingArtifact == nil {
		return ""
	}
	return *tt.MissingArtifact
}

// assertNotAssessed checks the session enqueued exactly one review-check
// emission, not assessed, for attemptID, with reason.
func assertNotAssessed(t *testing.T, checks []ports.ReviewCheckPayload, attemptID pgtype.UUID, reason reviewcheck.NotAssessedReason) {
	t.Helper()
	if len(checks) != 1 {
		t.Fatalf("review-check emissions = %d (%+v), want 1", len(checks), checks)
	}
	c := checks[0]
	if c.Phase != string(reviewcheck.PhaseTerminalNotAssessed) || c.AttemptID != attemptID.String() || c.NotAssessedReason != string(reason) {
		t.Errorf("emission phase %q attempt %s reason %q, want %q for %s with %q", c.Phase, c.AttemptID, c.NotAssessedReason,
			reviewcheck.PhaseTerminalNotAssessed, attemptID.String(), reason)
	}
}

// TestArtifactEnd_WholeReviewWithNoVerdict_RemindsOnce: the attempt stays
// completed, one follow-up asks for the verdict alone -- no attempt, no
// head, context or trigger, the attempt's model, effort and depth -- the
// session reads active, and no check is emitted yet. A redelivered end
// creates nothing more.
func TestArtifactEnd_WholeReviewWithNoVerdict_RemindsOnce(t *testing.T) {
	ctx := context.Background()
	rig := newArtifactRig(ctx, t, artifactRigOptions{depth: "deep"})
	raw := rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)

	reminded := rig.turn(ctx, t, rig.turnID)
	if reminded.Status != sqlcgen.TurnStatusCompleted || missingOf(reminded) != "" {
		t.Fatalf("reminded turn %s missing %q, want completed with nothing recorded", reminded.Status, missingOf(reminded))
	}
	f := rig.followUps(ctx, t)
	if len(f) != 1 {
		t.Fatalf("follow-ups = %d, want exactly 1", len(f))
	}
	fu := f[0]
	if fu.ReminderOf != rig.turnID || fu.Status != sqlcgen.TurnStatusPending || fu.IsReviewAttempt ||
		fu.ReviewHeadSha != nil || fu.RequestTrigger != nil || len(fu.ReviewVerdictContext) != 0 || fu.ReviewDepth != nil {
		t.Errorf("follow-up %+v: want pending, reminding the attempt, no attempt, head, trigger, context or depth of its own", fu)
	}
	if fu.ModelID == nil || *fu.ModelID != "provider/review-model" || fu.Effort == nil || *fu.Effort != "high" {
		t.Errorf("follow-up model %v effort %v, want the attempt's", fu.ModelID, fu.Effort)
	}
	if fu.Prompt == nil || *fu.Prompt != review.RenderVerdictReminderPrompt(true) {
		t.Errorf("follow-up prompt is not the deep verdict reminder:\n%v", fu.Prompt)
	}
	if checks := rig.reviewChecks(ctx, t); len(checks) != 0 {
		t.Errorf("review-check emissions = %+v, want none while the follow-up is open", checks)
	}
	sessionRow, err := narvipg.NewSessionStore(rig.pool).Get(ctx, rig.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if sessionRow.Status == sqlcgen.SessionStatusCompleted || sessionRow.Status == sqlcgen.SessionStatusFailed {
		t.Errorf("session status = %q, want it to read the open follow-up", sessionRow.Status)
	}

	rig.send(ctx, t, raw)
	if f := rig.followUps(ctx, t); len(f) != 1 {
		t.Errorf("follow-ups after a redelivered end = %d, want still 1", len(f))
	}
}

// TestArtifactEnd_FollowUpSettles: whatever ends the follow-up releases
// the attempt's emission -- assessed when the verdict came (nothing
// emitted here), not assessed otherwise, no_verdict when the follow-up was
// itself failed for it.
func TestArtifactEnd_FollowUpSettles(t *testing.T) {
	for _, tc := range []struct {
		name        string
		post        bool
		end         func(ctx context.Context, t *testing.T, rig *artifactRig)
		wantStatus  sqlcgen.TurnStatus
		wantMissing string
		wantChecks  int
		wantReason  reviewcheck.NotAssessedReason
	}{
		{"the follow-up posts", true, func(ctx context.Context, t *testing.T, rig *artifactRig) {
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
		}, sqlcgen.TurnStatusCompleted, "", 0, ""},
		{"the follow-up misses", false, func(ctx context.Context, t *testing.T, rig *artifactRig) {
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
		}, sqlcgen.TurnStatusFailed, "verdict", 1, reviewcheck.NotAssessedNoVerdict},
		{"the follow-up fails", false, func(ctx context.Context, t *testing.T, rig *artifactRig) {
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeFailed)
		}, sqlcgen.TurnStatusFailed, "", 1, ""},
		{"the follow-up is cancelled", false, func(ctx context.Context, t *testing.T, rig *artifactRig) {
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCancelled)
		}, sqlcgen.TurnStatusCancelled, "", 1, ""},
		{"the follow-up times out", false, func(ctx context.Context, t *testing.T, rig *artifactRig) {
			if err := rig.actor.Send(ctx, TimerFired{Name: TimerTurnDeadline}); err != nil {
				t.Fatal(err)
			}
			barrier(ctx, t, rig.actor)
		}, sqlcgen.TurnStatusFailed, "", 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newArtifactRig(ctx, t, artifactRigOptions{})
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
			fu := rig.startFollowUp(ctx, t)
			if tc.post {
				rig.postVerdictFor(ctx, t, rig.turnID)
			}
			tc.end(ctx, t, rig)

			got := rig.turn(ctx, t, fu.ID)
			if got.Status != tc.wantStatus || missingOf(got) != tc.wantMissing {
				t.Errorf("follow-up %s missing %q, want %s missing %q", got.Status, missingOf(got), tc.wantStatus, tc.wantMissing)
			}
			if reminded := rig.turn(ctx, t, rig.turnID); reminded.Status != sqlcgen.TurnStatusCompleted || missingOf(reminded) != "" {
				t.Errorf("reminded turn %s missing %q, want completed, never rewritten", reminded.Status, missingOf(reminded))
			}
			checks := rig.reviewChecks(ctx, t)
			if tc.wantChecks == 0 {
				if len(checks) != 0 {
					t.Errorf("review-check emissions = %+v, want none: the attempt was assessed", checks)
				}
			} else {
				assertNotAssessed(t, checks, rig.turnID, tc.wantReason)
			}
			if f := rig.followUps(ctx, t); len(f) != 1 {
				t.Errorf("follow-ups = %d, want 1: a follow-up is never reminded", len(f))
			}
		})
	}
}

// TestArtifactEnd_ReminderDropped: another open turn, a standing stop, the
// freeze or the session guard drops the reminder, and the attempt is
// failed with its missing verdict at once, its check not assessed with
// no_verdict, and one warning.
func TestArtifactEnd_ReminderDropped(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(ctx context.Context, t *testing.T, rig *artifactRig)
	}{
		{"a person's turn is queued", func(ctx context.Context, t *testing.T, rig *artifactRig) {
			if _, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: rig.sessionID, Status: sqlcgen.TurnStatusPending, Prompt: strPtr("what does finding 2 mean?")}); err != nil {
				t.Fatal(err)
			}
		}},
		{"a person's stop stands", func(ctx context.Context, t *testing.T, rig *artifactRig) {
			if _, err := rig.pool.Exec(ctx, `UPDATE sessions SET stop_requested_at = now() WHERE id = $1`, rig.sessionID); err != nil {
				t.Fatal(err)
			}
		}},
		{"autonomy is frozen", func(ctx context.Context, t *testing.T, rig *artifactRig) {
			freezeAutonomyForActorTest(ctx, t, rig.pool)
		}},
		{"the session guard refuses", func(ctx context.Context, t *testing.T, rig *artifactRig) {
			setRepoCap(ctx, t, rig.pool, artifactRigRepo, "0.5")
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET cost_usd = 1.0, dispatched_at = now() WHERE id = $1`, rig.turnID); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newArtifactRig(ctx, t, artifactRigOptions{})
			tc.setup(ctx, t, rig)
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)

			got := rig.turn(ctx, t, rig.turnID)
			if got.Status != sqlcgen.TurnStatusFailed || missingOf(got) != "verdict" {
				t.Errorf("attempt %s missing %q, want failed missing verdict", got.Status, missingOf(got))
			}
			if f := rig.followUps(ctx, t); len(f) != 0 {
				t.Errorf("follow-ups = %d, want none", len(f))
			}
			assertNotAssessed(t, rig.reviewChecks(ctx, t), rig.turnID, reviewcheck.NotAssessedNoVerdict)
			if n := rig.warnings(ctx, t, "without posting the review verdict"); n != 1 {
				t.Errorf("missing-verdict warnings = %d, want 1", n)
			}
			if tc.name == "the session guard refuses" {
				assertGuardTextTrueOfTheSession(ctx, t, rig, sqlcgen.SessionStatusFailed)
			}
		})
	}
}

// TestArtifactReminder_NoProgress_Dropped: a review that completed without
// its verdict in a session past its no-progress budget gets no reminder --
// the follow-up is an automatic turn, refused -- and is failed for its
// missing verdict at once, its check not assessed, with the crossing's own
// warning beside the missing verdict's.
func TestArtifactReminder_NoProgress_Dropped(t *testing.T) {
	ctx := context.Background()
	rig := newArtifactRig(ctx, t, artifactRigOptions{})
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET cost_usd = 50, dispatched_at = now() WHERE id = $1`, rig.turnID); err != nil {
		t.Fatal(err)
	}
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)

	got := rig.turn(ctx, t, rig.turnID)
	if got.Status != sqlcgen.TurnStatusFailed || missingOf(got) != "verdict" {
		t.Errorf("attempt %s missing %q, want failed missing verdict", got.Status, missingOf(got))
	}
	if f := rig.followUps(ctx, t); len(f) != 0 {
		t.Errorf("follow-ups = %d, want none past the budget", len(f))
	}
	assertNotAssessed(t, rig.reviewChecks(ctx, t), rig.turnID, reviewcheck.NotAssessedNoVerdict)
	if n := rig.warnings(ctx, t, "without posting the review verdict"); n != 1 {
		t.Errorf("missing-verdict warnings = %d, want 1", n)
	}
	if n := rig.warnings(ctx, t, "This session now takes new turns only from a person's own act"); n != 1 {
		t.Errorf("no-progress warnings = %d, want the crossing's one", n)
	}
	assertGuardTextTrueOfTheSession(ctx, t, rig, sqlcgen.SessionStatusFailed)
}

// assertGuardTextTrueOfTheSession reads rig's session status -- wantStatus,
// here the failed attempt's, since §36.2's backstop failed it for its
// missing verdict once the guard refused its reminder -- and every guard
// text published for the session, its warning and its notice on the pull
// request, and fails if one says the session has not failed, which that
// status contradicts, or does not say what is true on every path: the guard
// fails no session and cancels no turn.
func assertGuardTextTrueOfTheSession(ctx context.Context, t *testing.T, rig *artifactRig, wantStatus sqlcgen.SessionStatus) {
	t.Helper()
	row, err := narvipg.NewSessionStore(rig.pool).Get(ctx, rig.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != wantStatus {
		t.Fatalf("session status %s, want %s", row.Status, wantStatus)
	}
	rows, err := rig.pool.Query(ctx, `
		SELECT payload->>'message' FROM events
		WHERE session_id = $1 AND type = 'warning' AND message_id <> '' AND payload->>'message' LIKE 'This session %new turns%'
		UNION ALL
		SELECT payload::text FROM outbox WHERE session_id = $1 AND kind = $2`, rig.sessionID, string(ports.NotificationKindGitHubSessionGuard))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		texts = append(texts, text)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(texts) < 2 {
		t.Fatalf("guard texts published = %d, want the crossing's warning and its notice", len(texts))
	}
	for _, text := range texts {
		if strings.Contains(text, "has not failed") {
			t.Errorf("session %s, but a guard text published for it says it has not failed: %q", row.Status, text)
		}
		if !strings.Contains(text, "The guard fails no session and cancels no turn.") {
			t.Errorf("guard text %q does not say the guard fails no session and cancels no turn", text)
		}
	}
}

// TestArtifactEnd_FailedEnd_NoReminder: a review that failed is never
// reminded or recorded as missing anything; its check goes out at once.
func TestArtifactEnd_FailedEnd_NoReminder(t *testing.T) {
	ctx := context.Background()
	rig := newArtifactRig(ctx, t, artifactRigOptions{})
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeFailed)
	got := rig.turn(ctx, t, rig.turnID)
	if got.Status != sqlcgen.TurnStatusFailed || missingOf(got) != "" {
		t.Errorf("attempt %s missing %q, want failed with nothing recorded", got.Status, missingOf(got))
	}
	if f := rig.followUps(ctx, t); len(f) != 0 {
		t.Errorf("follow-ups = %d, want none for a failed end", len(f))
	}
	assertNotAssessed(t, rig.reviewChecks(ctx, t), rig.turnID, "")
}

// TestArtifactEnd_PostedVerdict_EndsAsReported: an attempt whose verdict
// was recorded completes, reminded of nothing.
func TestArtifactEnd_PostedVerdict_EndsAsReported(t *testing.T) {
	ctx := context.Background()
	rig := newArtifactRig(ctx, t, artifactRigOptions{})
	rig.postVerdictFor(ctx, t, rig.turnID)
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
	if got := rig.turn(ctx, t, rig.turnID); got.Status != sqlcgen.TurnStatusCompleted || missingOf(got) != "" {
		t.Errorf("attempt %s missing %q, want completed", got.Status, missingOf(got))
	}
	if f := rig.followUps(ctx, t); len(f) != 0 {
		t.Errorf("follow-ups = %d, want none", len(f))
	}
	if checks := rig.reviewChecks(ctx, t); len(checks) != 0 {
		t.Errorf("review-check emissions = %+v, want none: the attempt was assessed", checks)
	}
}

// TestArtifactEnd_UnreadableEvidence_KeepsTheAgentsEnd: a follow-up whose
// reminded turn is in another session -- a correlator the backstop cannot
// trust -- completes as its agent reported, never failed.
func TestArtifactEnd_UnreadableEvidence_KeepsTheAgentsEnd(t *testing.T) {
	ctx := context.Background()
	rig := newArtifactRig(ctx, t, artifactRigOptions{notAttempt: true, noHead: true})
	other := createTestSessionWithSpawnSource(ctx, t, rig.pool, sqlcgen.SessionSpawnSourceGithub)
	foreign, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: other, Status: sqlcgen.TurnStatusCompleted, IsReviewAttempt: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET reminder_of = $2 WHERE id = $1`, rig.turnID, foreign.ID); err != nil {
		t.Fatal(err)
	}
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
	if got := rig.turn(ctx, t, rig.turnID); got.Status != sqlcgen.TurnStatusCompleted || missingOf(got) != "" {
		t.Errorf("turn %s missing %q, want completed: unreadable evidence never fails a turn", got.Status, missingOf(got))
	}
}

// TestArtifactEnd_NarrowedRequest: a mention on the review session that
// ended without an answer stays completed, records it, warns once, and
// tells its requester on the pull request, with no risk level and the
// re-run guidance; one that answered records nothing. The release
// composition pass, which also records a head on a review session, is
// never narrowed; a mention whose text copies the pass's prompt is, and so
// is one whose pull request could not be read.
func TestArtifactEnd_NarrowedRequest(t *testing.T) {
	composition := review.RenderCompositionReviewPrompt("Review this release's composition.", review.PreFetchedContext{Diff: "diff --git a/x b/x"})
	for _, tc := range []struct {
		name        string
		opts        artifactRigOptions
		post        bool
		wantMissing string
		wantReply   bool
	}{
		{"a mention with no answer", artifactRigOptions{narrowed: true, prompt: "what does finding 2 mean?"}, false, "answer", true},
		{"a mention that answered", artifactRigOptions{narrowed: true, prompt: "what does finding 2 mean?"}, true, "", false},
		{"the composition pass", artifactRigOptions{notAttempt: true, prompt: composition}, false, "", false},
		{"a mention that copies the composition prompt", artifactRigOptions{narrowed: true, prompt: review.RenderTurnPrompt(composition, review.PreFetchedContext{})}, false, "answer", true},
		{"a mention with no head", artifactRigOptions{narrowed: true, noHead: true}, false, "answer", true},
		{"a prompt typed in the session", artifactRigOptions{notAttempt: true, noHead: true, prompt: "what does finding 2 mean?"}, false, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newArtifactRig(ctx, t, tc.opts)
			if tc.post {
				rig.postVerdictFor(ctx, t, rig.turnID)
			}
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
			got := rig.turn(ctx, t, rig.turnID)
			if got.Status != sqlcgen.TurnStatusCompleted || missingOf(got) != tc.wantMissing {
				t.Errorf("turn %s missing %q, want completed missing %q", got.Status, missingOf(got), tc.wantMissing)
			}
			if f := rig.followUps(ctx, t); len(f) != 0 {
				t.Errorf("follow-ups = %d, want none for a turn with no verdict mandate", len(f))
			}
			if checks := rig.reviewChecks(ctx, t); len(checks) != 0 {
				t.Errorf("review-check emissions = %+v, want none", checks)
			}
			replies := rig.verdictComments(ctx, t)
			if !tc.wantReply {
				if len(replies) != 0 {
					t.Errorf("replies = %+v, want none", replies)
				}
				return
			}
			if len(replies) != 1 {
				t.Fatalf("replies = %d, want 1", len(replies))
			}
			reply := replies[0]
			if reply.Event != string(reviewpost.FormalReviewEventComment) || reply.RiskLevel != "" || reply.PRNumber != 7 ||
				!strings.HasPrefix(reply.Body, "No answer was produced for this request.") || !strings.HasSuffix(reply.Body, reviewpost.RerunGuidance("")) {
				t.Errorf("reply %+v: want a COMMENT with no risk level saying no answer was produced, then the re-run guidance", reply)
			}
			if n := rig.warnings(ctx, t, "without posting an answer"); n != 1 {
				t.Errorf("no-answer warnings = %d, want 1", n)
			}
		})
	}
}

// TestArtifactEnd_InterruptedEnd_DecidesNothing: an end its sandbox's
// stop interrupted is no end (technical plan §35.4): the turn stays
// processing, reminded of nothing and missing nothing.
func TestArtifactEnd_InterruptedEnd_DecidesNothing(t *testing.T) {
	ctx := context.Background()
	rig := newArtifactRig(ctx, t, artifactRigOptions{})
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET dispatched_sandbox_gen = 1 WHERE id = $1`, rig.turnID); err != nil {
		t.Fatal(err)
	}
	evt := typedEnd(1)
	sendSandboxEventForTest(ctx, t, rig.actor, evt)
	barrier(ctx, t, rig.actor)
	got := rig.turn(ctx, t, rig.turnID)
	if got.Status != sqlcgen.TurnStatusProcessing || missingOf(got) != "" {
		t.Errorf("turn %s missing %q, want still processing with nothing recorded", got.Status, missingOf(got))
	}
	if f := rig.followUps(ctx, t); len(f) != 0 {
		t.Errorf("follow-ups = %d, want none", len(f))
	}
}

// TestArtifactEnd_LateVerdict_NeverRewritesTheTurn: a verdict recorded
// after the attempt was failed for it is stamped as data; the attempt's
// status and missing artifact stay.
func TestArtifactEnd_LateVerdict_NeverRewritesTheTurn(t *testing.T) {
	ctx := context.Background()
	rig := newArtifactRig(ctx, t, artifactRigOptions{})
	freezeAutonomyForActorTest(ctx, t, rig.pool)
	rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
	rig.postVerdictFor(ctx, t, rig.turnID)
	if n, err := rig.turns.SetMissingArtifact(ctx, rig.turnID, "answer"); err != nil || n != 0 {
		t.Errorf("a missing artifact written after the end: %d rows, %v; want 0", n, err)
	}
	got := rig.turn(ctx, t, rig.turnID)
	if got.Status != sqlcgen.TurnStatusFailed || missingOf(got) != "verdict" || !got.VerdictPostedAt.Valid {
		t.Errorf("attempt %s missing %q stamped %v, want failed missing verdict, the late verdict stamped", got.Status, missingOf(got), got.VerdictPostedAt.Valid)
	}
}

// TestArtifactEnd_BackstoppedWorkflowAttempt_FailsBlocked: a workflow
// step's review attempt failed for its missing verdict -- here the freeze
// dropped its reminder -- finishes its step run failed, its implicit
// outcome blocked: the engine reads the recorded end, never the agent's.
func TestArtifactEnd_BackstoppedWorkflowAttempt_FailsBlocked(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	f := newWorkflowFreezeFixture(ctx, t, pool, "acme/backstopped-workflow", 1591)
	rig := newHoldRig(ctx, t, pool, f.sessionID, nil)
	freezeAutonomyForActorTest(ctx, t, pool)

	raw := executionCompleteRaw(t, f.sessionID.String(), 1, sandboxws.ExecutionCompleteOutcomeCompleted)
	var evt struct {
		MessageID string `json:"messageId"`
	}
	if err := json.Unmarshal(raw, &evt); err != nil {
		t.Fatal(err)
	}
	sendSandboxEventForTest(ctx, t, rig.actor, SandboxEvent{Type: "execution_complete", Gen: 1, MessageID: evt.MessageID, Raw: raw})
	barrier(ctx, t, rig.actor)

	got, err := f.turns.Get(ctx, f.turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != sqlcgen.TurnStatusFailed || missingOf(got) != "verdict" {
		t.Fatalf("attempt %s missing %q, want failed missing verdict", got.Status, missingOf(got))
	}
	var status string
	var outcome *string
	if err := pool.QueryRow(ctx, `SELECT status::text, outcome_status FROM workflow_step_runs WHERE id = $1`, f.firstAttempt.ID).Scan(&status, &outcome); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || outcome == nil || *outcome != "blocked" {
		t.Errorf("step run %s outcome %v, want failed, blocked", status, outcome)
	}
}

// TestArtifactEnd_FollowUpEndedBeforeDispatchReleasesTheAttempt: a
// follow-up still queued when something ends it before it runs releases
// the reminded attempt's not-assessed emission, which waited for it --
// the session guard at dispatch, whose ended turns post nothing of their
// own, with its refusal's reason, and a person's stop, with none. Raising
// the cap afterwards releases nothing twice.
func TestArtifactEnd_FollowUpEndedBeforeDispatchReleasesTheAttempt(t *testing.T) {
	for _, tc := range []struct {
		name       string
		end        func(ctx context.Context, t *testing.T, rig *artifactRig, followUp sqlcgen.Turn)
		wantStatus sqlcgen.TurnStatus
		wantEnd    string
		wantReason reviewcheck.NotAssessedReason
	}{
		{"the session guard ends it at dispatch", func(ctx context.Context, t *testing.T, rig *artifactRig, _ sqlcgen.Turn) {
			setRepoCap(ctx, t, rig.pool, artifactRigRepo, "0.30")
		}, sqlcgen.TurnStatusFailed, "spend_cap", reviewcheck.NotAssessedSpendCap},
		{"the no-progress budget ends it at dispatch", func(ctx context.Context, t *testing.T, rig *artifactRig, _ sqlcgen.Turn) {
			// Under its cap, past its budget: $50 of priced spend since the
			// session started.
			setRepoCap(ctx, t, rig.pool, artifactRigRepo, "100.00")
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET cost_usd = 50 WHERE id = $1`, rig.turnID); err != nil {
				t.Fatal(err)
			}
		}, sqlcgen.TurnStatusFailed, "no_progress", reviewcheck.NotAssessedNoProgress},
		{"a person's stop cancels it", func(ctx context.Context, t *testing.T, rig *artifactRig, followUp sqlcgen.Turn) {
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET stop_requested_at = now() WHERE id = $1`, followUp.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(ctx, `UPDATE sessions SET stop_requested_at = now() WHERE id = $1`, rig.sessionID); err != nil {
				t.Fatal(err)
			}
		}, sqlcgen.TurnStatusCancelled, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			rig := newArtifactRig(ctx, t, artifactRigOptions{})
			setRepoCap(ctx, t, rig.pool, artifactRigRepo, "1.00")
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET cost_usd = 0.40, dispatched_at = now() WHERE id = $1`, rig.turnID); err != nil {
				t.Fatal(err)
			}
			rig.end(ctx, t, sandboxws.ExecutionCompleteOutcomeCompleted)
			f := rig.followUps(ctx, t)
			if len(f) != 1 || f[0].Status != sqlcgen.TurnStatusPending {
				t.Fatalf("follow-ups %+v, want one pending: the guard admitted it under the cap", f)
			}
			if checks := rig.reviewChecks(ctx, t); len(checks) != 0 {
				t.Fatalf("review-check emissions = %+v, want none while the follow-up is queued", checks)
			}

			tc.end(ctx, t, rig, f[0])
			sendEnsureDispatched(ctx, t, rig.actor)
			barrier(ctx, t, rig.actor)

			got := rig.turn(ctx, t, f[0].ID)
			endReason := ""
			if got.EndReason != nil {
				endReason = *got.EndReason
			}
			if got.Status != tc.wantStatus || endReason != tc.wantEnd {
				t.Fatalf("follow-up %s end reason %q, want %s %q", got.Status, endReason, tc.wantStatus, tc.wantEnd)
			}
			if open, err := rig.turns.HasOpenReminder(ctx, rig.turnID); err != nil || open {
				t.Fatalf("open reminder = %v (%v), want none", open, err)
			}
			assertNotAssessed(t, rig.reviewChecks(ctx, t), rig.turnID, tc.wantReason)

			setRepoCap(ctx, t, rig.pool, artifactRigRepo, "100.00")
			sendEnsureDispatched(ctx, t, rig.actor)
			barrier(ctx, t, rig.actor)
			if checks := rig.reviewChecks(ctx, t); len(checks) != 1 {
				t.Errorf("review-check emissions after the cap was raised = %d, want still 1", len(checks))
			}
		})
	}
}

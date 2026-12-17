//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/review"
)

// This file proves technical plan §36.2's attribution in the verdict
// endpoint: a verdict posted by the follow-up that reminds a review is the
// reminded review's -- its attempt, head, creation time and depth -- its
// counter-review corroborated from the reminded turn's own sub-task window,
// and its evidence stamped on the reminded turn; and a verdict posted after
// its turn was failed for it is recorded as data, never rewriting the turn.

const (
	remindedMessageID = "reminded-dispatch-message-id"
	followUpMessageID = "follow-up-dispatch-message-id"
)

// seedRemindedReview seeds the reminded review attempt, completed, with
// head and depth (deep when deep), dispatched on gen 1 under
// remindedMessageID; then, when inRemindedWindow, a counter-reviewer
// sub-task started and finished in its window; then the follow-up,
// processing, dispatched after those events under followUpMessageID; then,
// when !inRemindedWindow, the same sub-task in the follow-up's window.
func seedRemindedReview(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, head string, deep, inRemindedWindow bool) (reminded, followUp sqlcgen.Turn) {
	t.Helper()
	if deep {
		reminded = seedProcessingDeepPathTurn(ctx, t, rig, sessionID, head, 1)
	} else {
		created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &head})
		if err != nil {
			t.Fatal(err)
		}
		reminded = created
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = 'completed', is_review_attempt = true, dispatched_message_id = $2 WHERE id = $1`, reminded.ID, remindedMessageID); err != nil {
		t.Fatalf("complete the reminded review: %v", err)
	}
	if inRemindedWindow {
		seedSubTaskStart(ctx, t, rig, sessionID, "msg-start-r", "subtask-r", review.CounterReviewerAgentName, 1)
		seedSubTaskFinish(ctx, t, rig, sessionID, "msg-finish-r", "subtask-r", "completed", 1)
	}
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReminderOf: reminded.ID})
	if err != nil {
		t.Fatalf("seed the follow-up: %v", err)
	}
	watermark, err := rig.events.MaxEventIDForSession(ctx, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	gen := int32(1)
	messageID := followUpMessageID
	followUp, err = rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{
		ID: created.ID, Status: sqlcgen.TurnStatusProcessing,
		DispatchedAt:         pgtype.Timestamptz{Time: dbDispatchedAt(ctx, t, rig), Valid: true},
		DispatchedSandboxGen: &gen, DispatchedEventID: &watermark, DispatchedMessageID: &messageID,
	})
	if err != nil {
		t.Fatalf("dispatch the follow-up: %v", err)
	}
	if !inRemindedWindow {
		seedSubTaskStart(ctx, t, rig, sessionID, "msg-start-f", "subtask-f", review.CounterReviewerAgentName, 1)
		seedSubTaskFinish(ctx, t, rig, sessionID, "msg-finish-f", "subtask-f", "completed", 1)
	}
	reminded, err = rig.turns.Get(ctx, reminded.ID)
	if err != nil {
		t.Fatal(err)
	}
	return reminded, followUp
}

// TestPostReviewVerdict_FollowUp_AttributedToTheRemindedReview: the
// follow-up's verdict carries the reminded attempt's id, head and creation
// time, its evidence lands on the reminded turn, and its counter-review is
// corroborated from the reminded turn's sub-tasks only -- a sub-task in
// the follow-up's own window corroborates nothing.
func TestPostReviewVerdict_FollowUp_AttributedToTheRemindedReview(t *testing.T) {
	for _, tc := range []struct {
		name          string
		inReminded    bool
		wantShippable restdtos.PostReviewVerdictResponseShippable
	}{
		{"sub-tasks in the reminded turn's window", true, restdtos.PostReviewVerdictResponseShippableAuto},
		{"sub-tasks in the follow-up's window", false, restdtos.PostReviewVerdictResponseShippableNeedsHuman},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			session := setupReviewSessionWithSandbox(ctx, t, rig, "acme/verdict-reminder", 90)
			reminded, followUp := seedRemindedReview(ctx, t, rig, session.ID, "sha-reminded", true, tc.inReminded)

			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", followUpMessageID, deepPathVerdictRequestJSON("done"))
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if resp.Shippable != tc.wantShippable {
				t.Errorf("Shippable = %q, want %q", resp.Shippable, tc.wantShippable)
			}

			var attempt pgtype.UUID
			var head string
			if err := rig.pool.QueryRow(ctx, `SELECT attempt_id, head_sha FROM review_verdicts WHERE session_id = $1`, session.ID).Scan(&attempt, &head); err != nil {
				t.Fatalf("read the verdict: %v", err)
			}
			if attempt != reminded.ID || head != "sha-reminded" {
				t.Errorf("verdict attempt %s head %q, want the reminded attempt %s at sha-reminded", attempt.String(), head, reminded.ID.String())
			}
			var payloadText string
			if err := rig.pool.QueryRow(ctx, `SELECT payload::text FROM outbox WHERE session_id = $1 AND kind = $2`, session.ID, string(ports.NotificationKindGitHubReviewCheck)).Scan(&payloadText); err != nil {
				t.Fatalf("read the review check: %v", err)
			}
			var check ports.ReviewCheckPayload
			if err := json.Unmarshal([]byte(payloadText), &check); err != nil {
				t.Fatal(err)
			}
			if check.AttemptID != reminded.ID.String() || !check.AttemptCreatedAt.Equal(reminded.CreatedAt.Time) || check.HeadSHA != "sha-reminded" {
				t.Errorf("check attempt %s created %v head %q, want the reminded attempt's", check.AttemptID, check.AttemptCreatedAt, check.HeadSHA)
			}
			gotReminded, err := rig.turns.Get(ctx, reminded.ID)
			if err != nil {
				t.Fatal(err)
			}
			gotFollowUp, err := rig.turns.Get(ctx, followUp.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !gotReminded.VerdictPostedAt.Valid || gotFollowUp.VerdictPostedAt.Valid {
				t.Errorf("verdict evidence on reminded %v, follow-up %v; want the reminded turn's only", gotReminded.VerdictPostedAt.Valid, gotFollowUp.VerdictPostedAt.Valid)
			}
		})
	}
}

// TestPostReviewVerdict_FollowUp_ValidatedAtTheRemindedDepth: a deep
// review's follow-up that posts a light payload is refused, as the deep
// review itself would be.
func TestPostReviewVerdict_FollowUp_ValidatedAtTheRemindedDepth(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	session := setupReviewSessionWithSandbox(ctx, t, rig, "acme/verdict-reminder-depth", 91)
	seedRemindedReview(ctx, t, rig, session.ID, "sha-deep", true, true)

	status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", followUpMessageID, validVerdictRequestJSON())
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d: a light payload for a deep review is refused", status, http.StatusBadRequest)
	}
}

// TestPostReviewVerdict_FollowUp_RemindingAnotherSessionsTurn_Forbidden: a
// follow-up whose reminded turn is not one of the session's attributes
// nothing.
func TestPostReviewVerdict_FollowUp_RemindingAnotherSessionsTurn_Forbidden(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	session := setupReviewSessionWithSandbox(ctx, t, rig, "acme/verdict-reminder-foreign", 92)
	other := setupReviewSessionWithSandbox(ctx, t, rig, "acme/verdict-reminder-other", 93)
	_, followUp := seedRemindedReview(ctx, t, rig, session.ID, "sha-foreign", false, true)
	foreign, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: other.ID, Status: sqlcgen.TurnStatusCompleted, IsReviewAttempt: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET reminder_of = $2 WHERE id = $1`, followUp.ID, foreign.ID); err != nil {
		t.Fatal(err)
	}
	status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", followUpMessageID, validVerdictRequestJSON())
	if status != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", status, http.StatusForbidden)
	}
	if n := countVerdictRows(ctx, t, rig, session.ID); n != 0 {
		t.Errorf("verdict rows = %d, want 0", n)
	}
}

// TestPostReviewVerdict_LateVerdict_RecordedAsData: a verdict posted after
// its turn was failed for the missing verdict is recorded and stamped; the
// turn stays failed, its missing artifact unchanged.
func TestPostReviewVerdict_LateVerdict_RecordedAsData(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	session := setupReviewSessionWithSandbox(ctx, t, rig, "acme/verdict-late", 94)
	head := "sha-late"
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &head, IsReviewAttempt: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET missing_artifact = 'verdict', status = 'failed', dispatched_message_id = $2 WHERE id = $1`, created.ID, remindedMessageID); err != nil {
		t.Fatal(err)
	}
	status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", remindedMessageID, validVerdictRequestJSON())
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	got, err := rig.turns.Get(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != sqlcgen.TurnStatusFailed || got.MissingArtifact == nil || *got.MissingArtifact != "verdict" || !got.VerdictPostedAt.Valid {
		t.Errorf("turn %s missing %v stamped %v, want failed, missing verdict, stamped", got.Status, got.MissingArtifact, got.VerdictPostedAt.Valid)
	}
	if n := countVerdictRows(ctx, t, rig, session.ID); n != 1 {
		t.Errorf("verdict rows = %d, want 1", n)
	}
}

func countVerdictRows(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM review_verdicts WHERE session_id = $1`, sessionID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestPostReviewVerdict_FollowUp_SeverityRubricIsTheRemindedReviews proves
// where a follow-up's findings take their severity-rubric version (§26.1):
// the follow-up's own prompt always carries the rubric, but the severities
// were fixed by the reminded review, so the lower of the two prompts'
// versions is recorded, and 0 when either prompt is not stored. A low
// finding a review rendered before the rubric rated keeps blocking; one a
// rubric-rated review rated is optional.
func TestPostReviewVerdict_FollowUp_SeverityRubricIsTheRemindedReviews(t *testing.T) {
	current := review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{})
	before := "Review this pull request. (an instruction rendered before the severity rubric)"
	for i, tc := range []struct {
		name           string
		remindedPrompt *string
		followUpPrompt *string
		wantRubric     int32
		wantShippable  restdtos.PostReviewVerdictResponseShippable
	}{
		{"reminded review rendered before the rubric", &before, ptrString(review.RenderVerdictReminderPrompt(false)), 0, restdtos.PostReviewVerdictResponseShippableNeedsHuman},
		{"reminded review rendered with the rubric", &current, ptrString(review.RenderVerdictReminderPrompt(false)), int32(review.SeverityRubricVersion), restdtos.PostReviewVerdictResponseShippableAuto},
		{"reminded review's prompt not stored", nil, ptrString(review.RenderVerdictReminderPrompt(false)), 0, restdtos.PostReviewVerdictResponseShippableNeedsHuman},
		{"follow-up's prompt not stored", &current, nil, 0, restdtos.PostReviewVerdictResponseShippableNeedsHuman},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repoFullName := "acme/verdict-reminder-rubric"
			prNumber := int32(91 + i)
			session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, prNumber)
			reminded, followUp := seedRemindedReview(ctx, t, rig, session.ID, "sha-reminded-rubric", false, true)
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET prompt = $2 WHERE id = $1`, reminded.ID, tc.remindedPrompt); err != nil {
				t.Fatalf("store the reminded review's prompt: %v", err)
			}
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET prompt = $2 WHERE id = $1`, followUp.ID, tc.followUpPrompt); err != nil {
				t.Fatalf("store the follow-up's prompt: %v", err)
			}

			body := openFindingsVerdictJSON("low", "["+findingJSON("low", "internal/queue/queue.go", "Name the shutdown timeout.")+"]", "")
			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", followUpMessageID, body)
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if resp.Shippable != tc.wantShippable {
				t.Errorf("Shippable = %q, want %q", resp.Shippable, tc.wantShippable)
			}
			var rubric int32
			if err := rig.pool.QueryRow(ctx, `SELECT severity_rubric FROM review_findings WHERE repo_full_name = $1 AND pr_number = $2`, repoFullName, prNumber).Scan(&rubric); err != nil {
				t.Fatalf("read the finding: %v", err)
			}
			if rubric != tc.wantRubric {
				t.Errorf("severity_rubric = %d, want %d", rubric, tc.wantRubric)
			}
		})
	}
}

// ptrString returns a pointer to s.
func ptrString(s string) *string { return &s }

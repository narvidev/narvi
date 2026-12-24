//go:build integration

package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// TestPostReviewVerdict_KindIsItsTurnsMode pins that a verdict's kind is
// read off the mode its turn recorded, and for a follow-up off the turn it
// reminds; a turn with no mode is whole when it is a review attempt an
// earlier binary inserted, and narrowed otherwise.
func TestPostReviewVerdict_KindIsItsTurnsMode(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	for i, tc := range []struct {
		name     string
		mode     turn.ReviewMode
		attempt  bool
		reminder bool
		want     string
	}{
		{"a whole review", turn.ReviewModeWhole, true, false, "whole"},
		{"a narrowed request", turn.ReviewModeNarrowed, false, false, "narrowed"},
		{"a delta review", turn.ReviewModeDelta, false, false, "delta"},
		{"an earlier binary's review attempt", "", true, false, "whole"},
		{"a turn no review was asked of", "", false, false, "narrowed"},
		{"a mode this release does not know", "partial", false, false, "unknown"},
		{"a reminder of a whole review", turn.ReviewModeWhole, true, true, "whole"},
		{"a reminder of an earlier binary's review", "", true, true, "whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const repo = "acme/verdict-kind"
			pr, head, messageID := int32(2300+i), "sha-kind", "kind-message"
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
			params := sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &head, IsReviewAttempt: tc.attempt}
			if mode := string(tc.mode); mode != "" {
				params.ReviewMode = &mode
			}
			posting, err := rig.turns.Create(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			if tc.reminder {
				if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = 'completed', completed_at = now() WHERE id = $1`, posting.ID); err != nil {
					t.Fatal(err)
				}
				if posting, err = rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusProcessing, ReminderOf: posting.ID}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: posting.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedMessageID: &messageID}); err != nil {
				t.Fatal(err)
			}
			if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, openFindingsVerdictJSON("low", "", "")); status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if got := readVerdictRows(ctx, t, rig, repo, pr); len(got) != 1 || got[0].Kind != tc.want {
				t.Errorf("the verdicts are %+v, want one of kind %s", got, tc.want)
			}
		})
	}
}

// TestReviewReadout_FollowsTheWholeReview: once a pull request has a whole
// review, a question answered after it, by a verdict of the opposite class,
// changes neither the review's readout nor its history, nor the verdict the
// inbox, the merge and the acceptance read. The question's finding stays
// open all the same.
func TestReviewReadout_FollowsTheWholeReview(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/whole-then-asked", int32(2320)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	_, token := createUserWithRole(ctx, t, rig, sqlcgen.UserRoleMaintainer)
	post := func(head, messageID string, whole bool, findings string) {
		t.Helper()
		seedRefoundTurn(ctx, t, rig, session.ID, head, messageID, whole)
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, openFindingsVerdictJSON("low", findings, "")); status != http.StatusCreated {
			t.Fatalf("post at %s: status %d", head, status)
		}
	}
	post("sha-reviewed", "reviewed", true, "")
	post("sha-asked", "asked", false, "["+findingJSON("high", "internal/pay/transfer.go", "Transfers twice on a retry.")+"]")

	var readout restdtos.ReviewReadout
	if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+session.ID.String()+"/review", nil, &readout, token); status != http.StatusOK {
		t.Fatalf("readout: status %d", status)
	}
	if v := readout.LatestVerdict; v == nil || v.HeadSha != "sha-reviewed" || len(readout.History) != 1 {
		t.Errorf("the readout shows %+v with %d verdicts of history, want the whole review alone", v, len(readout.History))
	}
	latest, ok, err := appreviewverdict.GetLatest(ctx, appreviewverdict.Deps{ReviewVerdicts: narvipg.NewReviewVerdictStore(rig.pool)}, repo, pr)
	if err != nil || !ok || latest.HeadSHA != "sha-reviewed" || latest.Verdict.Shippable != review.ShippableAuto {
		t.Errorf("the latest verdict is %s's, %s (%v), want the whole review's, auto", latest.HeadSHA, latest.Verdict.Shippable, err)
	}
	if tally, err := appreviewverdict.CountOpenFindings(ctx, narvipg.NewReviewFindingStore(rig.pool), repo, pr); err != nil || tally.Blocking() != 1 {
		t.Errorf("%d findings hold the pull request (%v), want the question's", tally.Blocking(), err)
	}
}

// TestCreateTurn_RecordsNoReviewMode: a prompt typed in a pull request's
// review session asks for no review, so its turn records no mode.
func TestCreateTurn_RecordsNoReviewMode(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	owner, token := rig.createAuthenticatedUser(ctx, t)
	session := rig.createOwnedGitHubReviewSession(ctx, t, owner.ID, "acme/typed", 2310)
	if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/turns", []byte(`{"prompt":"what does finding 2 mean?","modelId":null,"effort":null,"planMode":false}`), nil, token); status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	var mode pgtype.Text
	if err := rig.pool.QueryRow(ctx, `SELECT review_mode FROM turns WHERE session_id = $1`, session.ID).Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode.Valid {
		t.Errorf("the turn records the mode %q, want none", mode.String)
	}
}

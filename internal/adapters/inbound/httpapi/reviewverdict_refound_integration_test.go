//go:build integration

// Integration tests for §22.1.2's amendment at the verdict endpoint
// (reviewverdict.go), against real Postgres: a finding whose suggested fix
// was applied, then reverted, blocks again once a verdict restates it.
package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// refoundVerdictJSON is the verdict setupFindingWithSuggestedFix posts,
// restating its finding when restate is true and reporting no finding
// otherwise.
func refoundVerdictJSON(restate bool) string {
	findings := ""
	if restate {
		findings = `"findings":[{"source":"primary","severity":"low","filePath":"internal/foo/bar.go","description":"Stale comment.","suggestedFix":"--- a/internal/foo/bar.go\n+++ b/internal/foo/bar.go\n@@ -1,2 +1,2 @@\n package foo\n-// old comment\n+// new comment\n"}],`
	}
	return `{"riskLevel":"low","premise":"ok","blastRadius":[],"filesChanged":1,"testsCoverage":"insufficient","docsDrift":"none","proposedShippable":"auto","summary":"s",` + findings + `"digest":{"summary":"Fixes a stale comment.","descriptionAdequacy":"ok","adequacyExplanation":"Accurate."},"factCheck":"done","factCheckKilled":0}`
}

// seedRefoundTurn seeds the processing turn the re-review's verdict is
// attributed to, at headSHA, dispatched under messageID, after ending the
// earlier one: a review attempt (a push re-review, a re-trigger) when
// attempt is true, a follow-up mention's turn otherwise.
func seedRefoundTurn(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, headSHA, messageID string, attempt bool) {
	t.Helper()
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = 'completed', completed_at = now() WHERE session_id = $1 AND status = 'processing'`, sessionID); err != nil {
		t.Fatalf("end the earlier turn: %v", err)
	}
	verdictContext, err := json.Marshal(reviewverdict.Context{BaseRef: "main", BaseSHA: "base-" + headSHA, PolicyVersion: autoapproval.CurrentPolicyVersion})
	if err != nil {
		t.Fatalf("marshal review context: %v", err)
	}
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &headSHA, ReviewVerdictContext: verdictContext, IsReviewAttempt: attempt})
	if err != nil {
		t.Fatalf("seed the re-review turn: %v", err)
	}
	if _, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedMessageID: &messageID}); err != nil {
		t.Fatalf("dispatch the re-review turn: %v", err)
	}
}

// TestPostReviewVerdict_RestatedAfterAppliedSuggestionBlocksAgain is the
// row's exit at the endpoint (§22.1.2's amendment): a maintainer applies a
// finding's suggestion through apply-suggestion (fix_applied), the fix is
// reverted, and a re-review at the new head restates the finding. The
// finding is open again with that head recorded, the verdict is
// needs_human with it among its blockers and its comment no longer marks
// it as fixed, and the live tally the inbox, the Merge click and the
// worker read counts it. A whole re-review (a review attempt), a follow-up
// mention's turn, which the endpoint cannot tell from a whole one, and a
// verdict delivered in shadow all reopen it; a re-review that does not
// restate it leaves it fixed.
func TestPostReviewVerdict_RestatedAfterAppliedSuggestionBlocksAgain(t *testing.T) {
	const head = "sha-after-revert"
	for i, tc := range []struct {
		name       string
		attempt    bool
		shadow     bool
		restate    bool
		wantStatus reviewpost.FindingStatus
	}{
		{"a review attempt restates it", true, false, true, reviewpost.FindingStatusOpen},
		{"a follow-up mention's turn restates it", false, false, true, reviewpost.FindingStatusOpen},
		{"a verdict delivered in shadow restates it", true, true, true, reviewpost.FindingStatusOpen},
		{"a re-review that does not restate it", true, false, false, reviewpost.FindingStatusFixApplied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &applySuggestionFakeSourceControl{content: "package foo\n// old comment\n", sha: "blob-sha-1", exists: true}
			rig := newTestRig(t, func(r *testRig) { r.sourceControl = fake })
			ctx := context.Background()
			repoFullName := "acme/refound-" + string(rune('a'+i))
			const prNumber = 70
			session, hash := setupFindingWithSuggestedFix(ctx, t, rig, repoFullName, prNumber)

			_, maintainerToken := createMaintainerWithGitHubToken(ctx, t, rig, "acting-maintainer-token")
			var applied restdtos.ApplySuggestionResponse
			if status := rig.doJSON(t, http.MethodPost, "/api/sessions/"+session.ID.String()+"/review/findings/"+hash+"/apply-suggestion", nil, &applied, maintainerToken); status != http.StatusOK || !applied.Applied {
				t.Fatalf("apply the suggestion: status %d, applied %v", status, applied.Applied)
			}
			findings := narvipg.NewReviewFindingStore(rig.pool)
			if row, err := findings.Get(ctx, repoFullName, prNumber, hash); err != nil || row.Status != string(reviewpost.FindingStatusFixApplied) {
				t.Fatalf("after apply-suggestion, status %q (%v), want fix_applied", row.Status, err)
			}

			// The fix is reverted on the branch; the push is re-reviewed.
			if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, !tc.shadow); err != nil {
				t.Fatalf("set the repository's egress live = %v: %v", !tc.shadow, err)
			}
			seedRefoundTurn(ctx, t, rig, session.ID, head, "re-review", tc.attempt)
			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "re-review", refoundVerdictJSON(tc.restate))
			if status != http.StatusCreated {
				t.Fatalf("re-review: status %d, want 201", status)
			}
			var raw []byte
			var suppressed bool
			if err := rig.pool.QueryRow(ctx, `SELECT payload, suppressed_in_shadow FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY created_at DESC LIMIT 1`, session.ID, string(ports.NotificationKindGitHubVerdict)).Scan(&raw, &suppressed); err != nil {
				t.Fatalf("read the re-review's verdict outbox row: %v", err)
			}
			if suppressed != tc.shadow {
				t.Fatalf("the re-review's delivery suppressed = %v, want %v", suppressed, tc.shadow)
			}

			row, err := findings.Get(ctx, repoFullName, prNumber, hash)
			if err != nil {
				t.Fatalf("get the finding: %v", err)
			}
			if row.Status != string(tc.wantStatus) {
				t.Errorf("status = %q, want %q", row.Status, tc.wantStatus)
			}
			tally, err := appreviewverdict.CountOpenFindings(ctx, findings, repoFullName, prNumber)
			if err != nil {
				t.Fatalf("count the open findings: %v", err)
			}
			var payload githubapi.VerdictPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("unmarshal the verdict payload: %v", err)
			}
			body := payload.Body
			if !tc.restate {
				if row.LastSeenHeadSha != nil {
					t.Errorf("last_seen_head_sha = %q, want the first publication's, which recorded none", *row.LastSeenHeadSha)
				}
				if tally.Blocking() != 0 {
					t.Errorf("live tally blocking = %d, want 0: silence reopens nothing", tally.Blocking())
				}
				return
			}
			if row.LastSeenHeadSha == nil || *row.LastSeenHeadSha != head {
				t.Errorf("last_seen_head_sha = %v, want %q", row.LastSeenHeadSha, head)
			}
			if tally.Blocking() != 1 || tally.Open.Low != 1 {
				t.Errorf("live tally = %+v, want the restated low finding blocking", tally.Open)
			}
			if resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
				t.Errorf("Shippable = %q, want needs_human", resp.Shippable)
			}
			if strings.Contains(body, "its suggested fix was applied") || !strings.Contains(body, "open findings `1 low`") {
				t.Errorf("the comment does not count the restated finding as open:\n%s", body)
			}
		})
	}
}

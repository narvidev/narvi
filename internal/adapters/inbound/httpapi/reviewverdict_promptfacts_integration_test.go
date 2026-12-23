//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// TestPostReviewVerdict_ReadsTheRecordedPromptFacts posts the same verdicts
// to a turn that stores its prompt and to one that stores only what its
// dispatch recorded (turns.review_prompt_facts): both refuse a medium
// finding with no class and a low one with no source, and both publish a low
// one under the current rubric, so it does not block. A turn with neither
// refuses nothing and publishes that low finding under no rubric, which
// blocks: the record is what carries all three.
func TestPostReviewVerdict_ReadsTheRecordedPromptFacts(t *testing.T) {
	recorded, err := json.Marshal(review.ReadPromptFacts(review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{})))
	if err != nil {
		t.Fatal(err)
	}
	unclassed := `[{"severity": "medium", "filePath": "internal/queue/queue.go", "description": "Drops a message on shutdown.", "source": "primary", "repairScope": "local"}]`
	low := `[{"severity": "low", "filePath": "internal/util/name.go", "description": "Name the shutdown timeout.", "source": "primary"}]`
	unsourced := `[{"severity": "low", "filePath": "internal/util/name.go", "description": "Name the drain timeout."}]`
	for i, tc := range []struct {
		name         string
		set          string // SQL for the turn's two columns
		wantRefusals bool
		wantRubric   int
		wantStanding reviewpost.Standing
	}{
		{"the prompt is stored", "prompt = prompt", true, review.SeverityRubricVersion, reviewpost.StandingOptional},
		{"only the record is", "prompt = NULL, review_prompt_facts = '" + string(recorded) + "'", true, review.SeverityRubricVersion, reviewpost.StandingOptional},
		{"neither is", "prompt = NULL", false, 0, reviewpost.StandingBlocking},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repo := fmt.Sprintf("acme/prompt-facts-%d", i)
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, int32(2770+i))
			seedRubricHeadTurn(ctx, t, rig, session.ID, "sha-prompt-facts")
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET `+tc.set+` WHERE session_id = $1`, session.ID); err != nil {
				t.Fatal(err)
			}
			post := func(findings string) (int, string) {
				return postReviewVerdictRaw(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", findings, ""))
			}

			if status, raw := post(low); status != http.StatusCreated {
				t.Fatalf("the low finding: status %d, want %d: %s", status, http.StatusCreated, raw)
			}
			stored := reviewpost.StoredFinding{Status: reviewpost.FindingStatusOpen, Severity: review.RiskLevelLow}
			if err := rig.pool.QueryRow(ctx, `SELECT severity_rubric, rubric_blocking FROM review_findings WHERE repo_full_name = $1`, repo).Scan(&stored.SeverityRubric, &stored.RubricBlocking); err != nil {
				t.Fatal(err)
			}
			if standing := stored.Standing(); stored.SeverityRubric != tc.wantRubric || standing != tc.wantStanding {
				t.Errorf("the low finding is stored under rubric %d and reads %s; want %d, %s", stored.SeverityRubric, standing, tc.wantRubric, tc.wantStanding)
			}

			for field, findings := range map[string]string{"defectClass": unclassed, "source": unsourced} {
				status, raw := post(findings)
				if refused := status == http.StatusBadRequest && strings.Contains(raw, field); refused != tc.wantRefusals {
					t.Errorf("a finding with no %s: status %d (%s), refused for it %v; want %v", field, status, raw, refused, tc.wantRefusals)
				}
			}
		})
	}
}

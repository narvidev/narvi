//go:build integration

package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
)

// This file pins §26.1 item 1's header at the verdict endpoint and the
// readout: the why-line and the blockers the posted comment shows beside
// the class are stored with the verdict, from the same values the comment
// renders, and GET /api/sessions/{id}/review serves them; a verdict stored
// before the columns existed serves both as null.

// readoutHeaderWhyLine is the why-line every verdict in this file posts.
const readoutHeaderWhyLine = "Coverage is thin: the new retry path has no test of its own."

// readoutHeaderVerdictJSON is openFindingsVerdictJSON at riskLevel low with
// coverage, carrying findings and readoutHeaderWhyLine as its summary.
func readoutHeaderVerdictJSON(coverage, findings string) string {
	body := openFindingsVerdictJSON("low", findings, "")
	body = strings.Replace(body, `"testsCoverage": "adequate"`, `"testsCoverage": "`+coverage+`"`, 1)
	return strings.Replace(body, `"summary": "Looks good overall, one minor nit below."`, `"summary": `+jsonString("  "+readoutHeaderWhyLine+"\n"), 1)
}

// readoutLatestVerdictRaw is GET /api/sessions/{id}/review's latestVerdict,
// decoded twice: as the DTO, and as raw members, so a null is told apart
// from an absent key or an empty list.
func readoutLatestVerdictRaw(ctx context.Context, t *testing.T, rig testRig, sessionID string) (restdtos.ReviewReadoutVerdict, map[string]json.RawMessage) {
	t.Helper()
	_, token := rig.createAuthenticatedUser(ctx, t)
	var readout struct {
		LatestVerdict json.RawMessage `json:"latestVerdict"`
	}
	if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+sessionID+"/review", nil, &readout, token); status != http.StatusOK {
		t.Fatalf("readout status = %d, want %d", status, http.StatusOK)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(readout.LatestVerdict, &members); err != nil || members == nil {
		t.Fatalf("latestVerdict = %s, want an object: %v", readout.LatestVerdict, err)
	}
	var verdict restdtos.ReviewReadoutVerdict
	if err := json.Unmarshal(readout.LatestVerdict, &verdict); err != nil {
		t.Fatalf("decode latestVerdict: %v", err)
	}
	return verdict, members
}

// commentBlockerLines are the blocker lines of a posted comment: the nested
// bullets under its Shippable line, the only lines it indents by four.
func commentBlockerLines(body string) []string {
	var lines []string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "    - ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// TestReadoutHeader_StoredAsTheCommentRendersIt is the exit criterion at
// the server: a verdict held above auto by a coverage gap serves its
// why-line and the coverage gap, as its posted comment shows them; with an
// open finding too, both blockers, in the comment's order; an auto verdict
// serves its why-line and an empty list; and one stored before the columns
// serves both as null.
func TestReadoutHeader_StoredAsTheCommentRendersIt(t *testing.T) {
	for i, tc := range []struct {
		name         string
		coverage     string
		findings     string
		beforeColumn bool
		wantClass    restdtos.ReviewReadoutVerdictShippable
		wantBlockers []restdtos.ShippableBlocker // nil: null on the wire
		wantComment  []string                    // the comment's blocker lines
	}{
		{
			name: "held above auto by a coverage gap", coverage: "insufficient", wantClass: restdtos.ReviewReadoutVerdictShippableNeedsHuman,
			wantBlockers: []restdtos.ShippableBlocker{{Input: "tests_coverage", Value: "insufficient", Level: "needs_human"}},
			wantComment:  []string{"    - test coverage `insufficient` (needs_human)"},
		},
		{
			name: "a coverage gap and an open finding", coverage: "insufficient", findings: "[" + findingJSON("high", "internal/retry/retry.go", "Retries a non-idempotent write.") + "]", wantClass: restdtos.ReviewReadoutVerdictShippableNeedsHuman,
			wantBlockers: []restdtos.ShippableBlocker{{Input: "tests_coverage", Value: "insufficient", Level: "needs_human"}, {Input: "open_findings", Value: "1 high", Level: "needs_human"}},
			wantComment:  []string{"    - test coverage `insufficient` (needs_human)", "    - open findings `1 high` (needs_human)"},
		},
		{
			name: "auto", coverage: "adequate", wantClass: restdtos.ReviewReadoutVerdictShippableAuto,
			wantBlockers: []restdtos.ShippableBlocker{},
		},
		{
			name: "stored before the columns", coverage: "insufficient", beforeColumn: true, wantClass: restdtos.ReviewReadoutVerdictShippableNeedsHuman,
			wantComment: []string{"    - test coverage `insufficient` (needs_human)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repoFullName := fmt.Sprintf("acme/readout-header-%d", i)
			session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, int32(297+i))
			seedHeadTurn(ctx, t, rig, session.ID, fmt.Sprintf("sha-readout-header-%d", i), autoapproval.CurrentPolicyVersion)

			status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, readoutHeaderVerdictJSON(tc.coverage, tc.findings))
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			body := verdictOutboxBody(ctx, t, rig, session.ID)
			if !strings.Contains(body, "\n"+readoutHeaderWhyLine+"\n") {
				t.Errorf("the posted comment lacks the why-line %q:\n%s", readoutHeaderWhyLine, body)
			}
			if got := commentBlockerLines(body); strings.Join(got, "\n") != strings.Join(tc.wantComment, "\n") {
				t.Errorf("the posted comment's blocker lines = %q, want %q:\n%s", got, tc.wantComment, body)
			}

			if tc.beforeColumn {
				// What a verdict stored before migrations/000203, or by the
				// previous binary during the rollout, holds.
				if _, err := rig.pool.Exec(ctx, `UPDATE review_verdicts SET why_line = NULL, shippable_blockers = NULL WHERE session_id = $1`, session.ID); err != nil {
					t.Fatal(err)
				}
			}

			verdict, members := readoutLatestVerdictRaw(ctx, t, rig, session.ID.String())
			if verdict.Shippable != tc.wantClass {
				t.Errorf("shippable = %q, want %q", verdict.Shippable, tc.wantClass)
			}
			if tc.beforeColumn {
				for _, key := range []string{"whyLine", "blockers"} {
					if raw, ok := members[key]; !ok || string(raw) != "null" {
						t.Errorf("%s = %s (present %v), want null: a verdict stored before the columns is not recorded", key, raw, ok)
					}
				}
				return
			}
			if verdict.WhyLine == nil || *verdict.WhyLine != readoutHeaderWhyLine {
				t.Errorf("whyLine = %v, want %q, as the comment renders it", verdict.WhyLine, readoutHeaderWhyLine)
			}
			if verdict.Blockers == nil {
				t.Fatalf("blockers = null, want %v; raw %s", tc.wantBlockers, members["blockers"])
			}
			if got := []restdtos.ShippableBlocker(*verdict.Blockers); fmt.Sprint(got) != fmt.Sprint(tc.wantBlockers) {
				t.Errorf("blockers = %v, want %v", got, tc.wantBlockers)
			}
			if len(tc.wantBlockers) == 0 && string(members["blockers"]) != "[]" {
				t.Errorf("blockers = %s, want [] for an auto verdict", members["blockers"])
			}
			if len(*verdict.Blockers) != len(commentBlockerLines(body)) {
				t.Errorf("the readout serves %d blockers, the comment lists %d", len(*verdict.Blockers), len(commentBlockerLines(body)))
			}
		})
	}
}

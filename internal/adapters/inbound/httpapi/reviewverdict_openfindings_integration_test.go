//go:build integration

// Integration tests for §26.1's open-findings amendment at the verdict endpoint (reviewverdict.go),
// against real Postgres: a verdict's class, risk, label and formal review
// follow the pull request's open findings, counted in the verdict's own
// transaction after its findings are upserted.
package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	appreviewverdict "github.com/narvidev/narvi/internal/app/reviewverdict"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
)

// openFindingsVerdictJSON is validVerdictRequestJSON at riskLevel risk,
// carrying findings (a JSON array, "" for none) and, when non-empty,
// contested points in the digest.
func openFindingsVerdictJSON(risk, findings, contested string) string {
	body := strings.Replace(validVerdictRequestJSON(), `"riskLevel": "low"`, `"riskLevel": "`+risk+`"`, 1)
	if findings != "" {
		body = strings.Replace(body, `"factCheck": "done",`, `"findings": `+findings+`,
		"factCheck": "done",`, 1)
	}
	if contested != "" {
		body = strings.Replace(body, `"adequacyExplanation": "The PR body accurately describes the retry helper this diff adds."`,
			`"adequacyExplanation": "The PR body accurately describes the retry helper this diff adds.",
			"contestedPoints": `+jsonString(contested), 1)
	}
	return body
}

// jsonString is s as a JSON string literal.
func jsonString(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// findingJSON is one primary finding at severity on path, as the reviewer
// posts it.
func findingJSON(severity, path, description string) string {
	return `{"severity": "` + severity + `", "filePath": "` + path + `", "description": ` + jsonString(description) + `, "source": "primary"}`
}

// classedFindingJSON is findingJSON naming a defect class and a repair
// scope (§26.1), as a reviewer whose turn's prompt carried the class list
// posts a medium or high finding.
func classedFindingJSON(severity, path, description string) string {
	return strings.TrimSuffix(findingJSON(severity, path, description), "}") + `, "defectClass": "error_path", "repairScope": "local"}`
}

// seedHeadTurn seeds the processing turn a verdict is attributed to, with a
// head sha (so the review_verdicts row and the review-check outbox row are
// written) and a review context stamped at policyVersion.
func seedHeadTurn(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, headSHA string, policyVersion int) sqlcgen.Turn {
	t.Helper()
	verdictContext, err := json.Marshal(reviewverdict.Context{BaseRef: "main", BaseSHA: "base-" + headSHA, PolicyVersion: policyVersion})
	if err != nil {
		t.Fatalf("marshal review context: %v", err)
	}
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &headSHA, ReviewVerdictContext: verdictContext, IsReviewAttempt: true})
	if err != nil {
		t.Fatalf("seed processing turn: %v", err)
	}
	messageID := testDispatchMessageID
	updated, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedMessageID: &messageID})
	if err != nil {
		t.Fatalf("stamp dispatched_message_id: %v", err)
	}
	return updated
}

// verdictOutboxPayload is the github_verdict outbox payload this session's
// one verdict enqueued.
func verdictOutboxPayload(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID) githubapi.VerdictPayload {
	t.Helper()
	var raw []byte
	if err := rig.pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY id DESC LIMIT 1`, sessionID, string(ports.NotificationKindGitHubVerdict)).Scan(&raw); err != nil {
		t.Fatalf("query verdict outbox row: %v", err)
	}
	var payload githubapi.VerdictPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal verdict outbox payload: %v", err)
	}
	return payload
}

// latestVerdictRisks reads the latest review_verdicts row's risk_level and
// reported_risk_level for repo#pr.
func latestVerdictRisks(ctx context.Context, t *testing.T, rig testRig, repoFullName string, prNumber int32) (risk string, reported *string, shippable string, policyVersion int32) {
	t.Helper()
	if err := rig.pool.QueryRow(ctx, `SELECT risk_level, reported_risk_level, shippable, policy_version FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY created_at DESC LIMIT 1`, repoFullName, prNumber).
		Scan(&risk, &reported, &shippable, &policyVersion); err != nil {
		t.Fatalf("query review_verdicts row: %v", err)
	}
	return risk, reported, shippable, policyVersion
}

// TestPostReviewVerdict_LowVerdictWithOpenHighFinding is the open-findings
// exit criterion at the endpoint: a verdict rated low that reports one new high
// finding is needs_human with that finding as its blocker, its label is
// review:high-risk in the response and in the outbox payload the label sync
// reads, its formal review is a COMMENT -- REQUEST_CHANGES for a repository
// with blockOnHighRisk on -- and its row stores the derived risk with the
// reported one beside it. The finding is new, so this also proves the
// count is read after the upsert.
func TestPostReviewVerdict_LowVerdictWithOpenHighFinding(t *testing.T) {
	for _, tc := range []struct {
		name            string
		blockOnHighRisk bool
		wantEvent       restdtos.PostReviewVerdictResponseFormalReviewEvent
	}{
		{"blockOnHighRisk off", false, restdtos.PostReviewVerdictResponseFormalReviewEventCOMMENT},
		{"blockOnHighRisk on", true, restdtos.PostReviewVerdictResponseFormalReviewEventREQUESTCHANGES},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repoFullName := "acme/open-high-finding"
			session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, 233)
			if tc.blockOnHighRisk {
				if _, err := rig.repoSettings.Upsert(ctx, repoFullName, true, false); err != nil {
					t.Fatalf("upsert repo settings: %v", err)
				}
			}
			seedHeadTurn(ctx, t, rig, session.ID, "sha-open-high", autoapproval.CurrentPolicyVersion)

			body := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/retry/retry.go", "Retries a non-idempotent write.")+"]", "")
			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, body)
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
				t.Errorf("Shippable = %q, want needs_human", resp.Shippable)
			}
			if resp.SyncedLabel != reviewpost.LabelHighRisk {
				t.Errorf("SyncedLabel = %q, want %q", resp.SyncedLabel, reviewpost.LabelHighRisk)
			}
			if resp.FormalReviewEvent != tc.wantEvent {
				t.Errorf("FormalReviewEvent = %q, want %q", resp.FormalReviewEvent, tc.wantEvent)
			}

			payload := verdictOutboxPayload(ctx, t, rig, session.ID)
			if payload.RiskLevel != string(review.RiskLevelHigh) {
				t.Errorf("outbox payload risk_level = %q, want high: the label sync must follow the derived risk", payload.RiskLevel)
			}
			if payload.Event != string(tc.wantEvent) {
				t.Errorf("outbox payload event = %q, want %q", payload.Event, tc.wantEvent)
			}
			for _, want := range []string{
				"- **Risk**: high (reported low by the reviewer; raised by its open findings)\n",
				"    - open findings `1 high` (needs_human)\n",
				"labels synced: `review:high-risk`",
			} {
				if !strings.Contains(payload.Body, want) {
					t.Errorf("posted body missing %q:\n%s", want, payload.Body)
				}
			}

			risk, reported, shippable, _ := latestVerdictRisks(ctx, t, rig, repoFullName, 233)
			if risk != "high" || reported == nil || *reported != "low" || shippable != "needs_human" {
				t.Errorf("review_verdicts row = risk_level %q, reported_risk_level %v, shippable %q; want high, low, needs_human", risk, reported, shippable)
			}
		})
	}
}

// TestPostReviewVerdict_CarriedOverOpenFindingRaisesClass proves a finding
// an earlier verdict reported and that is still open raises a re-review's
// class and risk, though the re-review did not re-report it (it was told
// not to), and the comment lists it.
func TestPostReviewVerdict_CarriedOverOpenFindingRaisesClass(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	repoFullName := "acme/carried-over-finding"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, 234)
	findingsStore := narvipg.NewReviewFindingStore(rig.pool)
	if _, err := findingsStore.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName, PrNumber: 234,
		IdentityHash: reviewpost.ComputeFindingIdentity(nil, "internal/cache/cache.go", "Evicts entries still in use."),
		Severity:     "medium", FilePath: "internal/cache/cache.go", Description: "Evicts entries still in use.",
		LiveReported: true, // an earlier live verdict's finding, so a live comment quotes it
	}); err != nil {
		t.Fatalf("seed an earlier verdict's open finding: %v", err)
	}
	seedHeadTurn(ctx, t, rig, session.ID, "sha-carried-over", autoapproval.CurrentPolicyVersion)

	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "", ""))
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman || resp.SyncedLabel != reviewpost.LabelMediumRisk {
		t.Errorf("Shippable = %q, SyncedLabel = %q; want needs_human, %q", resp.Shippable, resp.SyncedLabel, reviewpost.LabelMediumRisk)
	}
	payload := verdictOutboxPayload(ctx, t, rig, session.ID)
	for _, want := range []string{
		"    - open findings `1 medium` (needs_human)\n",
		"**Still open from earlier reviews (1):**\n\n- [general/medium] `internal/cache/cache.go`: Evicts entries still in use.\n",
	} {
		if !strings.Contains(payload.Body, want) {
			t.Errorf("posted body missing %q:\n%s", want, payload.Body)
		}
	}
	if risk, reported, _, _ := latestVerdictRisks(ctx, t, rig, repoFullName, 234); risk != "medium" || reported == nil || *reported != "low" {
		t.Errorf("review_verdicts row = risk_level %q, reported_risk_level %v; want medium, low", risk, reported)
	}
}

// TestPostReviewVerdict_CoverageOnlyVerdictIsAuto is the coverage half of
// the severity rubric at the endpoint (§26.1): a verdict rated low with
// testsCoverage insufficient whose only findings are coverage findings
// rated low -- one it reports, one an earlier verdict left open -- is auto,
// its risk stays low, the reported one is marked as a test that may help
// and the carried-over one is not listed as still open: a test gap alone
// never holds a pull request.
func TestPostReviewVerdict_CoverageOnlyVerdictIsAuto(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const prNumber = 2341
	repoFullName := "acme/coverage-only"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, prNumber)
	if _, err := rig.repoSettings.Upsert(ctx, repoFullName, true, false); err != nil {
		t.Fatalf("upsert repo settings (blockOnHighRisk on): %v", err)
	}
	coverage := string(reviewpost.SentinelKindCoverage)
	coverageKind := reviewpost.SentinelKindCoverage
	if _, err := narvipg.NewReviewFindingStore(rig.pool).Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName, PrNumber: prNumber,
		IdentityHash: reviewpost.ComputeFindingIdentity(&coverageKind, "internal/cache/cache_test.go", "A test that evicts under load would show the bound."),
		SentinelKind: &coverage, Severity: "low", FilePath: "internal/cache/cache_test.go", Description: "A test that evicts under load would show the bound.",
		LiveReported: true,
	}); err != nil {
		t.Fatalf("seed an earlier verdict's open coverage finding: %v", err)
	}
	seedHeadTurn(ctx, t, rig, session.ID, "sha-coverage-only", autoapproval.CurrentPolicyVersion)

	finding := `{"sentinelKind": "coverage", "severity": "low", "filePath": "internal/retry/retry_test.go", "description": "No test drives the retry bound.", "source": "primary"}`
	body := strings.Replace(openFindingsVerdictJSON("low", "["+finding+"]", ""), `"testsCoverage": "adequate"`, `"testsCoverage": "insufficient"`, 1)
	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, body)
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableAuto || resp.SyncedLabel != reviewpost.LabelLowRisk || resp.FormalReviewEvent != restdtos.PostReviewVerdictResponseFormalReviewEventCOMMENT {
		t.Errorf("Shippable = %q, SyncedLabel = %q, FormalReviewEvent = %q; want auto, %q, COMMENT", resp.Shippable, resp.SyncedLabel, resp.FormalReviewEvent, reviewpost.LabelLowRisk)
	}
	payload := verdictOutboxPayload(ctx, t, rig, session.ID)
	for _, want := range []string{
		"- **Shippable**: auto (server-computed)\n\n",
		"- **Test coverage**: insufficient\n",
		"- [coverage/low] `internal/retry/retry_test.go`: No test drives the retry bound. _(a test that may help; not counted)_\n",
	} {
		if !strings.Contains(payload.Body, want) {
			t.Errorf("posted body missing %q:\n%s", want, payload.Body)
		}
	}
	if strings.Contains(payload.Body, "Still open from earlier reviews") {
		t.Errorf("a carried-over coverage finding was listed as still open:\n%s", payload.Body)
	}
	if risk, _, shippable, _ := latestVerdictRisks(ctx, t, rig, repoFullName, prNumber); risk != "low" || shippable != "auto" {
		t.Errorf("review_verdicts row = risk_level %q, shippable %q; want low, auto", risk, shippable)
	}
}

// TestPostReviewVerdict_HighCoverageFindingStillBlocks is the reproduction
// of the mislabelled-defect case at the endpoint (§26.1, the owner's
// decision after review): the reviewing model chooses the kind, so a
// verdict rated low that reports a real defect as a coverage finding rated
// high is needs_human with that finding as its open-findings blocker, takes
// the high-risk label and stores the derived risk, and its formal review is
// REQUEST_CHANGES for a repository with blockOnHighRisk on -- as on a
// finding of any other kind.
func TestPostReviewVerdict_HighCoverageFindingStillBlocks(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const prNumber = 2342
	repoFullName := "acme/coverage-high"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, prNumber)
	if _, err := rig.repoSettings.Upsert(ctx, repoFullName, true, false); err != nil {
		t.Fatalf("upsert repo settings (blockOnHighRisk on): %v", err)
	}
	seedHeadTurn(ctx, t, rig, session.ID, "sha-coverage-high", autoapproval.CurrentPolicyVersion)

	finding := `{"sentinelKind": "coverage", "severity": "high", "filePath": "internal/retry/retry.go", "description": "The retry loop panics on a nil response.", "source": "primary"}`
	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "["+finding+"]", ""))
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman || resp.SyncedLabel != reviewpost.LabelHighRisk || resp.FormalReviewEvent != restdtos.PostReviewVerdictResponseFormalReviewEventREQUESTCHANGES {
		t.Errorf("Shippable = %q, SyncedLabel = %q, FormalReviewEvent = %q; want needs_human, %q, REQUEST_CHANGES", resp.Shippable, resp.SyncedLabel, resp.FormalReviewEvent, reviewpost.LabelHighRisk)
	}
	payload := verdictOutboxPayload(ctx, t, rig, session.ID)
	for _, want := range []string{
		"    - open findings `1 high` (needs_human)\n",
		"- [coverage/high] `internal/retry/retry.go`: The retry loop panics on a nil response.\n",
	} {
		if !strings.Contains(payload.Body, want) {
			t.Errorf("posted body missing %q:\n%s", want, payload.Body)
		}
	}
	if strings.Contains(payload.Body, "a test that may help") {
		t.Errorf("a coverage finding rated high was marked as a suggestion:\n%s", payload.Body)
	}
	if risk, reported, shippable, _ := latestVerdictRisks(ctx, t, rig, repoFullName, prNumber); risk != "high" || reported == nil || *reported != "low" || shippable != "needs_human" {
		t.Errorf("review_verdicts row = risk_level %q, reported_risk_level %v, shippable %q; want high, low, needs_human", risk, reported, shippable)
	}
}

// seedRubricHeadTurn is seedHeadTurn for a turn whose stored prompt is the
// current review instruction, so it carries the severity rubric
// (review.PromptSeverityRubricVersion reads it back as rubric-rated).
func seedRubricHeadTurn(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, headSHA string) {
	t.Helper()
	turn := seedHeadTurn(ctx, t, rig, sessionID, headSHA, autoapproval.CurrentPolicyVersion)
	prompt := review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{HeadSHA: headSHA})
	if review.PromptSeverityRubricVersion(prompt) != review.SeverityRubricVersion {
		t.Fatal("the current review instruction does not read back as rubric-rated")
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET prompt = $1 WHERE id = $2`, prompt, turn.ID); err != nil {
		t.Fatalf("store the turn's prompt: %v", err)
	}
}

// latestVerdictOutboxBody is the comment body of the github_verdict outbox
// row this session enqueued last. The outbox's id is a random UUID, so a
// session that posts more than one verdict is read by created_at, each post
// committing its own transaction.
func latestVerdictOutboxBody(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID) string {
	t.Helper()
	var raw []byte
	if err := rig.pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY created_at DESC LIMIT 1`, sessionID, string(ports.NotificationKindGitHubVerdict)).Scan(&raw); err != nil {
		t.Fatalf("query the latest verdict outbox row: %v", err)
	}
	var payload githubapi.VerdictPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("unmarshal verdict outbox payload: %v", err)
	}
	return payload.Body
}

// TestPostReviewVerdict_RubricRatedLowIsOptional is the low half of the
// severity rubric at the endpoint (§26.1): a turn whose prompt carried the
// rubric publishes its findings at rubric version 1. A low finding it
// reports is optional: the verdict is auto, the comment marks the finding
// optional and not counted. Re-reported high, the same finding blocks and
// the row records that a rubric-rated publication rated it blocking;
// re-reported low again, it still blocks (sticky). A turn rendered before
// the rubric is TestPostReviewVerdict_ReReportTakesLatestSeverity's: its
// low finding blocks.
func TestPostReviewVerdict_RubricRatedLowIsOptional(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const prNumber = 2343
	repoFullName := "acme/rubric-low"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, prNumber)
	seedRubricHeadTurn(ctx, t, rig, session.ID, "sha-rubric-low")
	hash := reviewpost.ComputeFindingIdentity(nil, "internal/queue/queue.go", "Name the shutdown timeout.")
	post := func(severity string) restdtos.PostReviewVerdictResponse {
		t.Helper()
		body := openFindingsVerdictJSON("low", "["+classedFindingJSON(severity, "internal/queue/queue.go", "Name the shutdown timeout.")+"]", "")
		status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, body)
		if status != http.StatusCreated {
			t.Fatalf("post at %s: status = %d, want %d", severity, status, http.StatusCreated)
		}
		return resp
	}
	stored := func() sqlcgen.ReviewFinding {
		t.Helper()
		row, err := narvipg.NewReviewFindingStore(rig.pool).Get(ctx, repoFullName, prNumber, hash)
		if err != nil {
			t.Fatalf("read the finding: %v", err)
		}
		return row
	}

	if resp := post("low"); resp.Shippable != restdtos.PostReviewVerdictResponseShippableAuto || resp.SyncedLabel != reviewpost.LabelLowRisk {
		t.Errorf("a rubric-rated low: Shippable = %q, SyncedLabel = %q; want auto, %q", resp.Shippable, resp.SyncedLabel, reviewpost.LabelLowRisk)
	}
	if row := stored(); row.SeverityRubric != int32(review.SeverityRubricVersion) || row.RubricBlocking {
		t.Errorf("after the low: rubric %d, blocking %v; want %d, false", row.SeverityRubric, row.RubricBlocking, review.SeverityRubricVersion)
	}
	if body := latestVerdictOutboxBody(ctx, t, rig, session.ID); !strings.Contains(body, "- [general/low] `internal/queue/queue.go`: Name the shutdown timeout. _(optional; not counted)_\n") {
		t.Errorf("the comment does not mark the low finding optional:\n%s", body)
	}

	if resp := post("high"); resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
		t.Errorf("re-reported high: Shippable = %q, want needs_human", resp.Shippable)
	}
	if row := stored(); row.SeverityRubric != int32(review.SeverityRubricVersion) || !row.RubricBlocking {
		t.Errorf("after the high: rubric %d, blocking %v; want %d, true", row.SeverityRubric, row.RubricBlocking, review.SeverityRubricVersion)
	}

	if resp := post("low"); resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
		t.Errorf("re-reported low after high: Shippable = %q, want needs_human (blocking is sticky)", resp.Shippable)
	}
	if row := stored(); row.Severity != "low" || !row.RubricBlocking {
		t.Errorf("after the low again: severity %q, blocking %v; want low, true kept", row.Severity, row.RubricBlocking)
	}
	if body := latestVerdictOutboxBody(ctx, t, rig, session.ID); !strings.Contains(body, "    - open findings `1 low` (needs_human)\n") {
		t.Errorf("the sticky low is not counted in the open-findings blocker:\n%s", body)
	}
}

// TestPostReviewVerdict_CouldNotReadHoldsForAPerson is the could-not-read
// exit criterion at the endpoint (§26.1): a verdict rated low that reports a
// high finding resting on a dependency's source the reviewer could not read
// keeps the finding's severity, holds the pull request for a person and
// asks the author for nothing. The verdict is needs_human with the
// could_not_read blocker and no open-findings blocker; its risk stays low,
// so its formal review is a COMMENT even with blockOnHighRisk on; the row
// stores the severity, the kind and the hardened reference; and the review
// readout serves each finding's standing as the shared tally decides it,
// with the reference as it was written.
func TestPostReviewVerdict_CouldNotReadHoldsForAPerson(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const prNumber = 2344
	repoFullName := "acme/could-not-read"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, prNumber)
	if _, err := rig.repoSettings.Upsert(ctx, repoFullName, true, false); err != nil {
		t.Fatalf("upsert repo settings (blockOnHighRisk on): %v", err)
	}
	seedRubricHeadTurn(ctx, t, rig, session.ID, "sha-could-not-read")

	finding := `{"severity": "high", "filePath": "internal/client/client.go", "description": "The client retries a call the dependency does not make idempotent.", "source": "primary", "couldNotRead": {"kind": "dependency_source", "reference": "example.com/client@v1.4.0 <pkg>"}, "defectClass": "concurrency_ordering", "repairScope": "local"}`
	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "["+finding+"]", ""))
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman || resp.SyncedLabel != reviewpost.LabelLowRisk || resp.FormalReviewEvent != restdtos.PostReviewVerdictResponseFormalReviewEventCOMMENT {
		t.Errorf("Shippable = %q, SyncedLabel = %q, FormalReviewEvent = %q; want needs_human, %q, COMMENT", resp.Shippable, resp.SyncedLabel, resp.FormalReviewEvent, reviewpost.LabelLowRisk)
	}
	body := latestVerdictOutboxBody(ctx, t, rig, session.ID)
	for _, want := range []string{
		"    - findings resting on what the reviewer could not read `1 high` (needs_human)\n",
		"- [general/high] `internal/client/client.go`: The client retries a call the dependency does not make idempotent.\n  - _(rests on `example.com/client@v1.4.0 <pkg>`, a dependency's source, which the reviewer could not read; a person decides)_\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("posted body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "open findings `") {
		t.Errorf("a finding resting on what the reviewer could not read was counted in the open-findings blocker:\n%s", body)
	}
	if risk, _, shippable, _ := latestVerdictRisks(ctx, t, rig, repoFullName, prNumber); risk != "low" || shippable != "needs_human" {
		t.Errorf("review_verdicts row = risk_level %q, shippable %q; want low, needs_human", risk, shippable)
	}
	hash := reviewpost.ComputeFindingIdentity(nil, "internal/client/client.go", "The client retries a call the dependency does not make idempotent.")
	row, err := narvipg.NewReviewFindingStore(rig.pool).Get(ctx, repoFullName, prNumber, hash)
	if err != nil {
		t.Fatalf("read the finding: %v", err)
	}
	if row.Severity != "high" || row.CouldNotReadKind == nil || *row.CouldNotReadKind != "dependency_source" || row.CouldNotReadReference == nil || *row.CouldNotReadReference != "example.com/client@v1.4.0 &lt;pkg&gt;" {
		t.Errorf("stored severity %q, kind %v, reference %v; want high, dependency_source, the hardened reference", row.Severity, row.CouldNotReadKind, row.CouldNotReadReference)
	}

	// The readout serves every finding's standing as the shared tally reads
	// it: seed one finding of each other standing beside it.
	coverage, rebuttedSource := "coverage", "primary"
	store := narvipg.NewReviewFindingStore(rig.pool)
	for _, p := range []sqlcgen.UpsertReviewFindingParams{
		{IdentityHash: "blocking", Severity: "medium", FilePath: "b.go", Description: "blocking"},
		{IdentityHash: "optional", Severity: "low", FilePath: "c.go", Description: "optional", SeverityRubric: 2},
		{IdentityHash: "suggestion", SentinelKind: &coverage, Severity: "low", FilePath: "d_test.go", Description: "suggestion"},
		{IdentityHash: "dismissed", Severity: "high", FilePath: "e.go", Description: "dismissed", ReportedSource: &rebuttedSource},
		{IdentityHash: "resolved", Severity: "high", FilePath: "f.go", Description: "resolved"},
	} {
		p.RepoFullName, p.PrNumber = repoFullName, prNumber
		if _, err := store.Upsert(ctx, p); err != nil {
			t.Fatalf("seed %s: %v", p.IdentityHash, err)
		}
	}
	if _, err := store.MarkRebutted(ctx, repoFullName, prNumber, "dismissed", "Not a defect.", pgtype.UUID{}); err != nil {
		t.Fatalf("rebut: %v", err)
	}
	if _, err := store.MarkFixApplied(ctx, repoFullName, prNumber, "resolved", ""); err != nil {
		t.Fatalf("apply the fix: %v", err)
	}
	_, token := rig.createAuthenticatedUser(ctx, t)
	var readout restdtos.ReviewReadout
	if status := rig.doJSON(t, http.MethodGet, "/api/sessions/"+session.ID.String()+"/review", nil, &readout, token); status != http.StatusOK {
		t.Fatalf("readout status = %d, want %d", status, http.StatusOK)
	}
	want := map[string]restdtos.ReviewReadoutFindingStanding{
		hash:         restdtos.ReviewReadoutFindingStandingCouldNotRead,
		"blocking":   restdtos.ReviewReadoutFindingStandingBlocking,
		"optional":   restdtos.ReviewReadoutFindingStandingOptional,
		"suggestion": restdtos.ReviewReadoutFindingStandingSuggestion,
		"dismissed":  restdtos.ReviewReadoutFindingStandingDismissed,
		"resolved":   restdtos.ReviewReadoutFindingStandingResolved,
	}
	if len(readout.Findings) != len(want) {
		t.Fatalf("readout lists %d findings, want %d", len(readout.Findings), len(want))
	}
	for _, f := range readout.Findings {
		if f.Standing != want[f.IdentityHash] {
			t.Errorf("finding %s: standing %q, want %q", f.IdentityHash, f.Standing, want[f.IdentityHash])
		}
		if f.IdentityHash == hash {
			if f.CouldNotRead == nil || string(f.CouldNotRead.Kind) != "dependency_source" || f.CouldNotRead.Reference != "example.com/client@v1.4.0 <pkg>" {
				t.Errorf("the readout's couldNotRead = %+v, want the stored kind and the reference as it was written", f.CouldNotRead)
			}
		} else if f.CouldNotRead != nil {
			t.Errorf("finding %s: couldNotRead = %+v, want none", f.IdentityHash, f.CouldNotRead)
		}
	}
	if readout.LatestVerdict == nil || readout.LatestVerdict.Blockers == nil || len(*readout.LatestVerdict.Blockers) != 1 || (*readout.LatestVerdict.Blockers)[0].Input != "could_not_read" {
		t.Errorf("latestVerdict blockers = %+v, want the one could_not_read blocker", readout.LatestVerdict)
	}
}

// TestPostReviewVerdict_LateOlderAttemptCouldNotReadStillHolds is the
// late-post race at the endpoint (§26.1): an older attempt T1, failed at
// its deadline with its agent still running, posts after a newer attempt
// T2 has posted an auto verdict at the same head. T1's verdict counts its
// finding resting on what the reviewer could not read (needs_human), but
// loses the latest read to T2's, which never saw it. The live count holds
// the finding apart from the author's, and the merge assessment over it
// lists could_not_read_findings, needs_person and unwaived without an
// acceptance: the latest verdict's auto class does not release it.
func TestPostReviewVerdict_LateOlderAttemptCouldNotReadStillHolds(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const prNumber = 2345
	repoFullName := "acme/late-could-not-read"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, prNumber)
	const head = "sha-late-could-not-read"

	older := seedHeadTurn(ctx, t, rig, session.ID, head, autoapproval.CurrentPolicyVersion)
	if _, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: older.ID, Status: sqlcgen.TurnStatusFailed}); err != nil {
		t.Fatalf("fail the older attempt at its deadline: %v", err)
	}
	verdictContext, err := json.Marshal(reviewverdict.Context{BaseRef: "main", BaseSHA: "base-" + head, PolicyVersion: autoapproval.CurrentPolicyVersion})
	if err != nil {
		t.Fatal(err)
	}
	headSHA := head
	newer, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: session.ID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &headSHA, ReviewVerdictContext: verdictContext, IsReviewAttempt: true})
	if err != nil {
		t.Fatalf("create the newer attempt: %v", err)
	}
	const newerMessageID = "msg-newer-attempt"
	newerID := newerMessageID
	if _, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: newer.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedMessageID: &newerID}); err != nil {
		t.Fatalf("dispatch the newer attempt: %v", err)
	}

	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", newerMessageID, openFindingsVerdictJSON("low", "", ""))
	if status != http.StatusCreated || resp.Shippable != restdtos.PostReviewVerdictResponseShippableAuto {
		t.Fatalf("the newer attempt's post: status %d, shippable %q; want 201, auto", status, resp.Shippable)
	}
	finding := `{"severity": "high", "filePath": "internal/client/client.go", "description": "The client retries a call the dependency does not make idempotent.", "source": "primary", "couldNotRead": {"kind": "dependency_source", "reference": "example.com/client@v1.4.0"}}`
	status, resp = postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "["+finding+"]", ""))
	if status != http.StatusCreated || resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
		t.Fatalf("the older attempt's late post: status %d, shippable %q; want 201, needs_human", status, resp.Shippable)
	}

	deps := appreviewverdict.Deps{ReviewVerdicts: narvipg.NewReviewVerdictStore(rig.pool)}
	latest, ok, err := appreviewverdict.GetLatest(ctx, deps, repoFullName, prNumber)
	if err != nil || !ok || latest.Verdict.Shippable != review.ShippableAuto || latest.AttemptID != newer.ID.String() {
		t.Fatalf("latest verdict = %q from %q (%v, %v), want the newer attempt's auto verdict", latest.Verdict.Shippable, latest.AttemptID, ok, err)
	}
	tally, err := appreviewverdict.CountOpenFindings(ctx, narvipg.NewReviewFindingStore(rig.pool), repoFullName, prNumber)
	if err != nil {
		t.Fatalf("count the open findings: %v", err)
	}
	if tally.Blocking() != 0 || tally.Open.CouldNotRead != (review.SeverityCounts{High: 1}) {
		t.Fatalf("live tally = blocking %d, could not read %+v; want 0 and 1 high", tally.Blocking(), tally.Open.CouldNotRead)
	}
	cnr := tally.Open.CouldNotRead
	assessment := autoapproval.AssessMerge(autoapproval.MergeInput{Path: autoapproval.PathFacts{
		ReviewDecisionRead: true, PlatformAuthored: autoapproval.FactYes,
		OpenFindings: autoapproval.FindingsFact{Known: true, Blocking: tally.Blocking(), CouldNotRead: cnr.High + cnr.Medium + cnr.Low},
	}}, autoapproval.DefaultEligibilityConfig())
	held := false
	for _, u := range assessment.Unmet {
		if u.Criterion == autoapproval.CriterionCouldNotReadFindings {
			held = u.Kind == autoapproval.CriterionKindNeedsPerson && !u.Waived
		}
		if u.Criterion == autoapproval.CriterionOpenFindings {
			t.Errorf("the late finding was counted as the author's: %+v", u)
		}
	}
	if !held {
		t.Errorf("the merge assessment over the live count lists %+v, want could_not_read_findings, needs_person, unwaived", assessment.Unmet)
	}
}

// TestPostReviewVerdict_RebuttedReReportNotCounted proves a re-reported
// finding a maintainer rebutted earlier stays rebutted (the upsert keeps
// its status) and is not counted: the verdict is auto, its risk is the
// reported one, and the comment marks the finding as not counted.
func TestPostReviewVerdict_RebuttedReReportNotCounted(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	repoFullName := "acme/rebutted-rereport"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, 235)
	owner, _ := rig.createAuthenticatedUser(ctx, t)
	findingsStore := narvipg.NewReviewFindingStore(rig.pool)
	hash := reviewpost.ComputeFindingIdentity(nil, "internal/auth/token.go", "Logs the refresh token.")
	if _, err := findingsStore.Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName, PrNumber: 235, IdentityHash: hash,
		Severity: "high", FilePath: "internal/auth/token.go", Description: "Logs the refresh token.",
	}); err != nil {
		t.Fatalf("seed the earlier finding: %v", err)
	}
	if _, err := findingsStore.MarkRebutted(ctx, repoFullName, 235, hash, "The value is redacted before this call.", owner.ID); err != nil {
		t.Fatalf("rebut the earlier finding: %v", err)
	}
	seedHeadTurn(ctx, t, rig, session.ID, "sha-rebutted", autoapproval.CurrentPolicyVersion)

	body := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/auth/token.go", "Logs the refresh token.")+"]", "")
	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, body)
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableAuto || resp.SyncedLabel != reviewpost.LabelLowRisk {
		t.Errorf("Shippable = %q, SyncedLabel = %q; want auto, %q (a rebutted finding is not counted)", resp.Shippable, resp.SyncedLabel, reviewpost.LabelLowRisk)
	}
	payload := verdictOutboxPayload(ctx, t, rig, session.ID)
	if want := "- [general/high] `internal/auth/token.go`: Logs the refresh token. _(rebutted earlier; not counted)_\n"; !strings.Contains(payload.Body, want) {
		t.Errorf("posted body missing %q:\n%s", want, payload.Body)
	}
	got, err := findingsStore.Get(ctx, repoFullName, 235, hash)
	if err != nil || got.Status != string(reviewpost.FindingStatusRebutted) {
		t.Errorf("finding status after the re-report = %q (%v), want rebutted", got.Status, err)
	}
}

// TestPostReviewVerdict_ReReportTakesLatestSeverity proves a re-reported
// finding counts at its latest publication's severity (decision 4): a
// finding first posted low and re-posted high raises the second verdict's
// risk and label to high, and the stored row says high.
func TestPostReviewVerdict_ReReportTakesLatestSeverity(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	repoFullName := "acme/rereport-severity"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, 236)
	seedHeadTurn(ctx, t, rig, session.ID, "sha-rereport", autoapproval.CurrentPolicyVersion)

	first := openFindingsVerdictJSON("low", "["+findingJSON("low", "internal/queue/queue.go", "Drops a message on shutdown.")+"]", "")
	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, first)
	if status != http.StatusCreated {
		t.Fatalf("first post: status = %d, want %d", status, http.StatusCreated)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman || resp.SyncedLabel != reviewpost.LabelLowRisk {
		t.Errorf("first post: Shippable = %q, SyncedLabel = %q; want needs_human (an open low finding blocks), %q", resp.Shippable, resp.SyncedLabel, reviewpost.LabelLowRisk)
	}

	second := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/queue/queue.go", "Drops a message on shutdown.")+"]", "")
	status, resp = postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, second)
	if status != http.StatusCreated {
		t.Fatalf("second post: status = %d, want %d", status, http.StatusCreated)
	}
	if resp.SyncedLabel != reviewpost.LabelHighRisk {
		t.Errorf("second post: SyncedLabel = %q, want %q (the re-report's severity)", resp.SyncedLabel, reviewpost.LabelHighRisk)
	}
	got, err := narvipg.NewReviewFindingStore(rig.pool).Get(ctx, repoFullName, 236, reviewpost.ComputeFindingIdentity(nil, "internal/queue/queue.go", "Drops a message on shutdown."))
	if err != nil || got.Severity != "high" {
		t.Errorf("stored severity after the re-report = %q (%v), want high", got.Severity, err)
	}
}

// TestPostReviewVerdict_ContestedPointsBlockOnDeepPath proves contested
// points the counter-review left on a deep-path verdict keep it out of
// auto, even with the counter-review corroborated and every floor clean,
// with a blocker that names no reviewer text.
func TestPostReviewVerdict_ContestedPointsBlockOnDeepPath(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	session := setupReviewSessionWithSandbox(ctx, t, rig, "acme/contested-deep", 237)
	seedProcessingDeepPathTurn(ctx, t, rig, session.ID, "sha-contested", 1)
	seedSubTaskStart(ctx, t, rig, session.ID, "msg-start-1", "subtask-1", review.CounterReviewerAgentName, 1)
	seedSubTaskFinish(ctx, t, rig, session.ID, "msg-finish-1", "subtask-1", "completed", 1)

	const contested = "The counter-reviewer holds that the retry masks a data race."
	body := strings.Replace(deepPathVerdictRequestJSON("done"), `"unverifiedLimits": "Did not run against production traffic."`,
		`"unverifiedLimits": "Did not run against production traffic.",
			"contestedPoints": `+jsonString(contested), 1)
	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, body)
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
		t.Errorf("Shippable = %q, want needs_human", resp.Shippable)
	}
	posted := verdictOutboxBody(ctx, t, rig, session.ID)
	header, _, _ := strings.Cut(posted, "### What this PR does")
	if !strings.Contains(header, "    - contested points `present` (needs_human)\n") || strings.Contains(header, contested) {
		t.Errorf("the header must name contested points as present, and nothing the reviewer wrote:\n%s", header)
	}
}

// TestPostReviewVerdict_PolicyVersionIsOlderOfTurnAndBinary proves the
// policy version a verdict records, in its row and its review-check
// payload, is the older of the turn's dispatch stamp and this binary's
// CurrentPolicyVersion (decision 8): a newer stamp is lowered, an older
// one kept.
func TestPostReviewVerdict_PolicyVersionIsOlderOfTurnAndBinary(t *testing.T) {
	current := autoapproval.CurrentPolicyVersion
	for _, tc := range []struct {
		name    string
		stamped int
		want    int
	}{
		{"stamped by a newer binary", current + 1, current},
		{"stamped before a bump", current - 1, current - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repoFullName := "acme/policy-version-minimum"
			session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, 238)
			seedHeadTurn(ctx, t, rig, session.ID, "sha-policy", tc.stamped)

			status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, validVerdictRequestJSON())
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if _, _, _, got := latestVerdictRisks(ctx, t, rig, repoFullName, 238); int(got) != tc.want {
				t.Errorf("review_verdicts.policy_version = %d, want %d", got, tc.want)
			}
			var raw []byte
			if err := rig.pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2`, session.ID, string(ports.NotificationKindGitHubReviewCheck)).Scan(&raw); err != nil {
				t.Fatalf("query review-check outbox row: %v", err)
			}
			var payload ports.ReviewCheckPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("unmarshal review-check payload: %v", err)
			}
			if payload.PolicyVersion != tc.want {
				t.Errorf("review-check payload PolicyVersion = %d, want %d", payload.PolicyVersion, tc.want)
			}
		})
	}
}

// TestPostReviewVerdict_OverlappingPostsSerialize proves overlapping verdict
// posts for one pull request serialize on the per-pull-request advisory
// lock (§26.1): an earlier post, played here by a transaction that took the
// same lock (through the endpoint's own store call) and upserted a high
// finding without committing yet, holds back a later post, which waits on
// the lock rather than reading past the uncommitted finding; once the
// earlier one commits, the later one counts its finding. Without the lock
// the later post would finish first, auto, with the finding open.
func TestPostReviewVerdict_OverlappingPostsSerialize(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/overlapping-posts"
	session := setupReviewSessionWithSandbox(ctx, t, rig, repoFullName, 240)
	seedHeadTurn(ctx, t, rig, session.ID, "sha-overlapping", autoapproval.CurrentPolicyVersion)

	earlier, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the earlier post's transaction: %v", err)
	}
	defer func() { _ = earlier.Rollback(ctx) }()
	if err := narvipg.NewReviewVerdictStore(rig.pool).WithTx(earlier).LockPullRequest(ctx, repoFullName, 240); err != nil {
		t.Fatalf("the earlier post's lock: %v", err)
	}
	if _, err := narvipg.NewReviewFindingStore(rig.pool).WithTx(earlier).Upsert(ctx, sqlcgen.UpsertReviewFindingParams{
		RepoFullName: repoFullName, PrNumber: 240,
		IdentityHash: reviewpost.ComputeFindingIdentity(nil, "internal/queue/queue.go", "Acknowledges a message before it is stored."),
		Severity:     "high", FilePath: "internal/queue/queue.go", Description: "Acknowledges a message before it is stored.",
	}); err != nil {
		t.Fatalf("the earlier post's upsert: %v", err)
	}

	type result struct {
		status int
		resp   restdtos.PostReviewVerdictResponse
	}
	done := make(chan result, 1)
	go func() {
		status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "", ""))
		done <- result{status, resp}
	}()

	deadline := time.After(30 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
waiting:
	for {
		select {
		case r := <-done:
			t.Fatalf("the later post finished (status %d, Shippable %q) while the earlier one held the pull request's lock: overlapping posts do not serialize", r.status, r.resp.Shippable)
		case <-deadline:
			t.Fatal("the later post never waited on the pull request's lock")
		case <-tick.C:
			var waiters int
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiters); err != nil {
				t.Fatalf("query pg_locks: %v", err)
			}
			if waiters > 0 {
				break waiting
			}
		}
	}

	if err := earlier.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier post: %v", err)
	}
	r := <-done
	if r.status != http.StatusCreated {
		t.Fatalf("later post: status = %d, want %d", r.status, http.StatusCreated)
	}
	if r.resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman || r.resp.SyncedLabel != reviewpost.LabelHighRisk {
		t.Errorf("later post: Shippable %q, SyncedLabel %q; want needs_human, %q (it must count the earlier post's finding)", r.resp.Shippable, r.resp.SyncedLabel, reviewpost.LabelHighRisk)
	}
}

// seedReviewTurn seeds a processing review turn with a head sha, dispatched
// under messageID, ending any earlier attempt of the session first (one
// processing turn per session).
func seedReviewTurn(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, headSHA, messageID string) sqlcgen.Turn {
	t.Helper()
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = 'completed', completed_at = now() WHERE session_id = $1 AND status = 'processing'`, sessionID); err != nil {
		t.Fatalf("end the earlier attempt: %v", err)
	}
	verdictContext, err := json.Marshal(reviewverdict.Context{BaseRef: "main", BaseSHA: "base-" + headSHA, PolicyVersion: autoapproval.CurrentPolicyVersion})
	if err != nil {
		t.Fatalf("marshal review context: %v", err)
	}
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &headSHA, ReviewVerdictContext: verdictContext, IsReviewAttempt: true})
	if err != nil {
		t.Fatalf("seed processing turn: %v", err)
	}
	updated, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedMessageID: &messageID})
	if err != nil {
		t.Fatalf("stamp dispatched_message_id: %v", err)
	}
	return updated
}

// setupNamedRepoReviewSession is setupReviewSessionWithSandbox with a
// session spec naming the repository, as a real review session's does, so
// its outbox rows resolve the repository's egress mode.
func setupNamedRepoReviewSession(ctx context.Context, t *testing.T, rig testRig, owner, name string, prNumber int32) sqlcgen.Session {
	t.Helper()
	user, _ := rig.createAuthenticatedUser(ctx, t)
	session, err := rig.sessions.Create(ctx, sqlcgen.CreateSessionParams{
		SpawnSource: sqlcgen.SessionSpawnSourceGithub, CreatedBy: user.ID,
		Repos: []byte(`[{"name":"` + name + `","url":"https://github.com/` + owner + `/` + name + `","branch":null}]`),
	})
	if err != nil {
		t.Fatalf("create the review session: %v", err)
	}
	if err := rig.prSessions.EnsureRow(ctx, owner+"/"+name, prNumber); err != nil {
		t.Fatalf("ensure github_pr_sessions row: %v", err)
	}
	if err := rig.prSessions.SetSessionID(ctx, owner+"/"+name, prNumber, session.ID); err != nil {
		t.Fatalf("set github_pr_sessions session id: %v", err)
	}
	createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
	return session
}

// TestPostReviewVerdict_ShadowFindingCountedNotQuotedAfterActivate is the
// shadow-to-live transition through the real endpoint on real Postgres
// (§30.8, §26.1): the repository is in shadow, a shadow verdict reports a
// high finding F (its outbox and review_verdicts rows suppressed), and the
// repository is activated. Every later live verdict counts F -- the merge
// gate stays safe and no defect is lost -- but quotes nothing of it unless
// it reports F itself:
//   - a live verdict reporting nothing (round 1's reproduction);
//   - a verdict from the attempt prepared in shadow, posted after Activate
//     (round 2's scenario);
//   - a verdict from a new attempt in the same session and agent
//     conversation, which still holds the shadow-era "do not re-report",
//     not re-reporting F (round 3's scenario).
//
// Each is delivered live, needs_human, review:high-risk, F counted in its
// open-findings blocker and shown as one line of counts, never its text,
// and never an auto-merge candidate. A live verdict reporting F again
// quotes it, its own text.
func TestPostReviewVerdict_ShadowFindingCountedNotQuotedAfterActivate(t *testing.T) {
	const fDescription = "Leaks the session token into the access log."
	reportF := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/auth/log.go", fDescription)+"]", "")
	nothing := openFindingsVerdictJSON("low", "", "")
	for _, tc := range []struct {
		name       string
		newAttempt bool
		payload    string
		reReported bool
	}{
		{"a live verdict reporting nothing", true, nothing, false},
		{"the attempt prepared in shadow, posted after Activate", false, nothing, false},
		{"a new attempt in the shadow-era conversation, not re-reporting", true, nothing, false},
		{"a live verdict reporting the finding again", true, reportF, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			const repoFullName = "acme/shadow-then-live"
			session := setupNamedRepoReviewSession(ctx, t, rig, "acme", "shadow-then-live", 239)
			if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, false); err != nil {
				t.Fatalf("put the repository in shadow: %v", err)
			}
			seedReviewTurn(ctx, t, rig, session.ID, "sha-shadow-then-live", "shadow-turn")
			if status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "shadow-turn", reportF); status != http.StatusCreated || resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
				t.Fatalf("shadow verdict: status %d, Shippable %q; want 201, needs_human", status, resp.Shippable)
			}
			var suppressed bool
			if err := rig.pool.QueryRow(ctx, `SELECT suppressed_in_shadow FROM outbox WHERE session_id = $1 AND kind = $2`, session.ID, string(ports.NotificationKindGitHubVerdict)).Scan(&suppressed); err != nil || !suppressed {
				t.Fatalf("shadow verdict's outbox row suppressed = %v (%v), want true", suppressed, err)
			}
			if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
				t.Fatalf("activate: %v", err)
			}
			messageID := "shadow-turn"
			if tc.newAttempt {
				messageID = "live-turn"
				seedReviewTurn(ctx, t, rig, session.ID, "sha-shadow-then-live", messageID)
			}

			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, tc.payload)
			if status != http.StatusCreated {
				t.Fatalf("live verdict: status = %d", status)
			}
			if resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman || resp.SyncedLabel != reviewpost.LabelHighRisk {
				t.Errorf("live verdict: Shippable %q, SyncedLabel %q; want needs_human, %q (F counted)", resp.Shippable, resp.SyncedLabel, reviewpost.LabelHighRisk)
			}
			var raw []byte
			if err := rig.pool.QueryRow(ctx, `SELECT payload, suppressed_in_shadow FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY created_at DESC LIMIT 1`, session.ID, string(ports.NotificationKindGitHubVerdict)).Scan(&raw, &suppressed); err != nil {
				t.Fatalf("query the live verdict's outbox row: %v", err)
			}
			if suppressed {
				t.Fatal("the live verdict's outbox row is suppressed: the test did not reach a customer-visible delivery")
			}
			var payload githubapi.VerdictPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("unmarshal the payload: %v", err)
			}
			if !strings.Contains(payload.Body, "    - open findings `1 high` (needs_human)\n") || payload.RiskLevel != "high" {
				t.Errorf("live body does not count F (risk_level %q), Body:\n%s", payload.RiskLevel, payload.Body)
			}
			if got := strings.Contains(payload.Body, fDescription); got != tc.reReported {
				t.Errorf("live body quotes F: %v, want %v, Body:\n%s", got, tc.reReported, payload.Body)
			}
			if wantLine := "**Still open from earlier reviews (1):**\n\n- 1 more counted in this verdict (1 high); their text is not shown in this comment.\n"; strings.Contains(payload.Body, wantLine) == tc.reReported {
				t.Errorf("live body's withheld line present: %v, want %v, Body:\n%s", strings.Contains(payload.Body, wantLine), !tc.reReported, payload.Body)
			}
			candidates, err := rig.reviewVerdicts.ListLatestAutoApproved(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}, 20)
			if err != nil {
				t.Fatalf("list the worker's candidates: %v", err)
			}
			if len(candidates) != 0 {
				t.Errorf("auto-merge candidates = %d, want none", len(candidates))
			}
		})
	}
}

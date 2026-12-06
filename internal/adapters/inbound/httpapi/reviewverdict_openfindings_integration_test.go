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

// seedHeadTurn seeds the processing turn a verdict is attributed to, with a
// head sha (so the review_verdicts row and the review-check outbox row are
// written) and a review context stamped at policyVersion.
func seedHeadTurn(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, headSHA string, policyVersion int) sqlcgen.Turn {
	t.Helper()
	verdictContext, err := json.Marshal(reviewverdict.Context{BaseRef: "main", BaseSHA: "base-" + headSHA, PolicyVersion: policyVersion})
	if err != nil {
		t.Fatalf("marshal review context: %v", err)
	}
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &headSHA, ReviewVerdictContext: verdictContext})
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

// TestPostReviewVerdict_ShadowEraFindingsStayOutOfTheLiveEra is the
// reproduction of the shadow leak, through the real endpoint on real
// Postgres (§30.8, §26.1): the repository is in shadow, a first verdict
// reports a high finding (its outbox row and review_verdicts row are
// stamped suppressed), the repository is promoted, and a second verdict is
// posted live. Reporting nothing, it must be auto at the low risk it
// reported, with nothing of the shadow finding on any surface: the class,
// the label, the formal review, the outbox payload's risk_level, the body
// (no raised risk line, no blocker, no carried-over list, no text) and the
// stored live risk_level. Re-reporting the finding live, the finding counts
// as any other: the live reviewer still sees it, so it is not lost.
func TestPostReviewVerdict_ShadowEraFindingsStayOutOfTheLiveEra(t *testing.T) {
	const shadowDescription = "Leaks the session token into the access log."
	for _, tc := range []struct {
		name          string
		secondPayload string
		wantShippable restdtos.PostReviewVerdictResponseShippable
		wantLabel     string
		wantRisk      string
	}{
		{"the live verdict reports nothing", openFindingsVerdictJSON("low", "", ""), restdtos.PostReviewVerdictResponseShippableAuto, reviewpost.LabelLowRisk, "low"},
		{"the live verdict reports the finding again", openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/auth/log.go", shadowDescription)+"]", ""), restdtos.PostReviewVerdictResponseShippableNeedsHuman, reviewpost.LabelHighRisk, "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			const repoFullName = "acme/shadow-then-live"
			// A review session whose spec names the repository, as a real
			// one does, so its outbox rows resolve the repository's egress
			// mode rather than the deployment's.
			owner, _ := rig.createAuthenticatedUser(ctx, t)
			session, err := rig.sessions.Create(ctx, sqlcgen.CreateSessionParams{
				SpawnSource: sqlcgen.SessionSpawnSourceGithub, CreatedBy: owner.ID,
				Repos: []byte(`[{"name":"shadow-then-live","url":"https://github.com/acme/shadow-then-live","branch":null}]`),
			})
			if err != nil {
				t.Fatalf("create the review session: %v", err)
			}
			if err := rig.prSessions.EnsureRow(ctx, repoFullName, 239); err != nil {
				t.Fatalf("ensure github_pr_sessions row: %v", err)
			}
			if err := rig.prSessions.SetSessionID(ctx, repoFullName, 239, session.ID); err != nil {
				t.Fatalf("set github_pr_sessions session id: %v", err)
			}
			createSandboxWithToken(ctx, t, rig, session.ID, "sandbox-bearer-token")
			if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, false); err != nil {
				t.Fatalf("put the repository in shadow: %v", err)
			}
			seedHeadTurn(ctx, t, rig, session.ID, "sha-shadow-then-live", autoapproval.CurrentPolicyVersion)

			first := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/auth/log.go", shadowDescription)+"]", "")
			if status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, first); status != http.StatusCreated || resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
				t.Fatalf("shadow verdict: status %d, Shippable %q; want 201, needs_human", status, resp.Shippable)
			}
			var outboxSuppressed, verdictSuppressed bool
			if err := rig.pool.QueryRow(ctx, `SELECT suppressed_in_shadow FROM outbox WHERE session_id = $1 AND kind = $2`, session.ID, string(ports.NotificationKindGitHubVerdict)).Scan(&outboxSuppressed); err != nil || !outboxSuppressed {
				t.Fatalf("shadow verdict's outbox row suppressed_in_shadow = %v (%v), want true", outboxSuppressed, err)
			}
			if err := rig.pool.QueryRow(ctx, `SELECT suppressed_in_shadow FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = 239`, repoFullName).Scan(&verdictSuppressed); err != nil || !verdictSuppressed {
				t.Fatalf("shadow verdict's row suppressed_in_shadow = %v (%v), want true", verdictSuppressed, err)
			}

			if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
				t.Fatalf("promote the repository: %v", err)
			}

			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, tc.secondPayload)
			if status != http.StatusCreated {
				t.Fatalf("live verdict: status = %d, want %d", status, http.StatusCreated)
			}
			if resp.Shippable != tc.wantShippable || resp.SyncedLabel != tc.wantLabel || resp.FormalReviewEvent != restdtos.PostReviewVerdictResponseFormalReviewEventCOMMENT {
				t.Errorf("live verdict: Shippable %q, SyncedLabel %q, event %q; want %q, %q, COMMENT", resp.Shippable, resp.SyncedLabel, resp.FormalReviewEvent, tc.wantShippable, tc.wantLabel)
			}

			var raw []byte
			var suppressed bool
			if err := rig.pool.QueryRow(ctx, `SELECT payload, suppressed_in_shadow FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY created_at DESC LIMIT 1`, session.ID, string(ports.NotificationKindGitHubVerdict)).Scan(&raw, &suppressed); err != nil {
				t.Fatalf("query the live verdict's outbox row: %v", err)
			}
			if suppressed {
				t.Fatal("the live verdict's outbox row is suppressed: the test did not reach a customer-visible delivery")
			}
			var payload githubapi.VerdictPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("unmarshal the live verdict's payload: %v", err)
			}
			if payload.RiskLevel != tc.wantRisk {
				t.Errorf("live payload risk_level = %q, want %q", payload.RiskLevel, tc.wantRisk)
			}
			reReported := tc.wantRisk == "high"
			if got := strings.Contains(payload.Body, shadowDescription); got != reReported {
				t.Errorf("live body quotes the finding: %v, want %v (only when the live verdict reported it), Body:\n%s", got, reReported, payload.Body)
			}
			for _, leak := range []string{"Still open from earlier reviews", "rebutted earlier"} {
				if strings.Contains(payload.Body, leak) {
					t.Errorf("live body carries %q from the shadow era, Body:\n%s", leak, payload.Body)
				}
			}
			// The raised risk line is the live verdict's own when it reports
			// the high finding itself, and must not appear otherwise.
			if got := strings.Contains(payload.Body, "- **Risk**: high (reported low by the reviewer; raised by its open findings)\n"); got != reReported {
				t.Errorf("live body states a raised risk: %v, want %v, Body:\n%s", got, reReported, payload.Body)
			}
			if got := strings.Contains(payload.Body, "    - open findings `1 high` (needs_human)\n"); got != reReported {
				t.Errorf("live body names the open finding as a blocker: %v, want %v, Body:\n%s", got, reReported, payload.Body)
			}

			var risk string
			if err := rig.pool.QueryRow(ctx, `SELECT risk_level FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = 239 AND NOT suppressed_in_shadow`, repoFullName).Scan(&risk); err != nil {
				t.Fatalf("query the live review_verdicts row: %v", err)
			}
			if risk != tc.wantRisk {
				t.Errorf("live review_verdicts.risk_level = %q, want %q", risk, tc.wantRisk)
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

//go:build integration

// Integration tests for §26.1's open-findings amendment at the verdict endpoint (reviewverdict.go),
// against real Postgres: a verdict's class, risk, label and formal review
// follow the pull request's open findings, counted in the verdict's own
// transaction after its findings are upserted.
package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/inbound/httpapi"
	"github.com/narvidev/narvi/internal/adapters/outbound/githubapi"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
	"github.com/narvidev/narvi/internal/domain/reviewverdict"
	"github.com/narvidev/narvi/internal/platform"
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
	if err := rig.pool.QueryRow(ctx, `SELECT payload FROM outbox WHERE session_id = $1 AND kind = $2 ORDER BY created_at DESC LIMIT 1`, sessionID, string(ports.NotificationKindGitHubVerdict)).Scan(&raw); err != nil {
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

// seedPreparedTurn seeds a processing review turn with a head sha, dispatched
// under messageID, whose review context carries prepared -- the egress era
// its prompt's already-answered block was read with (§30.8), as every
// review-turn producer stamps it; nil leaves the stamp out, as on a turn
// whose block read no row.
func seedPreparedTurn(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, headSHA, messageID string, prepared *reviewverdict.PreparedEra) sqlcgen.Turn {
	t.Helper()
	verdictContext, err := json.Marshal(reviewverdict.Context{BaseRef: "main", BaseSHA: "base-" + headSHA, PolicyVersion: autoapproval.CurrentPolicyVersion, PreparedEra: prepared})
	if err != nil {
		t.Fatalf("marshal review context: %v", err)
	}
	// One processing turn per session: an earlier attempt has ended.
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = 'completed', completed_at = now() WHERE session_id = $1 AND status = 'processing'`, sessionID); err != nil {
		t.Fatalf("end the earlier attempt: %v", err)
	}
	created, err := rig.turns.Create(ctx, sqlcgen.CreateTurnParams{SessionID: sessionID, Status: sqlcgen.TurnStatusProcessing, ReviewHeadSha: &headSHA, ReviewVerdictContext: verdictContext})
	if err != nil {
		t.Fatalf("seed processing turn: %v", err)
	}
	updated, err := rig.turns.UpdateStatus(ctx, sqlcgen.UpdateTurnStatusParams{ID: created.ID, Status: sqlcgen.TurnStatusProcessing, DispatchedMessageID: &messageID})
	if err != nil {
		t.Fatalf("stamp dispatched_message_id: %v", err)
	}
	return updated
}

// shadowStamp and liveStamp are the two stamps a review-turn producer writes.
func shadowStamp() *reviewverdict.PreparedEra { return &reviewverdict.PreparedEra{} }

func liveStamp(promoted sqlcgen.RepoSetting) *reviewverdict.PreparedEra {
	since := promoted.LiveEgressPromotedAt.Time
	return &reviewverdict.PreparedEra{LiveSince: &since}
}

// setupNamedRepoReviewSession is setupReviewSessionWithSandbox with a
// session spec naming the repository, as a real review session's does, so
// its outbox rows resolve the repository's egress mode on their own.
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

// outboxSuppression is every outbox row the session enqueued, kind by kind,
// with its suppressed_in_shadow stamp, by transaction and then by kind (rows
// one transaction enqueues share its timestamp).
func outboxSuppression(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID) []string {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT kind, suppressed_in_shadow FROM outbox WHERE session_id = $1 ORDER BY created_at, kind`, sessionID)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	var out []string
	for rows.Next() {
		var kind string
		var suppressed bool
		if err := rows.Scan(&kind, &suppressed); err != nil {
			rows.Close()
			t.Fatalf("scan outbox row: %v", err)
		}
		out = append(out, fmt.Sprintf("%s:%v", kind, suppressed))
	}
	rows.Close()
	return out
}

// findingLiveSeen reads one finding's status and whether a live verdict ever
// published it.
func findingLiveSeen(ctx context.Context, t *testing.T, rig testRig, repoFullName string, prNumber int32, hash string) (status string, liveSeen bool, rebuttal *string) {
	t.Helper()
	if err := rig.pool.QueryRow(ctx, `SELECT status, live_seen_at IS NOT NULL, rebuttal_text FROM review_findings WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3`, repoFullName, prNumber, hash).Scan(&status, &liveSeen, &rebuttal); err != nil {
		t.Fatalf("query finding %s: %v", hash, err)
	}
	return status, liveSeen, rebuttal
}

// TestPostReviewVerdict_AttemptPreparedInShadowStaysShadowAfterActivate is
// the shadow-to-live transition through the real endpoint on real Postgres
// (§30.8's epoch discipline, §26.1): the repository is in shadow, a shadow
// verdict reports a high finding F, and the repository is activated.
//   - A verdict from an attempt prepared in shadow (its prompt may have told
//     the reviewer not to report F again), posted after Activate and
//     reporting nothing, is a shadow verdict: its review_verdicts row and
//     every outbox row it enqueues are suppressed, it counts F with no fence
//     (needs_human, review:high-risk), it is no candidate for the auto-merge
//     worker, and F is not brought into the live era.
//   - A verdict from an attempt prepared live, whose already-answered block
//     was fenced, is delivered live: reporting nothing it is auto at the
//     risk it reported with nothing of F anywhere (F was only ever seen by
//     shadow verdicts), and reporting F again it counts F, the live
//     reviewer still seeing it.
func TestPostReviewVerdict_AttemptPreparedInShadowStaysShadowAfterActivate(t *testing.T) {
	const fDescription = "Leaks the session token into the access log."
	fHash := reviewpost.ComputeFindingIdentity(nil, "internal/auth/log.go", fDescription)
	reportF := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/auth/log.go", fDescription)+"]", "")
	for _, tc := range []struct {
		name          string
		liveAttempt   bool
		payload       string
		wantShippable restdtos.PostReviewVerdictResponseShippable
		wantLabel     string
		wantFLive     bool
	}{
		{"an attempt prepared in shadow, reporting nothing", false, openFindingsVerdictJSON("low", "", ""), restdtos.PostReviewVerdictResponseShippableNeedsHuman, reviewpost.LabelHighRisk, false},
		{"an attempt prepared live, reporting nothing", true, openFindingsVerdictJSON("low", "", ""), restdtos.PostReviewVerdictResponseShippableAuto, reviewpost.LabelLowRisk, false},
		{"an attempt prepared live, reporting the finding again", true, reportF, restdtos.PostReviewVerdictResponseShippableNeedsHuman, reviewpost.LabelHighRisk, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			const repoFullName = "acme/shadow-then-live"
			session := setupNamedRepoReviewSession(ctx, t, rig, "acme", "shadow-then-live", 239)
			if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, false); err != nil {
				t.Fatalf("put the repository in shadow: %v", err)
			}
			seedPreparedTurn(ctx, t, rig, session.ID, "sha-shadow-then-live", "shadow-turn", shadowStamp())
			if status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "shadow-turn", reportF); status != http.StatusCreated || resp.Shippable != restdtos.PostReviewVerdictResponseShippableNeedsHuman {
				t.Fatalf("shadow verdict: status %d, Shippable %q; want 201, needs_human", status, resp.Shippable)
			}
			promoted, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true)
			if err != nil {
				t.Fatalf("promote the repository: %v", err)
			}
			messageID := "shadow-turn"
			if tc.liveAttempt {
				messageID = "live-turn"
				seedPreparedTurn(ctx, t, rig, session.ID, "sha-shadow-then-live", messageID, liveStamp(promoted))
			}
			before := len(outboxSuppression(ctx, t, rig, session.ID))

			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, tc.payload)
			if status != http.StatusCreated {
				t.Fatalf("second verdict: status = %d, want %d", status, http.StatusCreated)
			}
			if resp.Shippable != tc.wantShippable || resp.SyncedLabel != tc.wantLabel {
				t.Errorf("second verdict: Shippable %q, SyncedLabel %q; want %q, %q", resp.Shippable, resp.SyncedLabel, tc.wantShippable, tc.wantLabel)
			}

			rows := outboxSuppression(ctx, t, rig, session.ID)[before:]
			wantRows := []string{string(ports.NotificationKindGitHubReviewCheck) + ":" + fmt.Sprint(!tc.liveAttempt), string(ports.NotificationKindGitHubVerdict) + ":" + fmt.Sprint(!tc.liveAttempt)}
			if string(ports.NotificationKindGitHubVerdict) < string(ports.NotificationKindGitHubReviewCheck) {
				wantRows[0], wantRows[1] = wantRows[1], wantRows[0]
			}
			if fmt.Sprint(rows) != fmt.Sprint(wantRows) {
				t.Errorf("second verdict's outbox rows = %v, want %v", rows, wantRows)
			}
			var suppressed bool
			var risk string
			if err := rig.pool.QueryRow(ctx, `SELECT suppressed_in_shadow, risk_level FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = 239 ORDER BY created_at DESC LIMIT 1`, repoFullName).Scan(&suppressed, &risk); err != nil {
				t.Fatalf("query the second verdict's row: %v", err)
			}
			if suppressed == tc.liveAttempt {
				t.Errorf("second verdict's row suppressed_in_shadow = %v, want %v", suppressed, !tc.liveAttempt)
			}
			candidates, err := rig.reviewVerdicts.ListLatestAutoApproved(ctx, repoFullName, pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true}, 20)
			if err != nil {
				t.Fatalf("list the worker's candidates: %v", err)
			}
			if wantCandidate := tc.liveAttempt && tc.wantShippable == restdtos.PostReviewVerdictResponseShippableAuto; (len(candidates) == 1) != wantCandidate {
				t.Errorf("auto-merge candidates = %d, want a candidate: %v", len(candidates), wantCandidate)
			}
			if _, liveSeen, _ := findingLiveSeen(ctx, t, rig, repoFullName, 239, fHash); liveSeen != tc.wantFLive {
				t.Errorf("F sighted live = %v, want %v", liveSeen, tc.wantFLive)
			}

			if tc.liveAttempt {
				payload := verdictOutboxPayload(ctx, t, rig, session.ID)
				reReported := tc.wantFLive
				if got := strings.Contains(payload.Body, fDescription); got != reReported {
					t.Errorf("live body quotes F: %v, want %v, Body:\n%s", got, reReported, payload.Body)
				}
				if strings.Contains(payload.Body, "Still open from earlier reviews") {
					t.Errorf("live body carries over a finding only shadow saw, Body:\n%s", payload.Body)
				}
				if wantRisk := map[bool]string{true: "high", false: "low"}[reReported]; payload.RiskLevel != wantRisk || risk != wantRisk {
					t.Errorf("live payload risk_level %q, stored %q; want %q", payload.RiskLevel, risk, wantRisk)
				}
			}
		})
	}
}

// TestPostReviewVerdict_ShadowRebuttalClearedWhenALiveVerdictBringsTheFindingIn
// proves the store resets a rebuttal recorded before the promotion when a
// live verdict brings its finding into the live era, so the stored row,
// the readout and the tally agree (open, counted, the dismiss action
// available again); a rebuttal recorded after the promotion stands.
func TestPostReviewVerdict_ShadowRebuttalClearedWhenALiveVerdictBringsTheFindingIn(t *testing.T) {
	const description = "Retries a write that is not idempotent."
	hash := reviewpost.ComputeFindingIdentity(nil, "internal/queue/queue.go", description)
	report := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/queue/queue.go", description)+"]", "")
	for _, tc := range []struct {
		name            string
		rebutAfter      bool
		wantStatus      string
		wantShippable   restdtos.PostReviewVerdictResponseShippable
		wantRebuttalSet bool
	}{
		{"rebutted in shadow", false, "open", restdtos.PostReviewVerdictResponseShippableNeedsHuman, false},
		{"rebutted after the promotion", true, "rebutted", restdtos.PostReviewVerdictResponseShippableAuto, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			const repoFullName = "acme/shadow-rebuttal"
			session := setupNamedRepoReviewSession(ctx, t, rig, "acme", "shadow-rebuttal", 241)
			owner, token := rig.createAuthenticatedUser(ctx, t)
			seedPreparedTurn(ctx, t, rig, session.ID, "sha-rebuttal", "shadow-turn", shadowStamp())
			if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "shadow-turn", report); status != http.StatusCreated {
				t.Fatalf("shadow verdict: status = %d", status)
			}
			if !tc.rebutAfter {
				if _, err := rig.reviewFindings.MarkRebutted(ctx, repoFullName, 241, hash, "Only in shadow.", owner.ID); err != nil {
					t.Fatalf("rebut in shadow: %v", err)
				}
			}
			promoted, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true)
			if err != nil {
				t.Fatalf("promote: %v", err)
			}
			if tc.rebutAfter {
				if _, err := rig.reviewFindings.MarkRebutted(ctx, repoFullName, 241, hash, "Answered live.", owner.ID); err != nil {
					t.Fatalf("rebut after the promotion: %v", err)
				}
			}
			seedPreparedTurn(ctx, t, rig, session.ID, "sha-rebuttal", "live-turn", liveStamp(promoted))
			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "live-turn", report)
			if status != http.StatusCreated {
				t.Fatalf("live verdict: status = %d", status)
			}
			if resp.Shippable != tc.wantShippable {
				t.Errorf("live verdict Shippable = %q, want %q", resp.Shippable, tc.wantShippable)
			}
			gotStatus, liveSeen, rebuttal := findingLiveSeen(ctx, t, rig, repoFullName, 241, hash)
			if gotStatus != tc.wantStatus || !liveSeen || (rebuttal != nil) != tc.wantRebuttalSet {
				t.Errorf("stored row = status %q, live %v, rebuttal %v; want %q, true, rebuttal set %v", gotStatus, liveSeen, rebuttal, tc.wantStatus, tc.wantRebuttalSet)
			}
			var readout restdtos.ReviewReadout
			if code := rig.doJSON(t, http.MethodGet, "/api/sessions/"+session.ID.String()+"/review", nil, &readout, token); code != http.StatusOK {
				t.Fatalf("readout: status = %d", code)
			}
			var found bool
			for _, f := range readout.Findings {
				if f.IdentityHash == hash {
					found = true
					if string(f.Status) != tc.wantStatus {
						t.Errorf("readout status = %q, want %q", f.Status, tc.wantStatus)
					}
				}
			}
			if !found {
				t.Error("the finding is missing from the readout")
			}
		})
	}
}

// TestPostReviewVerdict_SightingAfterTheLockWait proves a live verdict's
// sighting is taken after the per-pull-request lock, not at its
// transaction's start: a post that waited on an earlier post's lock records
// last_seen_at and live_seen_at after the earlier post committed. And a
// post that waits on the lock across Activate, its attempt prepared in
// shadow, stays a shadow verdict: nothing delivered, nothing sighted live.
func TestPostReviewVerdict_SightingAfterTheLockWait(t *testing.T) {
	const description = "Acknowledges a message before it is stored."
	hash := reviewpost.ComputeFindingIdentity(nil, "internal/queue/queue.go", description)
	report := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/queue/queue.go", description)+"]", "")
	for _, tc := range []struct {
		name            string
		activateInWait  bool
		wantLiveSighted bool
	}{
		{"a live attempt waits on the lock", false, true},
		{"an attempt prepared in shadow waits on the lock across Activate", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			const repoFullName = "acme/lock-wait"
			session := setupNamedRepoReviewSession(ctx, t, rig, "acme", "lock-wait", 242)
			if tc.activateInWait {
				seedPreparedTurn(ctx, t, rig, session.ID, "sha-lock-wait", "the-turn", shadowStamp())
			} else {
				promoted, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true)
				if err != nil {
					t.Fatalf("promote: %v", err)
				}
				seedPreparedTurn(ctx, t, rig, session.ID, "sha-lock-wait", "the-turn", liveStamp(promoted))
			}

			earlier, err := rig.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the earlier post's transaction: %v", err)
			}
			defer func() { _ = earlier.Rollback(ctx) }()
			if err := narvipg.NewReviewVerdictStore(rig.pool).WithTx(earlier).LockPullRequest(ctx, repoFullName, 242); err != nil {
				t.Fatalf("the earlier post's lock: %v", err)
			}
			done := make(chan int, 1)
			go func() {
				status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "the-turn", report)
				done <- status
			}()
			waitForAdvisoryWaiter(ctx, t, rig, done)
			if tc.activateInWait {
				if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true); err != nil {
					t.Fatalf("activate during the wait: %v", err)
				}
			}
			var released time.Time
			if err := earlier.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&released); err != nil {
				t.Fatalf("read the release time: %v", err)
			}
			if err := earlier.Commit(ctx); err != nil {
				t.Fatalf("commit the earlier post: %v", err)
			}
			if status := <-done; status != http.StatusCreated {
				t.Fatalf("waiting post: status = %d", status)
			}

			var lastSeen time.Time
			var liveSeen pgtype.Timestamptz
			if err := rig.pool.QueryRow(ctx, `SELECT last_seen_at, live_seen_at FROM review_findings WHERE repo_full_name = $1 AND identity_hash = $2`, repoFullName, hash).Scan(&lastSeen, &liveSeen); err != nil {
				t.Fatalf("query the finding: %v", err)
			}
			if !lastSeen.After(released) {
				t.Errorf("last_seen_at %v is not after the lock was released at %v: the sighting was taken at the transaction's start", lastSeen, released)
			}
			if liveSeen.Valid != tc.wantLiveSighted || (liveSeen.Valid && !liveSeen.Time.After(released)) {
				t.Errorf("live_seen_at = %+v, want sighted live %v after %v", liveSeen, tc.wantLiveSighted, released)
			}
			for _, row := range outboxSuppression(ctx, t, rig, session.ID) {
				if strings.HasSuffix(row, ":false") == tc.activateInWait {
					t.Errorf("outbox row %s: want suppressed %v", row, tc.activateInWait)
				}
			}
		})
	}
}

// waitForAdvisoryWaiter waits until a post is blocked on an advisory lock,
// failing if the post finishes first.
func waitForAdvisoryWaiter(ctx context.Context, t *testing.T, rig testRig, done <-chan int) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case status := <-done:
			t.Fatalf("the post finished (status %d) while the pull request's lock was held", status)
		case <-deadline:
			t.Fatal("the post never waited on the pull request's lock")
		case <-tick.C:
			var waiters int
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiters); err != nil {
				t.Fatalf("query pg_locks: %v", err)
			}
			if waiters > 0 {
				return
			}
		}
	}
}

// TestPostReviewVerdict_PlatformShadowSightingsStayOutOfTheLiveEra proves a
// verdict suppressed by NARVI_SHADOW_MODE never brings a finding into the
// live era, even on an activated repository whose promotion predates it:
// once the switch is off on the same database, the first live verdict
// carries nothing of what the suppressed one reported.
func TestPostReviewVerdict_PlatformShadowSightingsStayOutOfTheLiveEra(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/platform-shadow"
	const description = "Drops the retry budget on reconnect."
	session := setupNamedRepoReviewSession(ctx, t, rig, "acme", "platform-shadow", 243)
	promoted, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repoFullName, true)
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	seedPreparedTurn(ctx, t, rig, session.ID, "sha-platform-shadow", "shadow-mode-turn", liveStamp(promoted))

	shadowMode := chi.NewRouter()
	shadowMode.Post("/sessions/{sessionID}/review/verdict", httpapi.PostReviewVerdict(rig.pool, rig.sandboxes, rig.sessions, rig.prSessions, rig.repoSettings, rig.reviewFindings, rig.sentinelFixes, rig.outbox, rig.reviewVerdicts, rig.turns, rig.events, rig.botHandle, rig.outbound, rig.githubSwitches, rig.diffFetcher, rig.positionResolver, platform.DefaultTimeouts(), true))
	server := httptest.NewServer(shadowMode)
	defer server.Close()
	shadowRig := rig
	shadowRig.server = server
	report := openFindingsVerdictJSON("low", "["+findingJSON("high", "internal/net/conn.go", description)+"]", "")
	if status, _ := postReviewVerdict(t, shadowRig, session.ID.String(), "sandbox-bearer-token", "1", "shadow-mode-turn", report); status != http.StatusCreated {
		t.Fatalf("verdict under NARVI_SHADOW_MODE: status = %d", status)
	}
	if _, liveSeen, _ := findingLiveSeen(ctx, t, rig, repoFullName, 243, reviewpost.ComputeFindingIdentity(nil, "internal/net/conn.go", description)); liveSeen {
		t.Error("a verdict suppressed by NARVI_SHADOW_MODE sighted its finding live")
	}

	// The switch is off: the rig's own endpoint, same database.
	seedPreparedTurn(ctx, t, rig, session.ID, "sha-platform-shadow", "live-turn", liveStamp(promoted))
	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "live-turn", openFindingsVerdictJSON("low", "", ""))
	if status != http.StatusCreated {
		t.Fatalf("live verdict: status = %d", status)
	}
	if resp.Shippable != restdtos.PostReviewVerdictResponseShippableAuto || resp.SyncedLabel != reviewpost.LabelLowRisk {
		t.Errorf("first live verdict: Shippable %q, SyncedLabel %q; want auto, %q (nothing the suppressed verdict reported counts)", resp.Shippable, resp.SyncedLabel, reviewpost.LabelLowRisk)
	}
	if body := verdictOutboxPayload(ctx, t, rig, session.ID).Body; strings.Contains(body, description) || strings.Contains(body, "Still open from earlier reviews") {
		t.Errorf("first live body carries the suppressed verdict's finding, Body:\n%s", body)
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

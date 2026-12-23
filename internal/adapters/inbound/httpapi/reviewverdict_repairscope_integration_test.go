//go:build integration

// Integration tests for §26.1's defect class and repair scope at the
// verdict endpoint (reviewverdict.go), against real Postgres: what a
// reviewer whose turn's prompt carried the class list is refused for, what
// a published finding and its verdict's history record, what the comment
// says, and that a turn rendered before the list still posts.
package httpapi_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// postReviewVerdictRaw is postReviewVerdict returning the response body as
// text, so a test can read a refusal's message.
func postReviewVerdictRaw(t *testing.T, r testRig, sessionID, bearer, gen, dispatchMessageID, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, r.server.URL+"/sessions/"+sessionID+"/review/verdict", strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("X-Sandbox-Gen", gen)
	req.Header.Set("X-Sandbox-Dispatch-Message-Id", dispatchMessageID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the response: %v", err)
	}
	return resp.StatusCode, string(raw)
}

// repairColumns is one review_findings row's class, its version, its scope
// and its locator, "<nil>" and 0 for NULL.
type repairColumns struct {
	Class, Scope, Locator string
	Version               int32
}

// readRepairColumns reads one finding's repair columns.
func readRepairColumns(ctx context.Context, t *testing.T, rig testRig, repo string, pr int32, hash string) repairColumns {
	t.Helper()
	var c repairColumns
	if err := rig.pool.QueryRow(ctx, `SELECT COALESCE(defect_class, '<nil>'), COALESCE(defect_class_version, 0), COALESCE(repair_scope, '<nil>'), COALESCE(repair_locator, '<nil>')
		FROM review_findings WHERE repo_full_name = $1 AND pr_number = $2 AND identity_hash = $3`, repo, pr, hash).Scan(&c.Class, &c.Version, &c.Scope, &c.Locator); err != nil {
		t.Fatalf("read %s's repair columns: %v", hash, err)
	}
	return c
}

// TestPostReviewVerdict_RefusesAFindingWithoutClassOrLocator is the row's
// first exit criterion (§26.1): from a turn whose stored prompt carried the
// class list, a medium finding naming no class, and a pattern finding
// naming no locator, are refused 400 with the field named, and nothing is
// written: no finding, no verdict, no comment. One rig per case.
func TestPostReviewVerdict_RefusesAFindingWithoutClassOrLocator(t *testing.T) {
	tests := []struct {
		name    string
		finding string
		want    string
	}{
		{"a medium finding without a class", `{"severity": "medium", "filePath": "internal/queue/queue.go", "description": "Drops a message on shutdown.", "source": "primary", "repairScope": "local"}`, "defectClass"},
		{"a pattern finding without a locator", `{"severity": "high", "filePath": "internal/queue/queue.go", "description": "Drops a message on shutdown.", "source": "primary", "defectClass": "data_integrity", "repairScope": "pattern"}`, "repairLocator"},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repo := fmt.Sprintf("acme/repair-refused-%d", i)
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, int32(2690+i))
			seedRubricHeadTurn(ctx, t, rig, session.ID, "sha-repair-refused")

			status, raw := postReviewVerdictRaw(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "["+tc.finding+"]", ""))
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", status, http.StatusBadRequest)
			}
			if !strings.Contains(raw, tc.want) || !strings.Contains(raw, "findings[0]") {
				t.Errorf("the refusal %q names neither %q nor the finding", raw, tc.want)
			}
			var findings, verdicts, outboxRows int
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM review_findings WHERE repo_full_name = $1`, repo).Scan(&findings); err != nil {
				t.Fatalf("count review_findings: %v", err)
			}
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM review_verdicts WHERE repo_full_name = $1`, repo).Scan(&verdicts); err != nil {
				t.Fatalf("count review_verdicts: %v", err)
			}
			if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM outbox WHERE session_id = $1 AND kind = $2`, session.ID, string(ports.NotificationKindGitHubVerdict)).Scan(&outboxRows); err != nil {
				t.Fatalf("count verdict outbox rows: %v", err)
			}
			if findings != 0 || verdicts != 0 || outboxRows != 0 {
				t.Errorf("refused payload wrote %d findings, %d verdicts, %d verdict outbox rows; want none", findings, verdicts, outboxRows)
			}
		})
	}
}

// TestPostReviewVerdict_RecordsClassAndScope pins what a verdict whose
// turn's prompt carried the class list records and says (§26.1): each
// finding's class with the list version, its scope and a pattern's locator
// as stored (hardened), on the finding and on the verdict's history row;
// a low finding naming neither stores none; the comment tells the author
// to repair every place a pattern names, or to rethink the approach, and
// adds nothing to a local finding; and the verdict's class is what the same
// findings without a class or a scope would give.
func TestPostReviewVerdict_RecordsClassAndScope(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/repair-recorded", int32(2692)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	seedRubricHeadTurn(ctx, t, rig, session.ID, "sha-repair-recorded")

	pattern := `{"severity": "high", "filePath": "internal/queue/queue.go", "description": "Acknowledges a delivery before the write commits.", "source": "primary", "defectClass": "error_path", "repairScope": "pattern", "repairLocator": "grep -rn 'Ack(' <internal>"}`
	rethink := `{"severity": "medium", "filePath": "internal/cache/cache.go", "description": "Serves a stale entry after an eviction.", "source": "primary", "defectClass": "concurrency_ordering", "repairScope": "rethink", "repairLocator": "dropped beside rethink"}`
	local := `{"severity": "medium", "filePath": "internal/auth/token.go", "description": "Logs the refresh token.", "source": "primary", "defectClass": "authorization_identity", "repairScope": "local"}`
	low := `{"severity": "low", "filePath": "internal/util/name.go", "description": "Name the shutdown timeout.", "source": "primary"}`
	hPattern := reviewpost.ComputeFindingIdentity(nil, "internal/queue/queue.go", "Acknowledges a delivery before the write commits.")
	hRethink := reviewpost.ComputeFindingIdentity(nil, "internal/cache/cache.go", "Serves a stale entry after an eviction.")
	hLocal := reviewpost.ComputeFindingIdentity(nil, "internal/auth/token.go", "Logs the refresh token.")
	hLow := reviewpost.ComputeFindingIdentity(nil, "internal/util/name.go", "Name the shutdown timeout.")

	status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "["+pattern+","+rethink+","+local+","+low+"]", ""))
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	if string(resp.Shippable) != "needs_human" {
		t.Errorf("Shippable = %q, want needs_human: the open findings hold it, whatever their scope", resp.Shippable)
	}

	for hash, want := range map[string]repairColumns{
		hPattern: {Class: "error_path", Version: int32(review.DefectClassListVersion), Scope: "pattern", Locator: "grep -rn 'Ack(' &lt;internal&gt;"},
		hRethink: {Class: "concurrency_ordering", Version: int32(review.DefectClassListVersion), Scope: "rethink", Locator: "<nil>"},
		hLocal:   {Class: "authorization_identity", Version: int32(review.DefectClassListVersion), Scope: "local", Locator: "<nil>"},
		hLow:     {Class: "<nil>", Version: 0, Scope: "<nil>", Locator: "<nil>"},
	} {
		if got := readRepairColumns(ctx, t, rig, repo, pr, hash); got != want {
			t.Errorf("finding %s stored %+v, want %+v", hash[:12], got, want)
		}
	}

	verdicts := readVerdictRows(ctx, t, rig, repo, pr)
	if len(verdicts) != 1 {
		t.Fatalf("%d verdicts, want 1", len(verdicts))
	}
	rows, err := rig.pool.Query(ctx, `SELECT identity_hash, COALESCE(defect_class, '<nil>'), COALESCE(defect_class_version, 0), COALESCE(repair_scope, '<nil>')
		FROM review_verdict_findings WHERE verdict_id = $1::uuid`, verdicts[0].ID)
	if err != nil {
		t.Fatalf("query the history: %v", err)
	}
	history := map[string]repairColumns{}
	for rows.Next() {
		var hash string
		var c repairColumns
		if err := rows.Scan(&hash, &c.Class, &c.Version, &c.Scope); err != nil {
			rows.Close()
			t.Fatalf("scan a history row: %v", err)
		}
		history[hash] = c
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the history: %v", err)
	}
	for hash, want := range map[string]repairColumns{
		hPattern: {Class: "error_path", Version: int32(review.DefectClassListVersion), Scope: "pattern"},
		hRethink: {Class: "concurrency_ordering", Version: int32(review.DefectClassListVersion), Scope: "rethink"},
		hLocal:   {Class: "authorization_identity", Version: int32(review.DefectClassListVersion), Scope: "local"},
		hLow:     {Class: "<nil>", Version: 0, Scope: "<nil>"},
	} {
		if got := history[hash]; got != want {
			t.Errorf("history row %s = %+v, want %+v", hash[:12], got, want)
		}
	}

	body := latestVerdictOutboxBody(ctx, t, rig, session.ID)
	for _, want := range []string{
		"`internal/queue/queue.go`: Acknowledges a delivery before the write commits.\n  - _(repair every place the same cause shows: `grep -rn 'Ack(' <internal>`)_",
		"`internal/cache/cache.go`: Serves a stale entry after an eviction. _(repair: rethink the approach, not this place)_",
		"`internal/auth/token.go`: Logs the refresh token.\n",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the comment lacks %q:\n%s", want, body)
		}
	}
}

// TestPostReviewVerdict_TurnBeforeTheClassListStillPosts proves a turn
// rendered before the class list (its stored prompt carries no class
// block, here none at all) posts a medium finding naming neither a class
// nor a scope: 201, and the finding stores none, while a class outside the
// list is still refused from it.
func TestPostReviewVerdict_TurnBeforeTheClassListStillPosts(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/repair-before-list", int32(2693)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	seedHeadTurn(ctx, t, rig, session.ID, "sha-before-list", 3)

	bad := `{"severity": "medium", "filePath": "internal/queue/queue.go", "description": "Drops a message on shutdown.", "source": "primary", "defectClass": "logic"}`
	if status, raw := postReviewVerdictRaw(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "["+bad+"]", "")); status != http.StatusBadRequest || !strings.Contains(raw, "defectClass") {
		t.Fatalf("a class outside the list: status %d, body %q; want 400 naming defectClass", status, raw)
	}
	status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "["+findingJSON("medium", "internal/queue/queue.go", "Drops a message on shutdown.")+"]", ""))
	if status != http.StatusCreated {
		t.Fatalf("status = %d, want %d", status, http.StatusCreated)
	}
	hash := reviewpost.ComputeFindingIdentity(nil, "internal/queue/queue.go", "Drops a message on shutdown.")
	if got, want := readRepairColumns(ctx, t, rig, repo, pr, hash), (repairColumns{Class: "<nil>", Scope: "<nil>", Locator: "<nil>"}); got != want {
		t.Errorf("stored %+v, want %+v", got, want)
	}
}

// setTurnPrompt stores prompt (nil for none) on the session's turn
// dispatched under messageID.
func setTurnPrompt(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, messageID string, prompt *string) {
	t.Helper()
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET prompt = $3 WHERE session_id = $1 AND dispatched_message_id = $2`, sessionID, messageID, prompt); err != nil {
		t.Fatalf("store the prompt of %s: %v", messageID, err)
	}
}

// TestPostReviewVerdict_RepublicationWithoutAClassClearsIt proves the
// finding's class, its version, its scope and its locator follow its latest
// publication (migrations/000219): a finding first published classed, as a
// pattern with a locator, then re-published by a turn rendered before the
// list without any of them, stores none. A later rule (the escalation)
// depends on a publication rewriting what an earlier one recorded.
func TestPostReviewVerdict_RepublicationWithoutAClassClearsIt(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/repair-republished", int32(2694)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	const path, description = "internal/queue/queue.go", "Drops a message on shutdown."
	hash := reviewpost.ComputeFindingIdentity(nil, path, description)

	current := review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{})
	seedRefoundTurn(ctx, t, rig, session.ID, "sha-classed", "classed", true)
	setTurnPrompt(ctx, t, rig, session.ID, "classed", &current)
	classed := `{"severity": "medium", "filePath": "` + path + `", "description": "` + description + `", "source": "primary", "defectClass": "data_integrity", "repairScope": "pattern", "repairLocator": "rg -n Close"}`
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "classed", openFindingsVerdictJSON("low", "["+classed+"]", "")); status != http.StatusCreated {
		t.Fatalf("the classed publication: status %d", status)
	}
	if got, want := readRepairColumns(ctx, t, rig, repo, pr, hash), (repairColumns{Class: "data_integrity", Version: int32(review.DefectClassListVersion), Scope: "pattern", Locator: "rg -n Close"}); got != want {
		t.Fatalf("after the classed publication: %+v, want %+v", got, want)
	}

	seedRefoundTurn(ctx, t, rig, session.ID, "sha-unclassed", "unclassed", true)
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "unclassed", openFindingsVerdictJSON("low", "["+findingJSON("medium", path, description)+"]", "")); status != http.StatusCreated {
		t.Fatalf("the unclassed publication: status %d", status)
	}
	if got, want := readRepairColumns(ctx, t, rig, repo, pr, hash), (repairColumns{Class: "<nil>", Scope: "<nil>", Locator: "<nil>"}); got != want {
		t.Errorf("after a publication naming none: %+v, want every column NULL", got)
	}
}

// TestPostReviewVerdict_AReminderIsReadUnderItsOwnPrompt pins where a
// follow-up's class list comes from (§26.1, the dispatched turn's prompt):
// the follow-up re-renders the verdict block, so its payload follows that
// block. A medium finding with no class, and a low one with no source,
// posted by a follow-up whose own prompt asks for both, are refused even
// when the reminded review's prompt predates them; posted by a follow-up
// whose prompt is not stored, they are admitted even when the reminded
// review's prompt asks for both.
func TestPostReviewVerdict_AReminderIsReadUnderItsOwnPrompt(t *testing.T) {
	current := review.RenderTurnPrompt("Review this pull request.", review.PreFetchedContext{})
	reminder := review.RenderVerdictReminderPrompt(false)
	before := "Review this pull request. (an instruction rendered before the class list)"
	for i, tc := range []struct {
		name           string
		remindedPrompt *string
		followUpPrompt *string
		want           int
	}{
		{"the follow-up carries the list, the reminded review does not", &before, &reminder, http.StatusBadRequest},
		{"the reminded review carries the list, the follow-up's prompt is not stored", &current, nil, http.StatusCreated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repo := fmt.Sprintf("acme/repair-reminder-%d", i)
			prNumber := int32(2695 + i)
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, prNumber)
			reminded, followUp := seedRemindedReview(ctx, t, rig, session.ID, "sha-repair-reminded", false, true)
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET prompt = $2 WHERE id = $1`, reminded.ID, tc.remindedPrompt); err != nil {
				t.Fatalf("store the reminded review's prompt: %v", err)
			}
			if _, err := rig.pool.Exec(ctx, `UPDATE turns SET prompt = $2 WHERE id = $1`, followUp.ID, tc.followUpPrompt); err != nil {
				t.Fatalf("store the follow-up's prompt: %v", err)
			}
			for field, finding := range map[string]string{
				"defectClass": findingJSON("medium", "internal/queue/queue.go", "Drops a message on shutdown."),
				"source":      `{"severity": "low", "filePath": "internal/util/name.go", "description": "Name the drain timeout."}`,
			} {
				status, raw := postReviewVerdictRaw(t, rig, session.ID.String(), "sandbox-bearer-token", "1", followUpMessageID, openFindingsVerdictJSON("low", "["+finding+"]", ""))
				if status != tc.want {
					t.Errorf("a finding with no %s: status = %d (%s), want %d", field, status, raw, tc.want)
				}
				if tc.want == http.StatusBadRequest && !strings.Contains(raw, field) {
					t.Errorf("the refusal %q does not name %s", raw, field)
				}
			}
		})
	}
}

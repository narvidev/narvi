//go:build integration

// Integration tests for §21.5's records at the verdict endpoint
// (reviewverdict.go), against real Postgres: each verdict's kind, and each
// finding's presence in each verdict, as history (review_verdict_findings,
// migrations/000207). They only record: the last test proves the endpoint
// answers and stores the same with the history writes dropped.
package httpapi_test

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// historyRow is one review_verdict_findings row as the tests compare it.
type historyRow struct {
	Hash, Presence, Severity, Status, Standing, Source, AdditionCheck string
	First                                                             bool
}

// verdictRow is one review_verdicts row's id, kind, head and shadow flag.
type verdictRow struct {
	ID, Kind, Head string
	Shadow         bool
}

// readVerdictRows reads repo#pr's verdicts, oldest first.
func readVerdictRows(ctx context.Context, t *testing.T, rig testRig, repo string, pr int32) []verdictRow {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT id::text, COALESCE(kind, '<nil>'), head_sha, suppressed_in_shadow FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY created_at, id`, repo, pr)
	if err != nil {
		t.Fatalf("query the verdicts: %v", err)
	}
	var out []verdictRow
	for rows.Next() {
		var v verdictRow
		if err := rows.Scan(&v.ID, &v.Kind, &v.Head, &v.Shadow); err != nil {
			rows.Close()
			t.Fatalf("scan a verdict: %v", err)
		}
		out = append(out, v)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the verdicts: %v", err)
	}
	return out
}

// readHistory reads one verdict's history rows, by identity.
func readHistory(ctx context.Context, t *testing.T, rig testRig, verdictID string) map[string]historyRow {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT identity_hash, presence, severity, COALESCE(status, '<nil>'), COALESCE(standing, '<nil>'), COALESCE(source, '<nil>'), COALESCE(addition_check, '<nil>'), first_publication
		FROM review_verdict_findings WHERE verdict_id = $1::uuid`, verdictID)
	if err != nil {
		t.Fatalf("query the history: %v", err)
	}
	out := map[string]historyRow{}
	for rows.Next() {
		var r historyRow
		if err := rows.Scan(&r.Hash, &r.Presence, &r.Severity, &r.Status, &r.Standing, &r.Source, &r.AdditionCheck, &r.First); err != nil {
			rows.Close()
			t.Fatalf("scan a history row: %v", err)
		}
		out[r.Hash] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the history: %v", err)
	}
	return out
}

// countHistory counts every history row of repo's verdicts.
func countHistory(ctx context.Context, t *testing.T, rig testRig, repo string) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM review_verdict_findings f JOIN review_verdicts v ON v.id = f.verdict_id WHERE v.repo_full_name = $1`, repo).Scan(&n); err != nil {
		t.Fatalf("count the history: %v", err)
	}
	return n
}

// historyFinding is one primary finding's JSON and identity.
func historyFinding(severity, path, description string) (string, string) {
	return findingJSON(severity, path, description), reviewpost.ComputeFindingIdentity(nil, path, description)
}

// TestPostReviewVerdict_FindingHistoryIsWhatEachVerdictRecorded is the
// row's exit (§21.5): adjacent whole verdicts of one pull request compare
// finding by finding from what each recorded at the time. V1 reports F1
// high and F2 low, both first published; F1 is rebutted; V2 restates F2 at
// medium and reports F3; V3 reports nothing and counts F2 and F3 still
// open. F1 is absent from V2 and V3 (rebutted, held by nothing), never
// "dropped". F2's fix is applied afterwards: every verdict's rows read as
// they were recorded, not as the findings stand now.
func TestPostReviewVerdict_FindingHistoryIsWhatEachVerdictRecorded(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/finding-history", int32(207)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	f1, h1 := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
	f2Low, h2 := historyFinding("low", "internal/queue/queue.go", "Drops a message on shutdown.")
	f2Medium, _ := historyFinding("medium", "internal/queue/queue.go", "Drops a message on shutdown.")
	f3, h3 := historyFinding("high", "internal/cache/cache.go", "Serves a stale entry after an eviction.")
	post := func(head, messageID, findings string) {
		t.Helper()
		seedRefoundTurn(ctx, t, rig, session.ID, head, messageID, true)
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, openFindingsVerdictJSON("low", findings, "")); status != http.StatusCreated {
			t.Fatalf("post at %s: status %d", head, status)
		}
	}
	findings := narvipg.NewReviewFindingStore(rig.pool)

	post("sha-v1", "v1", "["+f1+","+f2Low+"]")
	if _, err := findings.MarkRebutted(ctx, repo, pr, h1, "The value is redacted before this call.", pgtype.UUID{}); err != nil {
		t.Fatalf("rebut F1: %v", err)
	}
	post("sha-v2", "v2", "["+f2Medium+","+f3+"]")
	post("sha-v3", "v3", "")
	if _, err := findings.MarkFixApplied(ctx, repo, pr, h2, ""); err != nil {
		t.Fatalf("apply F2's fix: %v", err)
	}

	verdicts := readVerdictRows(ctx, t, rig, repo, pr)
	if len(verdicts) != 3 {
		t.Fatalf("%d verdicts, want 3", len(verdicts))
	}
	for i, head := range []string{"sha-v1", "sha-v2", "sha-v3"} {
		if verdicts[i].Head != head || verdicts[i].Kind != "whole" {
			t.Errorf("verdict %d: head %s, kind %s; want %s, whole", i+1, verdicts[i].Head, verdicts[i].Kind, head)
		}
	}
	none := "<nil>"
	want := []map[string]historyRow{
		{
			h1: {h1, "reported", "high", "open", "blocking", "primary", none, true},
			h2: {h2, "reported", "low", "open", "blocking", "primary", none, true},
		},
		{
			h2: {h2, "reported", "medium", "open", "blocking", "primary", none, false},
			h3: {h3, "reported", "high", "open", "blocking", "primary", none, true},
		},
		{
			h2: {h2, "carried_over", "medium", "open", "blocking", none, none, false},
			h3: {h3, "carried_over", "high", "open", "blocking", none, none, false},
		},
	}
	for i, v := range verdicts {
		if got := readHistory(ctx, t, rig, v.ID); !reflect.DeepEqual(got, want[i]) {
			t.Errorf("verdict %d's history =\n%+v\nwant\n%+v", i+1, got, want[i])
		}
	}
}

// TestPostReviewVerdict_RecordsKind pins the kind the endpoint records
// (§21.1b's one rule, reviewverdict.KindOf): a review attempt's verdict is
// whole; a follow-up mention's turn, never a review attempt whether it asks
// for the whole pull request or a part, gives unknown; a reminder's verdict
// takes the reminded attempt's kind, not the follow-up's.
func TestPostReviewVerdict_RecordsKind(t *testing.T) {
	for i, tc := range []struct {
		name     string
		reminder bool
		attempt  bool
		want     string
	}{
		{"a review attempt", false, true, "whole"},
		{"a follow-up mention's turn", false, false, "unknown"},
		{"a reminder of a review attempt", true, false, "whole"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			repo, pr := fmt.Sprintf("acme/verdict-kind-%d", i), int32(220+i)
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
			messageID := "kind-turn"
			if tc.reminder {
				seedRemindedReview(ctx, t, rig, session.ID, "sha-kind", false, true)
				messageID = followUpMessageID
			} else {
				seedRefoundTurn(ctx, t, rig, session.ID, "sha-kind", messageID, tc.attempt)
			}
			if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, validVerdictRequestJSON()); status != http.StatusCreated {
				t.Fatalf("status %d, want 201", status)
			}
			verdicts := readVerdictRows(ctx, t, rig, repo, pr)
			if len(verdicts) != 1 || verdicts[0].Kind != tc.want {
				t.Fatalf("verdicts = %+v, want one of kind %s", verdicts, tc.want)
			}
		})
	}
}

// TestPostReviewVerdict_HistoryMarksEachVerdict pins which verdicts write
// history and what marks each (§21.5): a verdict delivered in shadow
// writes it and its row is the one marked suppressed; the counter-review's
// addition records its source and the server's check; a verdict whose turn
// recorded no head gets no row and writes no history, though its findings
// are stored; a second verdict of the same attempt writes its own rows.
func TestPostReviewVerdict_HistoryMarksEachVerdict(t *testing.T) {
	t.Run("a verdict delivered in shadow", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		const repo, pr = "acme/history-shadow", int32(230)
		session := setupNamedRepoReviewSession(ctx, t, rig, "acme", "history-shadow", pr)
		if _, err := rig.repoSettings.UpsertLiveEgressEnabled(ctx, repo, false); err != nil {
			t.Fatalf("put the repository in shadow: %v", err)
		}
		finding, hash := historyFinding("high", "internal/auth/log.go", "Leaks the session token into the access log.")
		seedRefoundTurn(ctx, t, rig, session.ID, "sha-shadow", "shadow-turn", true)
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "shadow-turn", openFindingsVerdictJSON("low", "["+finding+"]", "")); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		verdicts := readVerdictRows(ctx, t, rig, repo, pr)
		if len(verdicts) != 1 || !verdicts[0].Shadow {
			t.Fatalf("verdicts = %+v, want one marked suppressed in shadow", verdicts)
		}
		if got := readHistory(ctx, t, rig, verdicts[0].ID); got[hash].Presence != "reported" {
			t.Errorf("the shadow verdict's history = %+v, want its finding reported", got)
		}
	})

	t.Run("the counter-review's addition", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		const repo, pr = "acme/history-addition", int32(231)
		session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
		seedProcessingDeepPathTurn(ctx, t, rig, session.ID, "sha-history-addition", 1)
		seedFactCheck(ctx, t, rig, session.ID, "fc-first")
		seedCounterReview(ctx, t, rig, session.ID, "cr")
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, deepVerdictWithAdditionsJSON(t, "", 0)); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		verdicts := readVerdictRows(ctx, t, rig, repo, pr)
		if len(verdicts) != 1 {
			t.Fatalf("%d verdicts, want 1", len(verdicts))
		}
		got := readHistory(ctx, t, rig, verdicts[0].ID)
		primary := got[reviewpost.ComputeFindingIdentity(nil, "internal/retry/retry.go", additionsPrimaryDescription)]
		added := got[reviewpost.ComputeFindingIdentity(nil, "internal/retry/retry.go", additionsAddedDescription)]
		if primary.Source != "primary" || primary.AdditionCheck != "<nil>" {
			t.Errorf("the primary finding's row = %+v, want source primary and no check", primary)
		}
		if added.Source != "counter_review" || added.AdditionCheck != "not_run" || added.Presence != "reported" {
			t.Errorf("the addition's row = %+v, want reported, source counter_review, check not_run", added)
		}
	})

	t.Run("a verdict whose turn recorded no head", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		const repo, pr = "acme/history-headless", int32(232)
		session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
		seedDispatchedTurn(ctx, t, rig, session.ID)
		finding, hash := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
		if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, openFindingsVerdictJSON("low", "["+finding+"]", "")); status != http.StatusCreated {
			t.Fatalf("status %d, want 201", status)
		}
		if verdicts := readVerdictRows(ctx, t, rig, repo, pr); len(verdicts) != 0 {
			t.Errorf("verdicts = %+v, want none for a turn with no head", verdicts)
		}
		if n := countHistory(ctx, t, rig, repo); n != 0 {
			t.Errorf("%d history rows, want none", n)
		}
		if _, err := narvipg.NewReviewFindingStore(rig.pool).Get(ctx, repo, pr, hash); err != nil {
			t.Errorf("the finding was not stored: %v", err)
		}
	})

	t.Run("two verdicts of one attempt", func(t *testing.T) {
		rig := newTestRig(t)
		ctx := context.Background()
		const repo, pr = "acme/history-same-attempt", int32(233)
		session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
		seedRefoundTurn(ctx, t, rig, session.ID, "sha-same-attempt", "same-attempt", true)
		first, h1 := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
		second, h2 := historyFinding("medium", "internal/queue/queue.go", "Drops a message on shutdown.")
		for _, body := range []string{"[" + first + "]", "[" + second + "]"} {
			if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "same-attempt", openFindingsVerdictJSON("low", body, "")); status != http.StatusCreated {
				t.Fatalf("status %d, want 201", status)
			}
		}
		verdicts := readVerdictRows(ctx, t, rig, repo, pr)
		if len(verdicts) != 2 {
			t.Fatalf("%d verdicts, want 2", len(verdicts))
		}
		if got := readHistory(ctx, t, rig, verdicts[0].ID); len(got) != 1 || got[h1].Presence != "reported" {
			t.Errorf("the first verdict's history = %+v, want F1 reported alone", got)
		}
		if got := readHistory(ctx, t, rig, verdicts[1].ID); len(got) != 2 || got[h2].Presence != "reported" || got[h1].Presence != "carried_over" {
			t.Errorf("the second verdict's history = %+v, want F2 reported and F1 carried over", got)
		}
	})
}

// TestPostReviewVerdict_HistoryRollsBackWithTheVerdict proves the history is
// written in the verdict's own transaction: when a write after it fails
// (the review-check outbox row, refused by a trigger set for this test),
// the request fails and leaves no verdict, no history and no finding.
func TestPostReviewVerdict_HistoryRollsBackWithTheVerdict(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/history-rollback", int32(234)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	seedRefoundTurn(ctx, t, rig, session.ID, "sha-rollback", "rollback-turn", true)
	for _, stmt := range []string{
		`CREATE FUNCTION history_test_refuse_outbox() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused for the history rollback test'; END $$`,
		fmt.Sprintf(`CREATE TRIGGER history_test_refuse_outbox BEFORE INSERT ON outbox FOR EACH ROW WHEN (NEW.session_id = '%s'::uuid) EXECUTE FUNCTION history_test_refuse_outbox()`, session.ID.String()),
	} {
		if _, err := rig.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("set the refusal: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS history_test_refuse_outbox ON outbox`)
		_, _ = rig.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS history_test_refuse_outbox()`)
	})
	finding, hash := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "rollback-turn", openFindingsVerdictJSON("low", "["+finding+"]", "")); status != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500 from the refused outbox write", status)
	}
	if verdicts := readVerdictRows(ctx, t, rig, repo, pr); len(verdicts) != 0 {
		t.Errorf("verdicts = %+v, want none", verdicts)
	}
	if n := countHistory(ctx, t, rig, repo); n != 0 {
		t.Errorf("%d history rows, want none", n)
	}
	if _, err := narvipg.NewReviewFindingStore(rig.pool).Get(ctx, repo, pr, hash); err == nil {
		t.Error("the finding was stored, want it rolled back")
	}
}

// TestPostReviewVerdict_HistoryChangesNoAnswer proves the history only
// records: the same verdicts posted to two pull requests, one of them with
// every history write dropped by a trigger set for this test, answer the
// same responses and leave the same review_findings rows and the same
// verdict classes; only the first has history.
func TestPostReviewVerdict_HistoryChangesNoAnswer(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const withHistory, withoutHistory = "acme/history-on", "acme/history-off"
	for _, stmt := range []string{
		fmt.Sprintf(`CREATE FUNCTION history_test_drop_rows() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
			IF EXISTS (SELECT 1 FROM review_verdicts WHERE id = NEW.verdict_id AND repo_full_name = '%s') THEN RETURN NULL; END IF;
			RETURN NEW; END $$`, withoutHistory),
		`CREATE TRIGGER history_test_drop_rows BEFORE INSERT ON review_verdict_findings FOR EACH ROW EXECUTE FUNCTION history_test_drop_rows()`,
	} {
		if _, err := rig.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("set the drop: %v", err)
		}
	}
	t.Cleanup(func() {
		_, _ = rig.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS history_test_drop_rows ON review_verdict_findings`)
		_, _ = rig.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS history_test_drop_rows()`)
	})
	f1, h1 := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
	f2Low, _ := historyFinding("low", "internal/queue/queue.go", "Drops a message on shutdown.")
	f2Medium, _ := historyFinding("medium", "internal/queue/queue.go", "Drops a message on shutdown.")
	f3, _ := historyFinding("high", "internal/cache/cache.go", "Serves a stale entry after an eviction.")
	type outcome struct {
		responses []restdtos.PostReviewVerdictResponse
		findings  []string
		classes   []string
	}
	run := func(repo string, pr int32) outcome {
		t.Helper()
		session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
		var o outcome
		for i, step := range []struct{ head, findings string }{
			{"sha-1", "[" + f1 + "," + f2Low + "]"},
			{"sha-2", "[" + f2Medium + "," + f3 + "]"},
			{"sha-3", ""},
		} {
			if i == 1 {
				if _, err := narvipg.NewReviewFindingStore(rig.pool).MarkRebutted(ctx, repo, pr, h1, "Redacted before this call.", pgtype.UUID{}); err != nil {
					t.Fatalf("rebut F1 on %s: %v", repo, err)
				}
			}
			messageID := fmt.Sprintf("%s-%d", repo, i)
			seedRefoundTurn(ctx, t, rig, session.ID, step.head, messageID, true)
			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, openFindingsVerdictJSON("low", step.findings, ""))
			if status != http.StatusCreated {
				t.Fatalf("%s post %d: status %d", repo, i+1, status)
			}
			o.responses = append(o.responses, resp)
		}
		rows, err := rig.pool.Query(ctx, `SELECT concat_ws('|', identity_hash, severity, status, COALESCE(reported_source, '-'), COALESCE(addition_check, '-'), severity_rubric, rubric_blocking, COALESCE(could_not_read_kind, '-'), COALESCE(last_seen_head_sha, '-'), live_seen_at IS NULL, first_seen_at <= last_seen_at)
			FROM review_findings WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY identity_hash`, repo, pr)
		if err != nil {
			t.Fatalf("query %s's findings: %v", repo, err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				t.Fatalf("scan a finding: %v", err)
			}
			o.findings = append(o.findings, s)
		}
		rows.Close()
		rows, err = rig.pool.Query(ctx, `SELECT concat_ws('|', head_sha, shippable, risk_level, COALESCE(reported_risk_level, '-'), COALESCE(shippable_blockers::text, '-'), COALESCE(kind, '-')) FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY created_at, id`, repo, pr)
		if err != nil {
			t.Fatalf("query %s's verdicts: %v", repo, err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				rows.Close()
				t.Fatalf("scan a verdict: %v", err)
			}
			o.classes = append(o.classes, s)
		}
		rows.Close()
		return o
	}
	on := run(withHistory, 240)
	off := run(withoutHistory, 241)

	if !reflect.DeepEqual(on.responses, off.responses) {
		t.Errorf("responses differ:\nwith history    %+v\nwithout history %+v", on.responses, off.responses)
	}
	if !reflect.DeepEqual(on.findings, off.findings) {
		t.Errorf("review_findings differ:\nwith history    %v\nwithout history %v", on.findings, off.findings)
	}
	if !reflect.DeepEqual(on.classes, off.classes) {
		t.Errorf("verdict rows differ:\nwith history    %v\nwithout history %v", on.classes, off.classes)
	}
	if n := countHistory(ctx, t, rig, withHistory); n == 0 {
		t.Error("the pull request with history wrote none: the comparison proves nothing")
	}
	if n := countHistory(ctx, t, rig, withoutHistory); n != 0 {
		t.Errorf("the pull request without history wrote %d rows: the drop did not hold", n)
	}
}

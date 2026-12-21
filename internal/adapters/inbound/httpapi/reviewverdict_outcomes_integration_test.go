//go:build integration

// Integration tests for the outcomes a review states about the findings its
// turn's already-answered block listed (§22.1.2's amendment), at the verdict
// endpoint (reviewverdict.go), against real Postgres: each outcome is
// matched against the set the attributed turn was given
// (turns.review_given_findings, the reminded turn's for a reminder) and
// recorded in the verdict's finding history (review_verdict_findings.outcome
// and the answered presence); an outcome naming no finding the turn was
// given is ignored and logged. Outcomes are recorded, never acted on: the
// last test proves the endpoint answers and stores the same with and
// without them, but for the recorded outcomes.
package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/domain/reviewpost"
)

// ignoredOutcomesLog is the endpoint's log line for ignored outcomes.
const ignoredOutcomesLog = "httpapi: review-verdict: ignoring finding outcomes that name no finding the verdict's turn was given, or more than one; they are recorded nowhere"

// outcomeRow is one review_verdict_findings row with its outcome.
type outcomeRow struct {
	Presence, Severity, Status, Standing, Outcome string
}

// readOutcomeHistory reads one verdict's history rows, by identity, with
// their outcomes.
func readOutcomeHistory(ctx context.Context, t *testing.T, rig testRig, verdictID string) map[string]outcomeRow {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT identity_hash, presence, severity, COALESCE(status, '<nil>'), COALESCE(standing, '<nil>'), COALESCE(outcome, '<nil>')
		FROM review_verdict_findings WHERE verdict_id = $1::uuid`, verdictID)
	if err != nil {
		t.Fatalf("query the history: %v", err)
	}
	out := map[string]outcomeRow{}
	for rows.Next() {
		var hash string
		var r outcomeRow
		if err := rows.Scan(&hash, &r.Presence, &r.Severity, &r.Status, &r.Standing, &r.Outcome); err != nil {
			rows.Close()
			t.Fatalf("scan a history row: %v", err)
		}
		out[hash] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the history: %v", err)
	}
	return out
}

// withOutcomes is body carrying findingOutcomes, one fixed entry per id;
// body unchanged when ids is empty.
func withOutcomes(body string, ids ...string) string {
	if len(ids) == 0 {
		return body
	}
	entries := make([]string, len(ids))
	for i, id := range ids {
		entries[i] = `{"id": "` + id + `", "outcome": "fixed"}`
	}
	return strings.Replace(body, `"factCheck": "done",`, `"findingOutcomes": [`+strings.Join(entries, ", ")+`],
		"factCheck": "done",`, 1)
}

// setGiven records given as the set turnMessageID's turn was given in its
// already-answered block, as a review lane records it at the insert.
func setGiven(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, turnMessageID string, given []string) {
	t.Helper()
	tag, err := rig.pool.Exec(ctx, `UPDATE turns SET review_given_findings = $3 WHERE session_id = $1 AND dispatched_message_id = $2`, sessionID, turnMessageID, given)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the given set of %s: %v (%d rows)", turnMessageID, err, tag.RowsAffected())
	}
}

// findingStatus reads one finding's stored status.
func findingStatus(ctx context.Context, t *testing.T, rig testRig, repo string, pr int32, hash string) string {
	t.Helper()
	f, err := narvipg.NewReviewFindingStore(rig.pool).Get(ctx, repo, pr, hash)
	if err != nil {
		t.Fatalf("read finding %s: %v", hash, err)
	}
	return f.Status
}

// warningLog records JSON log lines for a test to read.
type warningLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *warningLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// entries is every line logged with msg.
func (l *warningLog) entries(t *testing.T, msg string) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var found []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(l.buf.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == msg {
			found = append(found, entry)
		}
	}
	return found
}

// captureWarnings swaps the default logger for one that records warnings
// as JSON lines, restored when t ends. Not parallel-safe.
func captureWarnings(t *testing.T) *warningLog {
	t.Helper()
	logs := &warningLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return logs
}

// TestPostReviewVerdict_RecordsOutcomes pins where a verdict's outcomes go
// (§22.1.2's amendment). V1 reports F1, F2 and F3; F2 is rebutted. V2's
// turn was given F1 and F2 only; V2 reports F4 and states F1, F2 and F3
// fixed, with an id that names nothing. F1's carried-over row records its
// outcome; F2, dismissed, neither reported nor carried over, gets an
// answered row with it; F3, a real finding of the pull request the turn was
// not given, and the id naming nothing, are ignored, logged with their ids,
// and recorded nowhere. No status changes.
func TestPostReviewVerdict_RecordsOutcomes(t *testing.T) {
	logs := captureWarnings(t)
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/finding-outcomes", int32(238)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	f1, h1 := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
	f2, h2 := historyFinding("high", "internal/queue/queue.go", "Drops a message on shutdown.")
	f3, h3 := historyFinding("medium", "internal/cache/cache.go", "Serves a stale entry after an eviction.")
	f4, h4 := historyFinding("high", "internal/retry/retry.go", "Retries without a bound.")

	seedRefoundTurn(ctx, t, rig, session.ID, "sha-1", "v1", true)
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "v1", openFindingsVerdictJSON("low", "["+f1+","+f2+","+f3+"]", "")); status != http.StatusCreated {
		t.Fatalf("V1: status %d", status)
	}
	if _, err := narvipg.NewReviewFindingStore(rig.pool).MarkRebutted(ctx, repo, pr, h2, "Shutdown drains the queue first.", pgtype.UUID{}); err != nil {
		t.Fatalf("rebut F2: %v", err)
	}
	seedRefoundTurn(ctx, t, rig, session.ID, "sha-2", "v2", true)
	setGiven(ctx, t, rig, session.ID, "v2", []string{h1, h2})
	body := withOutcomes(openFindingsVerdictJSON("low", "["+f4+"]", ""), h1[:12], h2[:12], h3[:12], "cccccccccccc")
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "v2", body); status != http.StatusCreated {
		t.Fatalf("V2: status %d", status)
	}

	verdicts := readVerdictRows(ctx, t, rig, repo, pr)
	if len(verdicts) != 2 {
		t.Fatalf("%d verdicts, want 2", len(verdicts))
	}
	none := "<nil>"
	if got := readOutcomeHistory(ctx, t, rig, verdicts[0].ID); got[h1].Outcome != none || got[h2].Outcome != none || got[h3].Outcome != none {
		t.Errorf("V1 stated no outcome, its history = %+v", got)
	}
	want := map[string]outcomeRow{
		h4: {"reported", "high", "open", "blocking", none},
		h1: {"carried_over", "high", "open", "blocking", "fixed"},
		h3: {"carried_over", "medium", "open", "blocking", none},
		h2: {"answered", "high", "rebutted", "dismissed", "fixed"},
	}
	if got := readOutcomeHistory(ctx, t, rig, verdicts[1].ID); !reflect.DeepEqual(got, want) {
		t.Errorf("V2's history =\n%+v\nwant\n%+v", got, want)
	}
	for hash, status := range map[string]string{h1: "open", h2: "rebutted", h3: "open", h4: "open"} {
		if got := findingStatus(ctx, t, rig, repo, pr, hash); got != status {
			t.Errorf("finding %s is %s after the outcomes, want %s, unchanged", hash[:12], got, status)
		}
	}
	entries := logs.entries(t, ignoredOutcomesLog)
	if len(entries) != 1 {
		t.Fatalf("%d ignored-outcome log lines, want 1 (V2's)", len(entries))
	}
	ids, _ := json.Marshal(entries[0]["ignored_ids"])
	if entries[0]["ignored"] != float64(2) || string(ids) != fmt.Sprintf(`["%s","cccccccccccc"]`, h3[:12]) {
		t.Errorf("the ignored-outcome log line = %+v, want 2 ignored, %s and cccccccccccc", entries[0], h3[:12])
	}
}

// TestPostReviewVerdict_OutcomesOfAReminderUseTheRemindedTurnsSet: a
// verdict posted by the follow-up that reminds a review is matched against
// the reminded turn's set, the review that was given the block, never the
// follow-up's own: F1, in the reminded set, is recorded; F2, in the
// follow-up's set only, is ignored.
func TestPostReviewVerdict_OutcomesOfAReminderUseTheRemindedTurnsSet(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const repo, pr = "acme/finding-outcomes-reminder", int32(239)
	session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
	f1, h1 := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
	f2, h2 := historyFinding("high", "internal/queue/queue.go", "Drops a message on shutdown.")
	seedRefoundTurn(ctx, t, rig, session.ID, "sha-1", "v1", true)
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", "v1", openFindingsVerdictJSON("low", "["+f1+","+f2+"]", "")); status != http.StatusCreated {
		t.Fatalf("V1: status %d", status)
	}
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET status = 'completed', completed_at = now() WHERE session_id = $1 AND status = 'processing'`, session.ID); err != nil {
		t.Fatalf("end V1's turn: %v", err)
	}
	reminded, followUp := seedRemindedReview(ctx, t, rig, session.ID, "sha-2", false, true)
	if _, err := rig.pool.Exec(ctx, `UPDATE turns SET review_given_findings = CASE WHEN id = $1 THEN $3::text[] ELSE $4::text[] END WHERE id IN ($1, $2)`, reminded.ID, followUp.ID, []string{h1}, []string{h2}); err != nil {
		t.Fatalf("record the given sets: %v", err)
	}
	if status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", followUpMessageID, withOutcomes(validVerdictRequestJSON(), h1[:12], h2[:12])); status != http.StatusCreated {
		t.Fatalf("the follow-up's verdict: status %d", status)
	}
	verdicts := readVerdictRows(ctx, t, rig, repo, pr)
	if len(verdicts) != 2 || verdicts[1].Head != "sha-2" {
		t.Fatalf("verdicts = %+v, want V1 and the reminded review's at sha-2", verdicts)
	}
	got := readOutcomeHistory(ctx, t, rig, verdicts[1].ID)
	if got[h1].Outcome != "fixed" || got[h2].Outcome != "<nil>" {
		t.Errorf("the reminder's history = %+v, want F1's outcome recorded (the reminded turn's set) and F2's not (the follow-up's)", got)
	}
}

// verdictComment is one github_verdict outbox payload's review, the
// comment and its event and label risk, without the pull request it names.
type verdictComment struct {
	Event     string `json:"event"`
	Body      string `json:"body"`
	RiskLevel string `json:"risk_level"`
}

// TestPostReviewVerdict_OutcomesChangeNoAnswer proves the outcomes are only
// recorded: the same three verdicts, their turns given the same sets,
// posted to two pull requests, with findingOutcomes on one and none on the
// other, answer the same responses, leave the same review_findings rows,
// the same verdict rows (class, risk, blockers, kind) and the same posted
// comments but for the line that counts the outcomes each ignored (§22.1.2:
// one per verdict here, an id that names nothing its turn was given), and
// the same history rows once the first's outcomes and answered rows are set
// aside -- and the first did record outcomes.
func TestPostReviewVerdict_OutcomesChangeNoAnswer(t *testing.T) {
	rig := newTestRig(t)
	ctx := context.Background()
	const withOutcomesRepo, withoutOutcomesRepo = "acme/outcomes-on", "acme/outcomes-off"
	f1, h1 := historyFinding("high", "internal/auth/token.go", "Logs the refresh token.")
	f2Low, h2 := historyFinding("low", "internal/queue/queue.go", "Drops a message on shutdown.")
	f2Medium, _ := historyFinding("medium", "internal/queue/queue.go", "Drops a message on shutdown.")
	f3, h3 := historyFinding("high", "internal/cache/cache.go", "Serves a stale entry after an eviction.")
	type result struct {
		responses []restdtos.PostReviewVerdictResponse
		findings  []string
		classes   []string
		comments  []verdictComment
		history   []map[string]outcomeRow
	}
	run := func(repo string, outcomes bool) result {
		t.Helper()
		const pr = int32(240)
		session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
		var r result
		for i, step := range []struct {
			head, findings string
			given          []string
			ids            []string
		}{
			{"sha-1", "[" + f1 + "," + f2Low + "]", []string{}, []string{"cccccccccccc"}},
			{"sha-2", "[" + f2Medium + "," + f3 + "]", []string{h1, h2}, []string{h1[:12], h2[:12], "dddddddddddd"}},
			{"sha-3", "", []string{h2, h3}, []string{h2[:12], h3[:12], h1[:12]}},
		} {
			if i == 1 {
				if _, err := narvipg.NewReviewFindingStore(rig.pool).MarkRebutted(ctx, repo, pr, h1, "Redacted before this call.", pgtype.UUID{}); err != nil {
					t.Fatalf("rebut F1 on %s: %v", repo, err)
				}
			}
			messageID := fmt.Sprintf("%s-%d", repo, i)
			seedRefoundTurn(ctx, t, rig, session.ID, step.head, messageID, true)
			setGiven(ctx, t, rig, session.ID, messageID, step.given)
			body := openFindingsVerdictJSON("low", step.findings, "")
			if outcomes {
				body = withOutcomes(body, step.ids...)
			}
			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", messageID, body)
			if status != http.StatusCreated {
				t.Fatalf("%s post %d: status %d", repo, i+1, status)
			}
			r.responses = append(r.responses, resp)
		}
		query := func(q string, args ...any) []string {
			t.Helper()
			rows, err := rig.pool.Query(ctx, q, args...)
			if err != nil {
				t.Fatalf("query %s: %v", repo, err)
			}
			var out []string
			for rows.Next() {
				var s string
				if err := rows.Scan(&s); err != nil {
					rows.Close()
					t.Fatalf("scan %s: %v", repo, err)
				}
				out = append(out, s)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				t.Fatalf("read %s: %v", repo, err)
			}
			return out
		}
		r.findings = query(`SELECT concat_ws('|', identity_hash, severity, status, COALESCE(reported_source, '-'), COALESCE(addition_check, '-'), severity_rubric, rubric_blocking, COALESCE(could_not_read_kind, '-'), COALESCE(last_seen_head_sha, '-'), COALESCE(rebutted_head_sha, '-'), live_seen_at IS NULL)
			FROM review_findings WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY identity_hash`, repo, pr)
		r.classes = query(`SELECT concat_ws('|', head_sha, shippable, risk_level, COALESCE(reported_risk_level, '-'), COALESCE(shippable_blockers::text, '-'), COALESCE(kind, '-')) FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY created_at, id`, repo, pr)
		for _, payload := range query(`SELECT payload::text FROM outbox WHERE session_id = $1 AND kind = 'github_verdict' ORDER BY created_at, id`, session.ID) {
			var c verdictComment
			if err := json.Unmarshal([]byte(payload), &c); err != nil {
				t.Fatalf("decode a comment of %s: %v", repo, err)
			}
			r.comments = append(r.comments, c)
		}
		for _, v := range readVerdictRows(ctx, t, rig, repo, pr) {
			r.history = append(r.history, readOutcomeHistory(ctx, t, rig, v.ID))
		}
		return r
	}
	on := run(withOutcomesRepo, true)
	off := run(withoutOutcomesRepo, false)

	if !reflect.DeepEqual(on.responses, off.responses) {
		t.Errorf("responses differ:\nwith outcomes    %+v\nwithout outcomes %+v", on.responses, off.responses)
	}
	if !reflect.DeepEqual(on.findings, off.findings) {
		t.Errorf("review_findings differ:\nwith outcomes    %v\nwithout outcomes %v", on.findings, off.findings)
	}
	if !reflect.DeepEqual(on.classes, off.classes) {
		t.Errorf("verdict rows differ:\nwith outcomes    %v\nwithout outcomes %v", on.classes, off.classes)
	}
	const ignoredLine = "\n**Outcomes ignored (1):** this review stated an outcome for a finding it was not given; nothing changed for it.\n"
	for i := range on.comments {
		if strings.Count(on.comments[i].Body, ignoredLine) != 1 {
			t.Errorf("comment %d does not count its one ignored outcome once:\n%s", i+1, on.comments[i].Body)
		}
		on.comments[i].Body = strings.Replace(on.comments[i].Body, ignoredLine, "", 1)
	}
	if len(on.comments) != 3 || !reflect.DeepEqual(on.comments, off.comments) {
		t.Errorf("posted comments differ (%d with outcomes, %d without):\nwith outcomes    %+v\nwithout outcomes %+v", len(on.comments), len(off.comments), on.comments, off.comments)
	}
	recorded := 0
	stripped := make([]map[string]outcomeRow, len(on.history))
	for i, rows := range on.history {
		stripped[i] = map[string]outcomeRow{}
		for hash, row := range rows {
			if row.Outcome != "<nil>" {
				recorded++
			}
			if row.Presence == string(reviewpost.PresenceAnswered) {
				continue
			}
			row.Outcome = "<nil>"
			stripped[i][hash] = row
		}
	}
	if !reflect.DeepEqual(stripped, off.history) {
		t.Errorf("history rows differ beyond the outcomes:\nwith outcomes, set aside %+v\nwithout outcomes         %+v", stripped, off.history)
	}
	// V2 records F1 (answered, dismissed) and F2; V3 records F2 and F3;
	// V1's turn was given nothing, and every other id names nothing given.
	if recorded != 4 {
		t.Errorf("%d outcomes recorded with outcomes, want 4: the comparison proves nothing otherwise", recorded)
	}
}

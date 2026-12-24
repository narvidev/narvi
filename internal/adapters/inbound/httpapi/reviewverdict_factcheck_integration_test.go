//go:build integration

// Integration tests for the primary fact-check run's corroboration
// (technical plan §21.5, §26.6), end to end through the real verdict
// handler against real Postgres: the verdict's row records whether the
// turn's own sub-task trace shows the fact-check run the reviewer reported
// done, and nothing the endpoint answers or writes besides that column
// depends on it. The trace is seeded through seedSubTaskStart and
// seedSubTaskFinish (reviewverdict_integration_test.go), the session
// actor's own persistence path. One rig per case, as the additions tests
// do.
package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/reviewtriage"
)

// seedProcessingTurnAtDepth seeds the processing turn the verdict is
// attributed to, at depth, with its head. readable stamps the dispatch
// watermark the trace is read from; without it the turn carries its gen
// and dispatch instant but no watermark, so the trace cannot be read
// (readSubTaskTrace), and nothing else about the turn differs.
func seedProcessingTurnAtDepth(ctx context.Context, t *testing.T, r testRig, sessionID pgtype.UUID, headSHA string, depth reviewtriage.ReviewDepth, readable bool) {
	t.Helper()
	d := string(depth)
	created, err := r.turns.Create(ctx, sqlcgen.CreateTurnParams{
		SessionID:       sessionID,
		Status:          sqlcgen.TurnStatusProcessing,
		ReviewHeadSha:   &headSHA,
		IsReviewAttempt: true,
		ReviewDepth:     &d,
	})
	if err != nil {
		t.Fatalf("seed processing turn: %v", err)
	}
	gen := int32(1)
	messageID := testDispatchMessageID
	params := sqlcgen.UpdateTurnStatusParams{
		ID:                   created.ID,
		Status:               sqlcgen.TurnStatusProcessing,
		DispatchedAt:         pgtype.Timestamptz{Time: dbDispatchedAt(ctx, t, r), Valid: true},
		DispatchedSandboxGen: &gen,
		DispatchedMessageID:  &messageID,
	}
	if readable {
		watermark, err := r.events.MaxEventIDForSession(ctx, sessionID)
		if err != nil {
			t.Fatalf("read the events high-water mark: %v", err)
		}
		params.DispatchedEventID = &watermark
	}
	if _, err := r.turns.UpdateStatus(ctx, params); err != nil {
		t.Fatalf("stamp the dispatch columns: %v", err)
	}
}

// seedSubTask persists one sub-task of the trace: a start as agent and its
// finish with outcome.
func seedSubTask(ctx context.Context, t *testing.T, rig testRig, sessionID pgtype.UUID, id, agent, outcome string) {
	t.Helper()
	seedSubTaskStart(ctx, t, rig, sessionID, "msg-start-"+id, id, agent, 1)
	seedSubTaskFinish(ctx, t, rig, sessionID, "msg-finish-"+id, id, outcome, 1)
}

// lightVerdictJSON is a light-path verdict body with one low finding,
// reporting the primary fact-check run as factCheck.
func lightVerdictJSON(t *testing.T, factCheck string) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(validVerdictRequestJSON()), &body); err != nil {
		t.Fatalf("decode the verdict body: %v", err)
	}
	body["factCheck"] = factCheck
	body["findings"] = []map[string]any{
		{"severity": "low", "filePath": "internal/retry/retry.go", "description": "The retry helper's doc comment names the wrong default."},
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the verdict body: %v", err)
	}
	return string(raw)
}

// factCheckCorroborated reads the pull request's one verdict row's
// fact_check_corroborated. The rigs share one database, so the pull request
// names the row.
func factCheckCorroborated(ctx context.Context, t *testing.T, rig testRig, repo string, pr int32) *bool {
	t.Helper()
	rows, err := rig.pool.Query(ctx, `SELECT fact_check_corroborated FROM review_verdicts WHERE repo_full_name = $1 AND pr_number = $2`, repo, pr)
	if err != nil {
		t.Fatalf("read fact_check_corroborated: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[*bool])
	if err != nil || len(got) != 1 {
		t.Fatalf("read fact_check_corroborated: %d rows, %v; want one", len(got), err)
	}
	return got[0]
}

func boolOrNil(p *bool) string {
	if p == nil {
		return "NULL"
	}
	if *p {
		return "true"
	}
	return "false"
}

// TestPostReviewVerdict_RecordsFactCheckCorroboration: the verdict's row
// records whether the turn's trace shows the primary fact-check run the
// reviewer reported done -- any completed run on the light path, one that
// started before the counter-review on the deep path -- and NULL when the
// run was reported skipped or the trace cannot be read.
func TestPostReviewVerdict_RecordsFactCheckCorroboration(t *testing.T) {
	type sub struct{ id, agent, outcome string }
	fc, cr := review.FactCheckAgentName, review.CounterReviewerAgentName
	tests := []struct {
		name     string
		depth    reviewtriage.ReviewDepth
		readable bool
		trace    []sub
		body     func(t *testing.T) string
		want     string
	}{
		{"light, the trace shows the run completed", reviewtriage.DepthLight, true,
			[]sub{{"fc", fc, "completed"}}, func(t *testing.T) string { return lightVerdictJSON(t, "done") }, "true"},
		{"light, the run failed", reviewtriage.DepthLight, true,
			[]sub{{"fc", fc, "failed"}}, func(t *testing.T) string { return lightVerdictJSON(t, "done") }, "false"},
		{"light, no run in the trace", reviewtriage.DepthLight, true,
			nil, func(t *testing.T) string { return lightVerdictJSON(t, "done") }, "false"},
		{"light, reported skipped though the trace shows a run", reviewtriage.DepthLight, true,
			[]sub{{"fc", fc, "completed"}}, func(t *testing.T) string { return lightVerdictJSON(t, "skipped") }, "NULL"},
		{"light, the trace cannot be read", reviewtriage.DepthLight, false,
			[]sub{{"fc", fc, "completed"}}, func(t *testing.T) string { return lightVerdictJSON(t, "done") }, "NULL"},
		{"deep, the primary run before the counter-review", reviewtriage.DepthDeep, true,
			[]sub{{"fc", fc, "completed"}, {"cr", cr, "completed"}}, func(t *testing.T) string { return deepVerdictWithAdditionsJSON(t, "", 0) }, "true"},
		{"deep, only a fact-check after the counter-review", reviewtriage.DepthDeep, true,
			[]sub{{"cr", cr, "completed"}, {"fc", fc, "completed"}}, func(t *testing.T) string { return deepVerdictWithAdditionsJSON(t, "", 0) }, "false"},
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTestRig(t)
			ctx := context.Background()
			const repo = "acme/fact-check-corroboration"
			pr := int32(401 + i)
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
			seedProcessingTurnAtDepth(ctx, t, rig, session.ID, "sha-fact-check", tc.depth, tc.readable)
			for _, s := range tc.trace {
				seedSubTask(ctx, t, rig, session.ID, s.id, s.agent, s.outcome)
			}
			status, _ := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, tc.body(t))
			if status != http.StatusCreated {
				t.Fatalf("status = %d, want %d", status, http.StatusCreated)
			}
			if got := boolOrNil(factCheckCorroborated(ctx, t, rig, repo, pr)); got != tc.want {
				t.Errorf("fact_check_corroborated = %s, want %s", got, tc.want)
			}
		})
	}
}

// postedState is everything one verdict post answered and wrote, with the
// ids, instants, the session and the pull request's number left out: what
// the corroboration must never change.
type postedState struct {
	Status     int
	Response   any
	Verdict    map[string]any
	Findings   []map[string]any
	History    []map[string]any
	Turns      []string
	Session    string
	OutboxBody string
}

// jsonRows reads query's one jsonb column for each row.
func jsonRows(ctx context.Context, t *testing.T, rig testRig, query string, args ...any) []map[string]any {
	t.Helper()
	rows, err := rig.pool.Query(ctx, query, args...)
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	raws, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read %q: %v", query, err)
	}
	out := make([]map[string]any, 0, len(raws))
	for _, raw := range raws {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("decode a row of %q: %v", query, err)
		}
		out = append(out, m)
	}
	return out
}

// TestPostReviewVerdict_FactCheckCorroborationChangesNothing: one light
// verdict, posted against a trace that shows the fact-check run completed
// (true), one that shows it failed (false) and one that cannot be read
// (NULL), answers the same response and writes the same verdict row --
// but for that column --, the same findings, the same history, the same
// turn and session state and the same comment. Two verdicts: one with no
// finding, whose class is auto, so a class moved by the column would show,
// and one with a finding, so its rows are compared too. The column is
// recorded only.
func TestPostReviewVerdict_FactCheckCorroborationChangesNothing(t *testing.T) {
	const repo = "acme/fact-check-changes-nothing"
	cases := []struct {
		name     string
		readable bool
		outcome  string
		want     string
	}{
		{"corroborated", true, "completed", "true"},
		{"not corroborated", true, "failed", "false"},
		{"not measured", false, "completed", "NULL"},
	}
	bodies := []struct {
		name      string
		body      func(t *testing.T) string
		shippable string
		findings  int
	}{
		{"no finding", func(t *testing.T) string { return validVerdictRequestJSON() }, "auto", 0},
		{"one finding", func(t *testing.T) string { return lightVerdictJSON(t, "done") }, "", 1},
	}
	pr := int32(451)
	for _, b := range bodies {
		var states []postedState
		for _, tc := range cases {
			rig := newTestRig(t)
			ctx := context.Background()
			pr++
			session := setupReviewSessionWithSandbox(ctx, t, rig, repo, pr)
			seedProcessingTurnAtDepth(ctx, t, rig, session.ID, "sha-changes-nothing", reviewtriage.DepthLight, tc.readable)
			seedSubTask(ctx, t, rig, session.ID, "fc", review.FactCheckAgentName, tc.outcome)

			status, resp := postReviewVerdict(t, rig, session.ID.String(), "sandbox-bearer-token", "1", testDispatchMessageID, b.body(t))
			if status != http.StatusCreated {
				t.Fatalf("%s, %s: status = %d, want %d", b.name, tc.name, status, http.StatusCreated)
			}
			if got := boolOrNil(factCheckCorroborated(ctx, t, rig, repo, pr)); got != tc.want {
				t.Fatalf("%s, %s: fact_check_corroborated = %s, want %s", b.name, tc.name, got, tc.want)
			}

			verdicts := jsonRows(ctx, t, rig, `SELECT to_jsonb(v) - 'id' - 'created_at' - 'session_id' - 'attempt_id' - 'pr_number' - 'fact_check_corroborated' FROM review_verdicts v WHERE repo_full_name = $1 AND pr_number = $2`, repo, pr)
			if len(verdicts) != 1 {
				t.Fatalf("%s, %s: %d verdict rows, want 1", b.name, tc.name, len(verdicts))
			}
			rows, err := rig.pool.Query(ctx, `SELECT status::text || '/' || coalesce(end_reason, '') FROM turns WHERE session_id = $1 ORDER BY created_at, id`, session.ID)
			if err != nil {
				t.Fatal(err)
			}
			turns, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			var sessionStatus string
			if err := rig.pool.QueryRow(ctx, `SELECT status::text FROM sessions WHERE id = $1`, session.ID).Scan(&sessionStatus); err != nil {
				t.Fatal(err)
			}
			states = append(states, postedState{
				Status:   status,
				Response: resp,
				Verdict:  verdicts[0],
				Findings: jsonRows(ctx, t, rig, `SELECT to_jsonb(f) - 'id' - 'pr_number' - 'first_seen_at' - 'last_seen_at' - 'live_seen_at' FROM review_findings f WHERE repo_full_name = $1 AND pr_number = $2 ORDER BY identity_hash`, repo, pr),
				History: jsonRows(ctx, t, rig, `SELECT to_jsonb(h) - 'verdict_id' FROM review_verdict_findings h
					JOIN review_verdicts v ON v.id = h.verdict_id WHERE v.repo_full_name = $1 AND v.pr_number = $2 ORDER BY h.identity_hash`, repo, pr),
				Turns:      turns,
				Session:    sessionStatus,
				OutboxBody: strings.ReplaceAll(verdictOutboxBody(ctx, t, rig, session.ID), session.ID.String(), "<session>"),
			})
		}
		base := states[0]
		if len(base.Findings) != b.findings || len(base.History) != b.findings || base.OutboxBody == "" {
			t.Fatalf("%s: the baseline wrote %d findings, %d history rows and comment %q; want %d, %d and a comment", b.name, len(base.Findings), len(base.History), base.OutboxBody, b.findings, b.findings)
		}
		if b.shippable != "" && base.Verdict["shippable"] != b.shippable {
			t.Fatalf("%s: the baseline's class is %v, want %s, so that a class the column moved would show", b.name, base.Verdict["shippable"], b.shippable)
		}
		for i := 1; i < len(states); i++ {
			if !reflect.DeepEqual(states[i], base) {
				t.Errorf("%s, %s answered and wrote\n%+v\nwant, as %s,\n%+v", b.name, cases[i].name, states[i], cases[0].name, base)
			}
		}
	}
}

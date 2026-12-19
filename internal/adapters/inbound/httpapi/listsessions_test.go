package httpapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// This file tests the list's rendering of a facts row (listSessionsDTO,
// listActivityDTO) on synthetic rows, for what one Postgres snapshot never
// produces -- every gate at once, a turn state turn_status does not have, a
// listed session missing from the facts. The route, on real Postgres, is
// listsessions_activity_integration_test.go.

// statusChipInputs is what a row of the list carries, read from the status
// route's answer: activity, awaiting.kind, lastRun's outcome and reason.
func statusChipInputs(t *testing.T, got restdtos.SessionActivity) string {
	t.Helper()
	out := map[string]any{"activity": string(got.Activity), "awaiting": nil, "lastRun": nil}
	if got.Awaiting != nil {
		out["awaiting"] = map[string]any{"kind": string(got.Awaiting.Kind)}
	}
	if got.LastRun != nil {
		run := map[string]any{"outcome": string(got.LastRun.Outcome), "failureReason": nil}
		if got.LastRun.FailureReason != nil {
			run["failureReason"] = got.LastRun.FailureReason.Value
		}
		out["lastRun"] = run
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestListActivityDTO_EqualsTheStatusRoutes: for each facts row, the list's
// Session.activity is, value for value, the status route's activity,
// awaiting.kind and lastRun outcome and reason for the same row -- across
// every activity, every gate alone and all at once, each last run's reason
// rule, and a turn state this build does not know.
func TestListActivityDTO_EqualsTheStatusRoutes(t *testing.T) {
	t.Parallel()

	planID := pgtype.UUID{Bytes: [16]byte{0xa}, Valid: true}
	stepID := pgtype.UUID{Bytes: [16]byte{0xb}, Valid: true}
	runID := pgtype.UUID{Bytes: [16]byte{0xc}, Valid: true}
	lastTurn := pgtype.UUID{Bytes: [16]byte{0xd}, Valid: true}
	newerTurn := pgtype.UUID{Bytes: [16]byte{0xe}, Valid: true}
	since := pgtype.Timestamptz{Time: statusObservedAt.Add(-time.Minute), Valid: true}
	reason := func(r sqlcgen.SessionFailureReason) *sqlcgen.SessionFailureReason { return &r }

	type edit func(*sqlcgen.GetSessionActivityFactsRow)
	plan := func(f *sqlcgen.GetSessionActivityFactsRow) { f.AwaitingPlanID, f.AwaitingPlanSince = planID, since }
	step := func(f *sqlcgen.GetSessionActivityFactsRow) { f.AwaitingStepID, f.AwaitingStepSince = stepID, since }
	escalation := func(f *sqlcgen.GetSessionActivityFactsRow) { f.EscalatedRunID, f.EscalatedRunSince = runID, since }
	lastRun := func(status string, newest pgtype.UUID, session sqlcgen.SessionStatus, why *sqlcgen.SessionFailureReason) edit {
		return func(f *sqlcgen.GetSessionActivityFactsRow) {
			f.LastRunTurnID, f.LastRunStatus, f.NewestTurnID = lastTurn, status, newest
			f.LastRunCompletedAt = pgtype.Timestamptz{Time: statusObservedAt.Add(-time.Hour), Valid: true}
			f.SessionStatus, f.SessionFailureReason = session, why
		}
	}
	delivering := func(f *sqlcgen.GetSessionActivityFactsRow) {
		f.PrDeliveryStartedAt = pgtype.Timestamptz{Time: statusObservedAt.Add(-time.Second), Valid: true}
	}
	debounce := func(f *sqlcgen.GetSessionActivityFactsRow) {
		f.ArmedTimerNames = []string{"review_retrigger_debounce"}
		f.ArmedTimerFiresAt = []pgtype.Timestamptz{{Time: statusObservedAt.Add(time.Minute), Valid: true}}
		f.ReviewRetriggerCanFire = true
	}

	for _, tc := range []struct {
		name       string
		turnCounts string
		edits      []edit
		want       string
	}{
		{name: "no turn: idle", turnCounts: `{}`, want: `{"activity":"idle","awaiting":null,"lastRun":null}`},
		{name: "a first turn queued", turnCounts: `{"pending":1}`, want: `{"activity":"queued","awaiting":null,"lastRun":null}`},
		{name: "a first turn running", turnCounts: `{"processing":1}`, want: `{"activity":"running","awaiting":null,"lastRun":null}`},
		{name: "a later turn dispatched after a completed one", turnCounts: `{"completed":1,"dispatched":1}`, edits: []edit{lastRun("completed", newerTurn, sqlcgen.SessionStatusCompleted, nil)}, want: `{"activity":"running","awaiting":null,"lastRun":{"failureReason":null,"outcome":"completed"}}`},
		{name: "a turn state this build does not know", turnCounts: `{"completed":1,"a_state_from_a_newer_binary":1}`, edits: []edit{lastRun("completed", newerTurn, sqlcgen.SessionStatusCompleted, nil)}, want: `{"activity":"running","awaiting":null,"lastRun":{"failureReason":null,"outcome":"completed"}}`},
		{name: "a delivery under way", turnCounts: `{"completed":1}`, edits: []edit{lastRun("completed", lastTurn, sqlcgen.SessionStatusCompleted, nil), delivering}, want: `{"activity":"delivering","awaiting":null,"lastRun":{"failureReason":null,"outcome":"completed"}}`},
		{name: "a re-review scheduled beside a plan", turnCounts: `{"completed":1}`, edits: []edit{lastRun("completed", lastTurn, sqlcgen.SessionStatusCompleted, nil), debounce, plan}, want: `{"activity":"scheduled","awaiting":{"kind":"plan"},"lastRun":{"failureReason":null,"outcome":"completed"}}`},
		{name: "a plan awaiting approval", turnCounts: `{"completed":1}`, edits: []edit{lastRun("completed", lastTurn, sqlcgen.SessionStatusCompleted, nil), plan}, want: `{"activity":"awaiting_approval","awaiting":{"kind":"plan"},"lastRun":{"failureReason":null,"outcome":"completed"}}`},
		{name: "a workflow step awaiting a decision", turnCounts: `{"completed":1}`, edits: []edit{step}, want: `{"activity":"awaiting_approval","awaiting":{"kind":"workflow_step"},"lastRun":null}`},
		{name: "an escalation, a turn running before it", turnCounts: `{"processing":1}`, edits: []edit{escalation}, want: `{"activity":"running","awaiting":{"kind":"workflow_escalation"},"lastRun":null}`},
		{name: "every gate at once: the plan", turnCounts: `{"completed":1}`, edits: []edit{plan, step, escalation}, want: `{"activity":"awaiting_approval","awaiting":{"kind":"plan"},"lastRun":null}`},
		{name: "a step and an escalation: the step", turnCounts: `{"completed":1}`, edits: []edit{step, escalation}, want: `{"activity":"awaiting_approval","awaiting":{"kind":"workflow_step"},"lastRun":null}`},
		{name: "a failed last run with its reason", turnCounts: `{"failed":1}`, edits: []edit{lastRun("failed", lastTurn, sqlcgen.SessionStatusFailed, reason(sqlcgen.SessionFailureReasonTimeout))}, want: `{"activity":"finished","awaiting":null,"lastRun":{"failureReason":"timeout","outcome":"failed"}}`},
		{name: "a cancelled last run", turnCounts: `{"cancelled":1}`, edits: []edit{lastRun("cancelled", lastTurn, sqlcgen.SessionStatusCancelled, reason(sqlcgen.SessionFailureReasonCancelled))}, want: `{"activity":"finished","awaiting":null,"lastRun":{"failureReason":"cancelled","outcome":"cancelled"}}`},
		{name: "a failed run, a newer turn queued: no reason", turnCounts: `{"failed":1,"pending":1}`, edits: []edit{lastRun("failed", newerTurn, sqlcgen.SessionStatusFailed, reason(sqlcgen.SessionFailureReasonFailed))}, want: `{"activity":"queued","awaiting":null,"lastRun":{"failureReason":null,"outcome":"failed"}}`},
		{name: "a failed run the session's row does not record: no reason", turnCounts: `{"failed":1}`, edits: []edit{lastRun("failed", lastTurn, sqlcgen.SessionStatusActive, reason(sqlcgen.SessionFailureReasonFailed))}, want: `{"activity":"finished","awaiting":null,"lastRun":{"failureReason":null,"outcome":"failed"}}`},
		{name: "a completed run, a reason left from before: no reason", turnCounts: `{"completed":1}`, edits: []edit{lastRun("completed", lastTurn, sqlcgen.SessionStatusCompleted, reason(sqlcgen.SessionFailureReasonTimeout))}, want: `{"activity":"finished","awaiting":null,"lastRun":{"failureReason":null,"outcome":"completed"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts := statusFactsRow(tc.turnCounts)
			for _, e := range tc.edits {
				e(&facts)
			}
			status := statusChipInputs(t, statusDTO(t, facts))
			if status != tc.want {
				t.Fatalf("the status route answers %s, want %s (this table's own premise)", status, tc.want)
			}
			reading, err := readActivity(facts, statusBoundsFrom(platform.DefaultTimeouts()))
			if err != nil {
				t.Fatalf("readActivity: %v", err)
			}
			raw, err := json.Marshal(listActivityDTO(reading))
			if err != nil {
				t.Fatal(err)
			}
			var canon any
			if err := json.Unmarshal(raw, &canon); err != nil {
				t.Fatal(err)
			}
			list, _ := json.Marshal(canon)
			if string(list) != status {
				t.Fatalf("the list says %s, the status route %s", list, status)
			}
		})
	}
}

// TestListSessionsDTO_RowWithoutReadableFacts: a listed session missing
// from the facts, or whose facts row this build cannot decode, is served
// without the activity key -- as a binary that predates the field serves
// every row -- with the defect logged, never a panic and never a failed
// page; the other rows keep theirs.
func TestListSessionsDTO_RowWithoutReadableFacts(t *testing.T) {
	t.Parallel()
	session := func(b byte) sqlcgen.ListSessionsRow {
		return sqlcgen.ListSessionsRow{Session: sqlcgen.Session{
			ID: pgtype.UUID{Bytes: [16]byte{b}, Valid: true}, Status: sqlcgen.SessionStatusCreated,
			SpawnSource: sqlcgen.SessionSpawnSourceWeb, Repos: []byte(`[]`),
		}}
	}
	read, missing, unreadable := session(1), session(2), session(3)
	readFacts := statusFactsRow(`{"processing":1}`)
	readFacts.SessionID = read.Session.ID
	unreadableFacts := statusFactsRow(`not json`)
	unreadableFacts.SessionID = unreadable.Session.ID

	var logged bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logged, nil))
	rows := listSessionsDTO(logger, []sqlcgen.ListSessionsRow{read, missing, unreadable},
		[]sqlcgen.GetSessionActivityFactsRow{unreadableFacts, readFacts}, statusBoundsFrom(platform.DefaultTimeouts()))

	if len(rows) != 3 {
		t.Fatalf("%d rows, want the page's 3", len(rows))
	}
	if rows[0].Id != read.Session.ID.String() || rows[0].Activity == nil || rows[0].Activity.Activity != restdtos.SessionListActivityActivityRunning {
		t.Fatalf("row 0 = %+v (activity %+v), want the read session running", rows[0], rows[0].Activity)
	}
	for i, want := range []sqlcgen.ListSessionsRow{missing, unreadable} {
		row := rows[i+1]
		if row.Id != want.Session.ID.String() {
			t.Fatalf("row %d is %s, want %s: the page's order", i+1, row.Id, want.Session.ID.String())
		}
		raw, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), `"activity"`) {
			t.Fatalf("row %d carries an activity key: %s", i+1, raw)
		}
	}
	for _, want := range []string{"has no activity facts", "activity facts are unreadable"} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the log %q does not say %q", logged.String(), want)
		}
	}
}

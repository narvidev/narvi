//go:build integration

package guardcount_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/domain/guard"
)

// This file runs the guard readout's case query
// (deploy/observability/queries/guard-cases.sql, technical plan §33.6)
// against Postgres, over cases the real recorder wrote.

// caseQuery is the case query's statement, read from the repository.
func caseQuery(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(file), "..", "..", "..", "deploy", "observability", "queries", "guard-cases.sql"))
	if err != nil {
		t.Fatalf("read the case query: %v", err)
	}
	return string(raw)
}

// refusedCase is one entry of a row's last_refused.
type refusedCase struct {
	Subject   string    `json:"subject"`
	Revision  string    `json:"revision"`
	Reason    string    `json:"reason"`
	RefusedAt time.Time `json:"refusedAt"`
}

// readoutRow is one row of the case query: one guard at one host.
type readoutRow struct {
	Guard, Host, Readout          string
	HostCases, Evaluated, Refused int64
	Status                        string
	Alerts                        bool
	LastRefused                   []refusedCase
}

func collectReadout(rows pgx.Rows) ([]readoutRow, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (readoutRow, error) {
		var r readoutRow
		var last []byte
		if err := row.Scan(&r.Guard, &r.Host, &r.Readout, &r.HostCases, &r.Evaluated, &r.Refused, &r.Status, &r.Alerts, &last); err != nil {
			return r, err
		}
		return r, json.Unmarshal(last, &r.LastRefused)
	})
}

// runCaseQuery runs the case query with its two parameters bound, and keys
// its rows by "guard@host".
func runCaseQuery(ctx context.Context, t *testing.T, pool *pgxpool.Pool, windowStart time.Time, minimum int) map[string]readoutRow {
	t.Helper()
	rows, err := pool.Query(ctx, caseQuery(t), windowStart, minimum)
	if err != nil {
		t.Fatalf("run the case query: %v", err)
	}
	got, err := collectReadout(rows)
	if err != nil {
		t.Fatalf("read the case query: %v", err)
	}
	return byGuardHost(t, got)
}

func byGuardHost(t *testing.T, rows []readoutRow) map[string]readoutRow {
	t.Helper()
	out := map[string]readoutRow{}
	for _, r := range rows {
		k := r.Guard + "@" + r.Host
		if _, dup := out[k]; dup {
			t.Errorf("the case query returns %s twice", k)
		}
		out[k] = r
	}
	return out
}

// dbNow is the database's clock, past every transaction committed before
// it is read.
func dbNow(ctx context.Context, t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	return now
}

func evaluatedIn(key guard.Key) guard.Outcome { return guard.Outcome{Guard: key} }

func refusedIn(key guard.Key, reason guard.Reason) guard.Outcome {
	return guard.Outcome{Guard: key, Refused: true, Reason: reason}
}

// TestGuardCasesQuery_States: over cases the recorder wrote, the case query
// returns one row for every case-counted guard of the registry at each of
// its hosts, and reads each with guard.Classify's rules and the registry's
// readout. With the owner's minimum of 20: a floor evaluated in none of 20
// verdicts reads never evaluated and alerts, the spend cap at a host that
// ran 25 sessions reads never evaluated and does not alert (it appears),
// a floor evaluated in every verdict and refused in none reads never
// refusing, one refused in all always refusing, one refused in some
// refusing, one evaluated in 10 and a host that ran 3 cases not measured.
// last_refused holds a guard's last five refused cases, newest first. The
// query run from psql as the runbook says (PREPARE, then EXECUTE) returns
// the same rows.
func TestGuardCasesQuery_States(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	r := guardcount.NewRecorder(pool)
	windowStart := dbNow(ctx, t, pool)

	for i := 1; i <= guard.ReadoutMinimumCases; i++ {
		outcomes := []guard.Outcome{
			evaluatedIn(guard.FloorTestsCoverage),
			evaluatedIn(guard.FloorPremise),
			refusedIn(guard.FloorOpenFindings, guard.ReasonPresent),
		}
		if i <= 5 {
			outcomes = append(outcomes, refusedIn(guard.FloorDescriptionAdequacy, "misleading"))
		} else {
			outcomes = append(outcomes, evaluatedIn(guard.FloorDescriptionAdequacy))
		}
		if i <= 10 {
			outcomes = append(outcomes, evaluatedIn(guard.FloorCouldNotRead))
		}
		r.RecordAndCount(ctx, guard.HostVerdictPosted, guard.PullRequestSubject("acme/widgets", i, fmt.Sprintf("sha-%d", i)), outcomes)
	}
	for i := 1; i <= 3; i++ {
		r.RecordAndCount(ctx, guard.HostMergeClick, guard.PullRequestSubject("acme/widgets", i, fmt.Sprintf("sha-%d", i)),
			[]guard.Outcome{refusedIn(guard.CriterionCI, "failed")})
	}
	for i := 1; i <= 25; i++ {
		outcomes := []guard.Outcome{evaluatedIn(guard.SessionNoProgress)}
		if i == 1 {
			outcomes = []guard.Outcome{refusedIn(guard.SessionNoProgress, "no_progress")}
		}
		r.RecordAndCount(ctx, guard.HostTurnAdmitted, guard.SessionSubject(fmt.Sprintf("00000000-0000-4000-8000-%012d", i)), outcomes)
	}

	got := runCaseQuery(ctx, t, pool, windowStart, guard.ReadoutMinimumCases)

	registered := 0
	for _, g := range guard.Registry() {
		if g.Counting != guard.CountingCase {
			continue
		}
		for _, h := range g.Hosts {
			registered++
			row, ok := got[string(g.Key)+"@"+string(h)]
			if !ok {
				t.Errorf("the case query returns no row for %s at %s", g.Key, h)
				continue
			}
			if row.Readout != string(g.Readout) {
				t.Errorf("%s at %s: readout %q, want the registry's %q", g.Key, h, row.Readout, g.Readout)
			}
			status := guard.Classify(int(row.HostCases), int(row.Evaluated), int(row.Refused), guard.ReadoutMinimumCases)
			if row.Status != string(status) {
				t.Errorf("%s at %s: status %q for %d host cases, %d evaluated, %d refused; guard.Classify says %q", g.Key, h, row.Status, row.HostCases, row.Evaluated, row.Refused, status)
			}
			if row.Alerts != g.Alerts(status) {
				t.Errorf("%s at %s: alerts %v, want %v", g.Key, h, row.Alerts, g.Alerts(status))
			}
		}
	}
	if len(got) != registered {
		t.Errorf("the case query returns %d rows, want one per registered guard and host, %d", len(got), registered)
	}

	for _, tc := range []struct {
		key                           guard.Key
		host                          guard.Host
		hostCases, evaluated, refused int64
		status                        guard.Status
		alerts                        bool
	}{
		{guard.FloorCounterReview, guard.HostVerdictPosted, 20, 0, 0, guard.StatusNeverEvaluated, true},
		{guard.SessionSpendCap, guard.HostTurnAdmitted, 25, 0, 0, guard.StatusNeverEvaluated, false},
		{guard.FloorPremise, guard.HostVerdictPosted, 20, 20, 0, guard.StatusNeverRefusing, false},
		{guard.FloorTestsCoverage, guard.HostVerdictPosted, 20, 20, 0, guard.StatusNeverRefusing, false},
		{guard.FloorOpenFindings, guard.HostVerdictPosted, 20, 20, 20, guard.StatusAlwaysRefusing, false},
		{guard.FloorDescriptionAdequacy, guard.HostVerdictPosted, 20, 20, 5, guard.StatusRefusing, false},
		{guard.FloorCouldNotRead, guard.HostVerdictPosted, 20, 10, 0, guard.StatusNotMeasured, false},
		{guard.CriterionCI, guard.HostMergeClick, 3, 3, 3, guard.StatusNotMeasured, false},
		{guard.CriterionCI, guard.HostAutoMergeTick, 0, 0, 0, guard.StatusNotMeasured, false},
		{guard.SessionNoProgress, guard.HostTurnAdmitted, 25, 25, 1, guard.StatusRefusing, false},
	} {
		row := got[string(tc.key)+"@"+string(tc.host)]
		if row.HostCases != tc.hostCases || row.Evaluated != tc.evaluated || row.Refused != tc.refused || row.Status != string(tc.status) || row.Alerts != tc.alerts {
			t.Errorf("%s at %s: %d host cases, %d evaluated, %d refused, %s, alerts %v; want %d, %d, %d, %s, %v",
				tc.key, tc.host, row.HostCases, row.Evaluated, row.Refused, row.Status, row.Alerts, tc.hostCases, tc.evaluated, tc.refused, tc.status, tc.alerts)
		}
	}

	last := got[string(guard.FloorOpenFindings)+"@"+string(guard.HostVerdictPosted)].LastRefused
	if len(last) != 5 {
		t.Fatalf("open findings' last refused cases: %d, want the last five", len(last))
	}
	for i, c := range last {
		if !strings.HasPrefix(c.Subject, "acme/widgets#") || !strings.HasPrefix(c.Revision, "sha-") || c.Reason != string(guard.ReasonPresent) {
			t.Errorf("last refused %d: %+v, want a pull request at its head, refused present", i, c)
		}
		if i > 0 && c.RefusedAt.After(last[i-1].RefusedAt) {
			t.Errorf("last refused %d at %v follows one at %v: want newest first", i, c.RefusedAt, last[i-1].RefusedAt)
		}
	}
	if newest := last[0]; newest.Subject != "acme/widgets#20" || newest.Revision != "sha-20" {
		t.Errorf("the newest refused case %+v, want acme/widgets#20 at sha-20", newest)
	}
	if n := len(got[string(guard.FloorPremise)+"@"+string(guard.HostVerdictPosted)].LastRefused); n != 0 {
		t.Errorf("premise, never refusing, lists %d refused cases", n)
	}

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	statement := strings.TrimRight(strings.TrimSpace(caseQuery(t)), ";")
	if _, err := conn.Exec(ctx, "PREPARE guard_cases(timestamptz, integer) AS\n"+statement); err != nil {
		t.Fatalf("PREPARE the case query as the runbook does: %v", err)
	}
	defer func() { _, _ = conn.Exec(ctx, "DEALLOCATE guard_cases") }()
	// The runbook's own EXECUTE: every case here is younger than 7 days, so
	// its window holds what windowStart's does.
	rows, err := conn.Query(ctx, "EXECUTE guard_cases(now() - interval '7 days', 20)")
	if err != nil {
		t.Fatalf("EXECUTE the prepared case query: %v", err)
	}
	prepared, err := collectReadout(rows)
	if err != nil {
		t.Fatalf("read the prepared case query: %v", err)
	}
	if !reflect.DeepEqual(byGuardHost(t, prepared), got) {
		t.Error("the case query prepared as the runbook says returns other rows than the query bound directly")
	}
}

// TestGuardCasesQuery_Window: the case query counts the cases first
// evaluated in its window, and a refusal only of such a case. A case first
// evaluated before the window is in no count, even when it is refused
// inside the window -- where the refusal counter, which counts the
// refusal when it is set, reads one more -- and is never listed among the
// last refused cases.
func TestGuardCasesQuery_Window(t *testing.T) {
	ctx := context.Background()
	pool := newTestPool(t)
	r := guardcount.NewRecorder(pool)
	premise, _ := guard.Lookup(guard.FloorPremise)
	refusedSeries := set("guard", string(premise.Key), "host", string(guard.HostVerdictPosted), "readout", string(premise.Readout), "reason", "questionable")

	before := func(i int) guard.Subject { return guard.PullRequestSubject("acme/old", i, "old-sha") }
	inside := func(i int) guard.Subject { return guard.PullRequestSubject("acme/new", i, "new-sha") }
	for i := 1; i <= 3; i++ {
		r.RecordAndCount(ctx, guard.HostVerdictPosted, before(i), []guard.Outcome{evaluatedIn(guard.FloorPremise)})
	}
	windowStart := dbNow(ctx, t, pool)
	refusedBefore := points(t, "guard_cases_refused_total")[refusedSeries]

	r.RecordAndCount(ctx, guard.HostVerdictPosted, before(1), []guard.Outcome{refusedIn(guard.FloorPremise, "questionable")})
	r.RecordAndCount(ctx, guard.HostVerdictPosted, inside(1), []guard.Outcome{refusedIn(guard.FloorPremise, "questionable")})
	r.RecordAndCount(ctx, guard.HostVerdictPosted, inside(2), []guard.Outcome{evaluatedIn(guard.FloorPremise)})

	got := runCaseQuery(ctx, t, pool, windowStart, 1)
	row := got[string(guard.FloorPremise)+"@"+string(guard.HostVerdictPosted)]
	if row.HostCases != 2 || row.Evaluated != 2 || row.Refused != 1 || row.Status != string(guard.StatusRefusing) {
		t.Errorf("premise in the window: %d host cases, %d evaluated, %d refused, %s; want 2, 2, 1, refusing: the cases first evaluated before it count nowhere",
			row.HostCases, row.Evaluated, row.Refused, row.Status)
	}
	if want := []refusedCase{{Subject: "acme/new#1", Revision: "new-sha", Reason: "questionable"}}; len(row.LastRefused) != 1 ||
		row.LastRefused[0].Subject != want[0].Subject || row.LastRefused[0].Revision != want[0].Revision || row.LastRefused[0].Reason != want[0].Reason {
		t.Errorf("premise's last refused cases %+v, want only %+v", row.LastRefused, want)
	}
	if moved := points(t, "guard_cases_refused_total")[refusedSeries] - refusedBefore; moved != 2 {
		t.Errorf("the refusal counter moved by %d over the window, want 2: it counts the refusal of the case first evaluated before it, which the case query does not", moved)
	}

	whole := runCaseQuery(ctx, t, pool, windowStart.Add(-time.Hour), 1)
	if all := whole[string(guard.FloorPremise)+"@"+string(guard.HostVerdictPosted)]; all.HostCases != 5 || all.Evaluated != 5 || all.Refused != 2 {
		t.Errorf("premise over a window holding every case: %d host cases, %d evaluated, %d refused; want 5, 5, 2", all.HostCases, all.Evaluated, all.Refused)
	}
}

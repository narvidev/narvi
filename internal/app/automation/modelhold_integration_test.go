//go:build integration

package automation_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domainautomation "github.com/narvidev/narvi/internal/domain/automation"
	"github.com/narvidev/narvi/piruntime"
)

// This file proves, on real Postgres, the hold of an automation's launch
// whose model is not active (technical plan §45.3 and §3.5): a model added
// in Settings that is not active at this binary's pin holds the
// invocation before any target -- no run, no failed run, no strike, its
// claim given back -- and opens one hold row per spell; while it is open
// the fan-out lists none of the automation's invocations and the cron
// pump claims none of its fires; once the model reads active at this pin,
// the next tick resolves the hold and the held invocations fan out oldest
// first, a missed cron occurrence firing at most once within the catch-up
// window. Every other launch refusal stays a failed run and a strike.

// holdRow is one automation_model_holds row, as a test reads it.
type holdRow struct {
	model, reason, pin string
	resolved           bool
}

// holdRows reads every hold row of the automation id, oldest first.
func (f *testFixture) holdRows(t *testing.T, id pgtype.UUID) []holdRow {
	t.Helper()
	rows, err := f.pool.Query(context.Background(),
		`SELECT model_id, reason, pin, resolved_at IS NOT NULL FROM automation_model_holds WHERE automation_id = $1 ORDER BY opened_at, id`, id)
	if err != nil {
		t.Fatalf("read hold rows: %v", err)
	}
	defer rows.Close()
	var out []holdRow
	for rows.Next() {
		var h holdRow
		if err := rows.Scan(&h.model, &h.reason, &h.pin, &h.resolved); err != nil {
			t.Fatalf("scan hold row: %v", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read hold rows: %v", err)
	}
	return out
}

// openHolds counts the open holds among rows.
func openHolds(rows []holdRow) int {
	n := 0
	for _, h := range rows {
		if !h.resolved {
			n++
		}
	}
	return n
}

// launchTestModelID is the added_models id of launchTestAddedModel.
func (f *testFixture) launchTestModelID(t *testing.T) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	if err := f.pool.QueryRow(context.Background(),
		`SELECT id FROM added_models WHERE runtime = 'pi' AND provider = 'anthropic' AND model_id = 'claude-next-1'`).Scan(&id); err != nil {
		t.Fatalf("read the added model's id: %v", err)
	}
	return id
}

// passLaunchTestProbe records a probe of launchTestAddedModel that passed
// at pi version, keeping its default effort: active when version is this
// binary's pin, runtime_changed otherwise.
func (f *testFixture) passLaunchTestProbe(t *testing.T, version string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO added_model_probes (added_model_id, revision, runtime_name, runtime_version, queued_for_version,
		trigger, status, kept_efforts, started_at, finished_at) VALUES ($1, 1, 'pi', $2, $2, 'added', 'passed', ARRAY['medium'], now(), now())`,
		f.launchTestModelID(t), version); err != nil {
		t.Fatalf("record a passed probe at %s: %v", version, err)
	}
}

// activateLaunchTestModel makes launchTestAddedModel active at this
// binary's pin.
func (f *testFixture) activateLaunchTestModel(t *testing.T) {
	t.Helper()
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	f.passLaunchTestProbe(t, pin.PiVersion)
}

// deactivateLaunchTestModel drops every probe of launchTestAddedModel, so
// it reads probe_pending again.
func (f *testFixture) deactivateLaunchTestModel(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `DELETE FROM added_model_probes WHERE added_model_id = $1`, f.launchTestModelID(t)); err != nil {
		t.Fatalf("drop the added model's probes: %v", err)
	}
}

// setAutomationModel writes model onto the automation id as stored, nil
// for the runtime's default, bypassing the routes' check.
func (f *testFixture) setAutomationModel(t *testing.T, id pgtype.UUID, model *string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `UPDATE automations SET model_id = $2 WHERE id = $1`, id, model); err != nil {
		t.Fatalf("set the automation's model: %v", err)
	}
}

// heldOnPi is an automation of a fixture whose pi default model is
// launchTestAddedModel, added in Settings with no probe -- not active --
// pinned to pi with numTargets targets.
func heldOnPi(t *testing.T, name string, numTargets int) (*testFixture, sqlcgen.Automation, []domainautomation.Target) {
	t.Helper()
	f := newFixtureOffering(t, launchTestOffer(t, launchTestAddedModel, nil))
	auto, targets := f.createAutomation(t, fmt.Sprintf("%s %d", name, time.Now().UnixNano()), numTargets)
	f.pinAutomation(t, auto.ID, "pi", pgtype.UUID{})
	f.addLaunchTestModel(t, false)
	return f, auto, targets
}

// pump runs one fan-out tick.
func (f *testFixture) pump(t *testing.T) {
	t.Helper()
	if err := f.engine.PumpOnce(context.Background()); err != nil {
		t.Fatalf("PumpOnce: %v", err)
	}
}

// TestFanOut_InactiveModelHoldsWithoutAStrike: an invocation of an
// automation whose model is a model added in Settings that is not active
// is held before any of its two targets: pending and unclaimed, with no
// run (failed or not), no session and no strike, and one open hold naming
// the model, its reason and this binary's pin. A second tick claims
// nothing of it and opens no second hold.
func TestFanOut_InactiveModelHoldsWithoutAStrike(t *testing.T) {
	f, auto, targets := heldOnPi(t, "held, two targets", 2)
	inv := f.createInvocation(t, auto.ID, targets)

	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	f.assertNothingCounted(t, auto.ID)
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	holds := f.holdRows(t, auto.ID)
	if len(holds) != 1 || holds[0] != (holdRow{model: launchTestAddedModel, reason: "probe_pending", pin: pin.PiVersion}) {
		t.Fatalf("holds = %+v, want one open hold on %s for probe_pending at %s", holds, launchTestAddedModel, pin.PiVersion)
	}

	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || openHolds(holds) != 1 {
		t.Fatalf("holds after a second tick = %+v, want the one open hold", holds)
	}
	var runs int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM automation_runs`).Scan(&runs); err != nil || runs != 0 {
		t.Fatalf("automation runs = %d (%v), want none: a held launch records no run", runs, err)
	}
}

// TestFanOut_HeldInvocationsFanOutOnceActive: the invocations held while
// the model was not active stay held while it stays so, and the tick
// after it reads active at this pin resolves the hold and fans every one
// out, oldest first, each launching its session on pi with no strike.
func TestFanOut_HeldInvocationsFanOutOnceActive(t *testing.T) {
	f, auto, targets := heldOnPi(t, "held then released", 1)
	held := []sqlcgen.AutomationInvocation{
		f.createInvocation(t, auto.ID, targets),
		f.createInvocation(t, auto.ID, targets),
		f.createInvocation(t, auto.ID, targets),
	}
	f.pump(t)
	f.pump(t)
	for _, inv := range held {
		f.assertHeldInvocation(t, inv.ID)
	}

	f.activateLaunchTestModel(t)
	f.pump(t)
	var previous time.Time
	for i, inv := range held {
		runs := f.listRunsForInvocation(t, inv.ID)
		if len(runs) != 1 || runs[0].Status != sqlcgen.AutomationRunStatusStarting {
			t.Fatalf("invocation %d: runs %+v, want one starting run", i, runs)
		}
		if got := f.sessionRuntime(t, runs[0]); got != "pi" {
			t.Fatalf("invocation %d: session on %q, want pi", i, got)
		}
		if !runs[0].CreatedAt.Time.After(previous) {
			t.Fatalf("invocation %d's run was created at %v, not after the previous one's at %v: held invocations fan out oldest first", i, runs[0].CreatedAt.Time, previous)
		}
		previous = runs[0].CreatedAt.Time
	}
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || openHolds(holds) != 0 {
		t.Fatalf("holds after the release = %+v, want the one hold, resolved", holds)
	}
	after, err := f.automations.Get(context.Background(), auto.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != sqlcgen.AutomationStatusActive || after.ConsecutiveFailures != 0 {
		t.Fatalf("automation status %s, strikes %d; want active with none", after.Status, after.ConsecutiveFailures)
	}
}

// TestFanOut_RuntimeChangeHoldsThenRetries: a model whose probe passed at
// another pi version -- the runtime changed under it -- is not active at
// this binary's pin: its launch is held for runtime_changed, and a tick
// does not release it, since the release reads the model at this pin. Once
// a probe passes at this pin, the next tick releases it and the held
// invocation launches.
func TestFanOut_RuntimeChangeHoldsThenRetries(t *testing.T) {
	f, auto, targets := heldOnPi(t, "runtime changed", 1)
	f.passLaunchTestProbe(t, "0.0.1-another-pin")
	inv := f.createInvocation(t, auto.ID, targets)

	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	f.assertNothingCounted(t, auto.ID)
	holds := f.holdRows(t, auto.ID)
	if len(holds) != 1 || holds[0].reason != "runtime_changed" || holds[0].resolved {
		t.Fatalf("holds = %+v, want one open hold for runtime_changed", holds)
	}
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || holds[0].resolved {
		t.Fatalf("holds after a tick with no probe at this pin = %+v, want the same one, still open: the release reads the model at this pin", holds)
	}

	f.activateLaunchTestModel(t)
	f.pump(t)
	runs := f.listRunsForInvocation(t, inv.ID)
	if len(runs) != 1 || runs[0].Status != sqlcgen.AutomationRunStatusStarting {
		t.Fatalf("runs after a probe passed at this pin = %+v, want one starting run", runs)
	}
	if holds := f.holdRows(t, auto.ID); openHolds(holds) != 0 {
		t.Fatalf("holds = %+v, want none open", holds)
	}
}

// TestHold_OneOpenHoldPerSpell: every held launch of one inactive spell
// finds the one open hold -- invocations claimed in one batch, each held,
// then more over many ticks, and a change of the automation's model to
// another that is not active either, which the hold records as the same
// spell -- and the spell ends when the model reads active; the model
// turning inactive again opens a new row.
func TestHold_OneOpenHoldPerSpell(t *testing.T) {
	f, auto, targets := heldOnPi(t, "one spell", 1)
	for range 3 {
		f.createInvocation(t, auto.ID, targets)
	}
	for range 3 {
		f.pump(t)
		f.createInvocation(t, auto.ID, targets)
	}
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || openHolds(holds) != 1 {
		t.Fatalf("holds after six held launches = %+v, want one open", holds)
	}

	// The automation now names another added model, not active either:
	// the same spell, its model and reason kept current.
	other := "anthropic/claude-other-1"
	if _, err := f.pool.Exec(context.Background(), `INSERT INTO added_models (runtime, provider, model_id, declared_efforts, default_effort, context_window,
		price_input, price_output, price_cache_read, price_cache_write, probe_repo_url, prices_set_by, created_by)
		SELECT 'pi', 'anthropic', 'claude-other-1', ARRAY['medium'], 'medium', 200000, 2.5, 10, 0, 0, 'https://github.com/acme/widgets', created_by, created_by
		FROM added_models WHERE model_id = 'claude-next-1'`); err != nil {
		t.Fatal(err)
	}
	f.setAutomationModel(t, auto.ID, &other)
	f.pump(t)
	holds := f.holdRows(t, auto.ID)
	if len(holds) != 1 || holds[0].model != other || holds[0].reason != "probe_pending" || holds[0].resolved {
		t.Fatalf("holds after the model changed = %+v, want the one open hold, on %s", holds, other)
	}

	f.setAutomationModel(t, auto.ID, nil)
	f.activateLaunchTestModel(t)
	f.pump(t)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || openHolds(holds) != 0 {
		t.Fatalf("holds once the model is active = %+v, want the one hold, resolved", holds)
	}

	f.deactivateLaunchTestModel(t)
	f.createInvocation(t, auto.ID, targets)
	f.pump(t)
	f.pump(t)
	holds = f.holdRows(t, auto.ID)
	if len(holds) != 2 || !holds[0].resolved || holds[1].resolved || holds[1].model != launchTestAddedModel {
		t.Fatalf("holds after the model turned inactive again = %+v, want the first resolved and a second, open, on %s", holds, launchTestAddedModel)
	}
}

// TestFanOut_FreezeAndHoldTogether: the freeze and the hold each hold an
// invocation on their own. Frozen, nothing is claimed, so no hold opens;
// unfrozen with the model not active, the hold opens; the model turning
// active while frozen again resolves the hold yet fans out nothing; the
// freeze lifting fans it out.
func TestFanOut_FreezeAndHoldTogether(t *testing.T) {
	f, auto, targets := heldOnPi(t, "frozen and held", 1)
	inv := f.createInvocation(t, auto.ID, targets)

	f.freeze(t)
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 0 {
		t.Fatalf("holds while frozen = %+v, want none: nothing was claimed", holds)
	}

	f.unfreeze(t)
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); openHolds(holds) != 1 {
		t.Fatalf("holds after the freeze lifted = %+v, want one open", holds)
	}

	f.freeze(t)
	f.activateLaunchTestModel(t)
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || openHolds(holds) != 0 {
		t.Fatalf("holds once the model is active, frozen = %+v, want the one hold, resolved", holds)
	}

	f.unfreeze(t)
	f.pump(t)
	if runs := f.listRunsForInvocation(t, inv.ID); len(runs) != 1 {
		t.Fatalf("runs after the freeze lifted = %d, want 1", len(runs))
	}
}

// TestFanOut_OtherLaunchRefusalStillStrikes: a refusal of the launch check
// other than a model added in Settings that is not active is not a hold:
// a model no catalogue lists and no model added in Settings answers, and
// a model added in Settings that is not active on a runtime the deployment
// does not offer, each fail the run with its reason and no session, count
// one strike, and open no hold.
func TestFanOut_OtherLaunchRefusalStillStrikes(t *testing.T) {
	unknown := "anthropic/claude-nope-9"
	added := launchTestAddedModel
	for _, tc := range []struct {
		name  string
		offer *agentruntime.Offer
		model *string
		want  domainautomation.LaunchRefusal
	}{
		{name: "a model no catalogue lists", offer: launchTestOffer(t, launchTestPiModel, nil), model: &unknown, want: domainautomation.LaunchRuntimeModel},
		{name: "an inactive added model on a runtime not offered", model: &added, want: domainautomation.LaunchRuntimeUnconfigured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newFixtureOffering(t, tc.offer)
			auto, targets := f.createAutomation(t, fmt.Sprintf("refused %s %d", tc.name, time.Now().UnixNano()), 1)
			f.pinAutomation(t, auto.ID, "pi", pgtype.UUID{})
			f.addLaunchTestModel(t, false)
			f.setAutomationModel(t, auto.ID, tc.model)

			inv, run := f.fireOnce(t, auto, targets)
			if run.Status != sqlcgen.AutomationRunStatusFailed || run.SessionID.Valid || run.FailureReason == nil || *run.FailureReason != string(tc.want) {
				t.Fatalf("run status %s session %v reason %v; want failed with no session and reason %s", run.Status, run.SessionID.Valid, run.FailureReason, tc.want)
			}
			closed, err := f.invocations.Get(ctx, inv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if closed.Status != sqlcgen.AutomationInvocationStatusFailed {
				t.Fatalf("invocation status %s, want failed", closed.Status)
			}
			after, err := f.automations.Get(ctx, auto.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.ConsecutiveFailures != 1 {
				t.Fatalf("consecutive failures %d, want 1", after.ConsecutiveFailures)
			}
			if holds := f.holdRows(t, auto.ID); len(holds) != 0 {
				t.Fatalf("holds = %+v, want none: this refusal is a strike, not a hold", holds)
			}
		})
	}
}

// TestFanOut_RunsOnTheAutomationsModel: a run's first turn names the
// automation's model when it names one -- a model added in Settings and
// active included -- and none, the runtime's default, when it names none.
func TestFanOut_RunsOnTheAutomationsModel(t *testing.T) {
	added := launchTestAddedModel
	for _, tc := range []struct {
		name  string
		model *string
	}{
		{name: "the automation's model", model: &added},
		{name: "the runtime's default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixtureOffering(t, launchTestOffer(t, launchTestPiModel, nil))
			auto, targets := f.createAutomation(t, fmt.Sprintf("model %s %d", tc.name, time.Now().UnixNano()), 1)
			f.pinAutomation(t, auto.ID, "pi", pgtype.UUID{})
			f.addLaunchTestModel(t, true)
			f.setAutomationModel(t, auto.ID, tc.model)

			_, run := f.fireOnce(t, auto, targets)
			if run.Status != sqlcgen.AutomationRunStatusStarting {
				t.Fatalf("run status %s reason %v, want starting", run.Status, run.FailureReason)
			}
			turns, err := f.turns.ListForSession(context.Background(), run.SessionID)
			if err != nil || len(turns) != 1 {
				t.Fatalf("turns = %d (%v), want 1", len(turns), err)
			}
			if got, want := derefModel(turns[0].ModelID), derefModel(tc.model); got != want {
				t.Fatalf("the run's turn names %q, want %q", got, want)
			}
		})
	}
}

func derefModel(m *string) string {
	if m == nil {
		return ""
	}
	return *m
}

// heldCronOnPi is a daily cron automation at missed, pinned to pi, whose
// model is launchTestAddedModel, not active, with an earlier fire recorded
// at lastFired, and its hold opened by one held invocation.
func heldCronOnPi(t *testing.T, name string, missed, lastFired time.Time) (*testFixture, sqlcgen.Automation) {
	t.Helper()
	ctx := context.Background()
	f := newFixtureOffering(t, launchTestOffer(t, launchTestAddedModel, nil))
	auto := f.createCronAutomation(t, fmt.Sprintf("%s %d", name, time.Now().UnixNano()), dailyAt(missed), sqlcgen.AutomationStatusActive)
	f.pinAutomation(t, auto.ID, "pi", pgtype.UUID{})
	f.addLaunchTestModel(t, false)
	if _, err := f.pool.Exec(ctx, "UPDATE automations SET last_cron_fired_at = $1 WHERE id = $2", lastFired, auto.ID); err != nil {
		t.Fatalf("record an earlier fire: %v", err)
	}
	inv := f.createInvocation(t, auto.ID, []domainautomation.Target{{Name: "repo", URL: "https://github.com/acme/repo"}})
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); openHolds(holds) != 1 {
		t.Fatalf("holds = %+v, want one open", holds)
	}
	return f, auto
}

// TestCron_HeldAutomationCatchesUpAtMostOnce: while held, a matched cron
// fire claims nothing -- no invocation, last_cron_fired_at unchanged --
// and once the hold resolves, the occurrence missed meanwhile fires once
// within the catch-up window, and never again.
func TestCron_HeldAutomationCatchesUpAtMostOnce(t *testing.T) {
	ctx := context.Background()
	missed := time.Now().UTC().Truncate(time.Minute).Add(-2 * time.Hour)
	f, auto := heldCronOnPi(t, "daily, missed while held", missed, missed.Add(-5*time.Minute))
	firedBefore := f.lastCronFiredAt(t, auto.ID)

	for _, at := range []time.Time{missed.Add(10 * time.Second), missed.Add(70 * time.Second)} {
		if err := f.engine.EvaluateCronTriggersAtForTest(ctx, at); err != nil {
			t.Fatalf("held tick at %s: %v", at.Format(time.TimeOnly), err)
		}
	}
	if got := f.countInvocationsForAutomation(t, auto.ID); got != 1 {
		t.Fatalf("invocations while held = %d, want the one that opened the hold", got)
	}
	if fired := f.lastCronFiredAt(t, auto.ID); fired.Valid != firedBefore.Valid || !fired.Time.Equal(firedBefore.Time) {
		t.Fatalf("last_cron_fired_at moved to %v while held, want %v: a held fire claims nothing", fired.Time, firedBefore.Time)
	}

	f.activateLaunchTestModel(t)
	f.pump(t)
	for i, tc := range []struct {
		at   time.Time
		want int
	}{
		{at: missed.Add(3*time.Minute + 10*time.Second), want: 2},
		{at: missed.Add(3*time.Minute + 40*time.Second), want: 2},
		{at: missed.Add(4*time.Minute + 10*time.Second), want: 2},
	} {
		if err := f.engine.EvaluateCronTriggersAtForTest(ctx, tc.at); err != nil {
			t.Fatalf("tick %d at %s: %v", i, tc.at.Format(time.TimeOnly), err)
		}
		if got := f.countInvocationsForAutomation(t, auto.ID); got != tc.want {
			t.Fatalf("invocations after tick %d at %s = %d, want %d: the missed occurrence fires once", i, tc.at.Format(time.TimeOnly), got, tc.want)
		}
	}
}

// TestCron_HoldLongerThanTheWindowWaitsForTheNextOccurrence: a hold that
// outlasts the catch-up window does not fire the occurrence it held once
// it resolves, and the next scheduled occurrence fires as usual.
func TestCron_HoldLongerThanTheWindowWaitsForTheNextOccurrence(t *testing.T) {
	ctx := context.Background()
	missed := time.Now().UTC().Truncate(time.Minute).Add(-48 * time.Hour)
	f, auto := heldCronOnPi(t, "daily, held past the window", missed, missed.Add(-5*time.Minute))
	if err := f.engine.EvaluateCronTriggersAtForTest(ctx, missed.Add(10*time.Second)); err != nil {
		t.Fatalf("held tick: %v", err)
	}

	f.activateLaunchTestModel(t)
	f.pump(t)
	if err := f.engine.EvaluateCronTriggersAtForTest(ctx, missed.Add(15*time.Minute)); err != nil {
		t.Fatalf("tick past the window: %v", err)
	}
	if got := f.countInvocationsForAutomation(t, auto.ID); got != 1 {
		t.Fatalf("invocations after the hold outlasted the window = %d, want the one that opened the hold", got)
	}
	if err := f.engine.EvaluateCronTriggersAtForTest(ctx, missed.Add(24*time.Hour+10*time.Second)); err != nil {
		t.Fatalf("tick at the next occurrence: %v", err)
	}
	if got := f.countInvocationsForAutomation(t, auto.ID); got != 2 {
		t.Fatalf("invocations at the next occurrence = %d, want 2", got)
	}
}

// TestFanOut_HeldInvocationsDoNotStarveOthers: while an automation is
// held, its invocations take no place in the fan-out's batch -- the claim
// lists none of them -- so another automation's invocation, created after
// more of them than one batch holds, still fans out on the next tick.
func TestFanOut_HeldInvocationsDoNotStarveOthers(t *testing.T) {
	f, auto, targets := heldOnPi(t, "held, many waiting", 1)
	first := f.createInvocation(t, auto.ID, targets)
	f.pump(t)
	f.assertHeldInvocation(t, first.ID)

	held := []sqlcgen.AutomationInvocation{first}
	for range 6 {
		held = append(held, f.createInvocation(t, auto.ID, targets))
	}
	other, otherTargets := f.createAutomation(t, fmt.Sprint("not held ", time.Now().UnixNano()), 1)
	inv := f.createInvocation(t, other.ID, otherTargets)

	f.pump(t)
	if runs := f.listRunsForInvocation(t, inv.ID); len(runs) != 1 || runs[0].Status != sqlcgen.AutomationRunStatusStarting {
		t.Fatalf("the other automation's runs = %+v, want one starting run: held invocations must not fill the batch", runs)
	}
	for _, h := range held {
		f.assertHeldInvocation(t, h.ID)
	}
}

// ownModelHeldOnPi is the production shape of a held automation: pi's
// default model is a generated, listed one (the platform refuses any
// other as NARVI_PI_DEFAULT_MODEL), and the automation, pinned to pi with
// numTargets targets, names its own model, launchTestAddedModel, added in
// Settings with no probe -- not active.
func ownModelHeldOnPi(t *testing.T, name string, numTargets int) (*testFixture, sqlcgen.Automation, []domainautomation.Target) {
	t.Helper()
	f := newFixtureOffering(t, launchTestOffer(t, launchTestPiModel, nil))
	auto, targets := f.createAutomation(t, fmt.Sprintf("%s %d", name, time.Now().UnixNano()), numTargets)
	f.pinAutomation(t, auto.ID, "pi", pgtype.UUID{})
	f.addLaunchTestModel(t, false)
	model := launchTestAddedModel
	f.setAutomationModel(t, auto.ID, &model)
	return f, auto, targets
}

// TestFanOut_OwnInactiveModelHoldsWithAListedDefault: the hold reads the
// automation's own model, not the runtime's default. With pi's default a
// listed model and the automation naming a model added in Settings that
// is not active, an invocation of two targets is held: no run, no strike,
// one open hold on the automation's model. Once that model is active, both
// runs launch, each first turn naming it.
func TestFanOut_OwnInactiveModelHoldsWithAListedDefault(t *testing.T) {
	f, auto, targets := ownModelHeldOnPi(t, "own model held", 2)
	inv := f.createInvocation(t, auto.ID, targets)

	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	f.assertNothingCounted(t, auto.ID)
	holds := f.holdRows(t, auto.ID)
	if len(holds) != 1 || holds[0].model != launchTestAddedModel || holds[0].reason != "probe_pending" || holds[0].resolved {
		t.Fatalf("holds = %+v, want one open hold on the automation's own model %s", holds, launchTestAddedModel)
	}

	f.activateLaunchTestModel(t)
	f.pump(t)
	runs := f.listRunsForInvocation(t, inv.ID)
	if len(runs) != 2 {
		t.Fatalf("runs once the model is active = %d, want 2", len(runs))
	}
	for i, run := range runs {
		if run.Status != sqlcgen.AutomationRunStatusStarting {
			t.Fatalf("run %d status %s reason %v, want starting", i, run.Status, run.FailureReason)
		}
		turns, err := f.turns.ListForSession(context.Background(), run.SessionID)
		if err != nil || len(turns) != 1 || derefModel(turns[0].ModelID) != launchTestAddedModel {
			t.Fatalf("run %d: turns %+v (%v), want one naming %s", i, turns, err, launchTestAddedModel)
		}
	}
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || !holds[0].resolved {
		t.Fatalf("holds = %+v, want the one hold, resolved", holds)
	}
	f.assertNoStrike(t, auto.ID)
}

// assertNoStrike checks the automation is active with no strike.
func (f *testFixture) assertNoStrike(t *testing.T, id pgtype.UUID) {
	t.Helper()
	auto, err := f.automations.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get automation: %v", err)
	}
	if auto.Status != sqlcgen.AutomationStatusActive || auto.ConsecutiveFailures != 0 {
		t.Fatalf("automation status %s, strikes %d; want active with none", auto.Status, auto.ConsecutiveFailures)
	}
}

// breakModelReads makes every read of a model added in Settings fail --
// the resolver reads its probes -- until the returned restore runs (also
// at cleanup, before the shared database's reset).
func (f *testFixture) breakModelReads(t *testing.T) (restore func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `ALTER TABLE added_model_probes RENAME TO added_model_probes_unreadable`); err != nil {
		t.Fatalf("break the model reads: %v", err)
	}
	restored := false
	restore = func() {
		if restored {
			return
		}
		restored = true
		if _, err := f.pool.Exec(context.Background(), `ALTER TABLE added_model_probes_unreadable RENAME TO added_model_probes`); err != nil {
			t.Errorf("restore the model reads: %v", err)
		}
	}
	t.Cleanup(restore)
	return restore
}

// TestHold_AModelReadThatFailsGivesTheClaimBack: when the hold cannot read
// the automation's model, the invocation's claim is given back -- pending
// and unclaimed, so the next tick reads it again -- with no run, no strike
// and no hold: a failed read is never a verdict. Once the read works, the
// next tick holds it.
func TestHold_AModelReadThatFailsGivesTheClaimBack(t *testing.T) {
	f, auto, targets := ownModelHeldOnPi(t, "model unreadable", 1)
	restore := f.breakModelReads(t)
	inv := f.createInvocation(t, auto.ID, targets)

	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	f.assertNothingCounted(t, auto.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 0 {
		t.Fatalf("holds after a failed read = %+v, want none", holds)
	}

	restore()
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || holds[0].resolved {
		t.Fatalf("holds once the read works = %+v, want one open", holds)
	}
}

// TestHold_AHoldWriteThatFailsGivesTheClaimBack: when the hold row cannot
// be written, the invocation's claim is given back alone -- pending and
// unclaimed -- with no run and no strike. Once the write works, the next
// tick holds it.
func TestHold_AHoldWriteThatFailsGivesTheClaimBack(t *testing.T) {
	f, auto, targets := ownModelHeldOnPi(t, "hold unwritable", 1)
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE FUNCTION refuse_automation_model_hold() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'automation_model_holds is unwritable'; END $$`,
		`CREATE TRIGGER refuse_automation_model_hold BEFORE INSERT ON automation_model_holds FOR EACH ROW EXECUTE FUNCTION refuse_automation_model_hold()`,
	} {
		if _, err := f.pool.Exec(ctx, stmt); err != nil {
			t.Fatalf("make the hold unwritable: %v", err)
		}
	}
	allow := func() {
		_, _ = f.pool.Exec(context.Background(), `DROP TRIGGER IF EXISTS refuse_automation_model_hold ON automation_model_holds`)
		_, _ = f.pool.Exec(context.Background(), `DROP FUNCTION IF EXISTS refuse_automation_model_hold()`)
	}
	t.Cleanup(allow)
	inv := f.createInvocation(t, auto.ID, targets)

	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	f.assertNothingCounted(t, auto.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 0 {
		t.Fatalf("holds after a failed write = %+v, want none", holds)
	}

	allow()
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || holds[0].resolved {
		t.Fatalf("holds once the write works = %+v, want one open", holds)
	}
}

// TestHold_AReadThatFailsDuringASpellKeepsItsRow: a release pass that
// cannot read a held automation's model leaves its hold open -- the same
// row, so the spell is told once -- and nothing of the automation fans
// out; once the read works and the model is still not active, it is still
// that one row.
func TestHold_AReadThatFailsDuringASpellKeepsItsRow(t *testing.T) {
	f, auto, targets := ownModelHeldOnPi(t, "unreadable mid-spell", 1)
	inv := f.createInvocation(t, auto.ID, targets)
	f.pump(t)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || holds[0].resolved {
		t.Fatalf("holds = %+v, want one open", holds)
	}

	restore := f.breakModelReads(t)
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || holds[0].resolved {
		t.Fatalf("holds after a release pass that could not read the model = %+v, want the same one, still open", holds)
	}

	restore()
	f.pump(t)
	f.assertHeldInvocation(t, inv.ID)
	f.assertNothingCounted(t, auto.ID)
	if holds := f.holdRows(t, auto.ID); len(holds) != 1 || holds[0].resolved {
		t.Fatalf("holds once the read works = %+v, want the same one, still open: one spell, one row", holds)
	}
}

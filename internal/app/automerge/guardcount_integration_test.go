//go:build integration

package automerge_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/autoapproval"
	"github.com/narvidev/narvi/internal/domain/guard"
)

// tickCounter is the sum of the named case counter's points at the
// auto-merge tick whose labels include every one of match, read through the
// binary's one meter provider (otelReader).
func tickCounter(t *testing.T, name string, match map[string]string) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := otelReader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	match["host"] = string(guard.HostAutoMergeTick)
	var total int64
	for _, sm := range rm.ScopeMetrics {
		if sm.Scope.Name != "narvi/guardcount" {
			continue
		}
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("%s is a %T, want an int64 sum", name, m.Data)
			}
			for _, p := range sum.DataPoints {
				matches := true
				for k, want := range match {
					if got, ok := p.Attributes.Value(attribute.Key(k)); !ok || got.AsString() != want {
						matches = false
					}
				}
				if matches {
					total += p.Value
				}
			}
		}
	}
	return total
}

// tickCounts is the tick's host cases and CI's evaluations and refusals.
type tickCounts struct{ hostCases, ciEvaluated, ciRefused int64 }

func readTickCounts(t *testing.T) tickCounts {
	t.Helper()
	ci := string(guard.CriterionCI)
	return tickCounts{
		hostCases:   tickCounter(t, "guard_host_cases_total", map[string]string{}),
		ciEvaluated: tickCounter(t, "guard_cases_evaluated_total", map[string]string{"guard": ci}),
		ciRefused:   tickCounter(t, "guard_cases_refused_total", map[string]string{"guard": ci, "reason": string(autoapproval.CriterionKindFailed)}),
	}
}

// TestPumpOnce_RepeatedTicksAreOneCase drives the real worker (§33.6): a
// candidate whose CI failed, re-validated on three ticks at the same head,
// is one case at the host auto_merge_tick, CI counted evaluated and refused
// once; a push to a new head is a new case.
func TestPumpOnce_RepeatedTicksAreOneCase(t *testing.T) {
	rig := newAutomergeTestRig(t)
	rig.guardCount = guardcount.NewRecorder(rig.pool)
	ctx := context.Background()
	const repoFullName, key = "acme/automerge-guard-ticks", "acme/automerge-guard-ticks#21"

	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 21, "sha-21")
	if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
		t.Fatalf("arm auto-merge: %v", err)
	}
	sc := &fakeAutoMergeSourceControl{
		prsByKey: map[string]ports.OpenPR{key: {
			Owner: "acme", Repo: "automerge-guard-ticks", Number: 21, HTMLURL: htmlURL,
			HeadSHA: "sha-21", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionFailure,
		}},
		mergeSHA: "merged-commit-sha",
	}
	worker := rig.newWorker(t, sc)

	before := readTickCounts(t)
	for range 3 {
		if err := worker.PumpOnce(ctx, time.Now()); err != nil {
			t.Fatalf("PumpOnce() error = %v", err)
		}
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Fatalf("MergePR called %d times, want 0 (CI failed)", got)
	}
	got := readTickCounts(t)
	if delta := (tickCounts{got.hostCases - before.hostCases, got.ciEvaluated - before.ciEvaluated, got.ciRefused - before.ciRefused}); delta != (tickCounts{1, 1, 1}) {
		t.Errorf("three ticks at one head counted %+v, want one case, CI evaluated and refused once", delta)
	}

	pushed := sc.prsByKey[key]
	pushed.HeadSHA = "sha-21-pushed"
	sc.mu.Lock()
	sc.prsByKey[key] = pushed
	sc.mu.Unlock()
	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() at the new head error = %v", err)
	}
	after := readTickCounts(t)
	if after.hostCases-before.hostCases != 2 || after.ciRefused-before.ciRefused != 2 {
		t.Errorf("after a push, counted %d host cases and %d CI refusals, want 2 and 2", after.hostCases-before.hostCases, after.ciRefused-before.ciRefused)
	}
	var cases int
	if err := rig.pool.QueryRow(ctx, `SELECT count(*) FROM guard_cases WHERE host = 'auto_merge_tick' AND guard = '*' AND subject_ref = $1`, key).Scan(&cases); err != nil {
		t.Fatalf("count the tick's cases: %v", err)
	}
	if cases != 2 {
		t.Errorf("%d recorded cases for the pull request, want 2 (one per head)", cases)
	}
}

// failingGuardStore is a case store whose every record fails.
type failingGuardStore struct{}

func (failingGuardStore) Record(context.Context, narvipg.GuardCase) ([]narvipg.GuardCaseChange, error) {
	return nil, errors.New("guard_cases unavailable")
}

// TestPumpOnce_CountingNeverDecides proves decision 15 of §33.6 through the
// real worker: with the recorder working, with its store failing on every
// record, and with no recorder, an eligible candidate merges once at its
// head and an ineligible one is skipped.
func TestPumpOnce_CountingNeverDecides(t *testing.T) {
	for i, tc := range []struct {
		name     string
		recorder func(*automergeTestRig) *guardcount.Recorder
	}{
		{"working", func(rig *automergeTestRig) *guardcount.Recorder { return guardcount.NewRecorder(rig.pool) }},
		{"store failing", func(*automergeTestRig) *guardcount.Recorder {
			return guardcount.NewRecorderWithStore(failingGuardStore{})
		}},
		{"absent", func(*automergeTestRig) *guardcount.Recorder { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAutomergeTestRig(t)
			rig.guardCount = tc.recorder(rig)
			ctx := context.Background()
			repo := "automerge-guard-never-decides-" + string(rune('a'+i))
			repoFullName := "acme/" + repo

			eligibleURL := rig.seedEligiblePR(ctx, t, repoFullName, 31, "sha-31")
			ineligibleURL := rig.seedEligiblePR(ctx, t, repoFullName, 32, "sha-32")
			if _, err := rig.repoSettings.UpsertAutoMergeToggle(ctx, repoFullName, true); err != nil {
				t.Fatalf("arm auto-merge: %v", err)
			}
			sc := &fakeAutoMergeSourceControl{
				prsByKey: map[string]ports.OpenPR{
					repoFullName + "#31": {
						Owner: "acme", Repo: repo, Number: 31, HTMLURL: eligibleURL,
						HeadSHA: "sha-31", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
					},
					repoFullName + "#32": {
						Owner: "acme", Repo: repo, Number: 32, HTMLURL: ineligibleURL,
						HeadSHA: "sha-32", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionFailure,
					},
				},
				mergeSHA: "merged-commit-sha",
			}
			worker := rig.newWorker(t, sc)

			if err := worker.PumpOnce(ctx, time.Now()); err != nil {
				t.Fatalf("PumpOnce() error = %v", err)
			}
			if got := sc.mergeCallCount(); got != 1 {
				t.Fatalf("MergePR called %d times, want 1 (the eligible candidate alone)", got)
			}
			if call := sc.mergeCalls[0]; call.Number != 31 || call.HeadSHA != "sha-31" {
				t.Errorf("merged #%d at %s, want #31 at sha-31", call.Number, call.HeadSHA)
			}
		})
	}
}

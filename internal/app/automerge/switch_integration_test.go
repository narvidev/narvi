//go:build integration

package automerge_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	narvipg "github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
)

// tickRefusals reads platform_switch_refused_total{switch=outbound_github,
// site=automerge_tick, reason=off}.
func tickRefusals(t *testing.T) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := otelReader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	want := attribute.NewSet(
		attribute.String("switch", string(platformswitch.OutboundGitHub)),
		attribute.String("site", string(platformswitch.SiteAutoMergeTick)),
		attribute.String("reason", "off"),
	)
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "platform_switch_refused_total" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("platform_switch_refused_total is %T, want a Sum[int64]", m.Data)
			}
			for _, dp := range sum.DataPoints {
				if dp.Attributes.Equals(&want) {
					return dp.Value
				}
			}
		}
	}
	return 0
}

// TestAutoMerge_GitHubOutboundOffAtRuntime_SkipsTheTickAndKeepsTheCandidate
// pins technical plan §40.2's amendment at the auto-merge worker: while
// GitHub outbound is off at runtime a tick reads nothing on GitHub, merges
// nothing and records nothing, and counts its refusal; the candidate is
// kept, and the first tick after the clear merges it, once.
func TestAutoMerge_GitHubOutboundOffAtRuntime_SkipsTheTickAndKeepsTheCandidate(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-outbound-off"
	sc := armedCandidate(ctx, t, rig, repoFullName, "automerge-outbound-off", 21, "sha-outbound-off")
	worker := rig.newWorker(t, sc)

	settings := narvipg.NewPlatformSettingsStore(rig.pool)
	if _, err := settings.TurnSwitchOff(ctx, string(platformswitch.OutboundGitHub), pgtype.UUID{}, "an incident: quiet GitHub"); err != nil {
		t.Fatalf("turn GitHub outbound off: %v", err)
	}
	t.Cleanup(func() { _, _ = settings.ClearSwitch(context.Background(), string(platformswitch.OutboundGitHub)) })

	before := tickRefusals(t)
	for tick := 0; tick < 2; tick++ {
		if err := worker.PumpOnce(ctx, time.Now()); err != nil {
			t.Fatalf("PumpOnce() while off error = %v, want nil", err)
		}
	}
	if got := sc.getOpenPRCallCount(); got != 0 {
		t.Errorf("GetOpenPR calls while off = %d, want 0", got)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Errorf("MergePR calls while off = %d, want 0", got)
	}
	if got := countAuditLogEntries(t, rig.pool, "auto_merge.merged"); got != 0 {
		t.Errorf("auto_merge.merged audit rows while off = %d, want 0", got)
	}
	if got := confirmedOutcomes(ctx, t, rig, repoFullName); got != 0 {
		t.Errorf("auto-approval outcomes while off = %d, want 0", got)
	}
	if got := tickRefusals(t) - before; got != 2 {
		t.Errorf("platform_switch_refused_total{outbound_github, automerge_tick, off} rose by %d, want 2 (one per tick)", got)
	}

	if _, err := settings.ClearSwitch(ctx, string(platformswitch.OutboundGitHub)); err != nil {
		t.Fatalf("clear GitHub outbound: %v", err)
	}
	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() after the clear error = %v, want nil", err)
	}
	if got := sc.mergeCallCount(); got != 1 {
		t.Fatalf("MergePR calls after the clear = %d, want 1: the candidate was kept", got)
	}
	if got := confirmedOutcomes(ctx, t, rig, repoFullName); got != 1 {
		t.Errorf("auto-approval outcomes after the clear = %d, want 1", got)
	}
}

// TestAutoMerge_GitHubOutboundOffDuringRevalidation_NoMerge: an off
// committed while the candidate's live re-validation is in flight -- after
// the tick and the candidate read GitHub outbound on -- stops the merge:
// the worker reads the switch again right before merging, as it reads the
// freeze.
func TestAutoMerge_GitHubOutboundOffDuringRevalidation_NoMerge(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName = "acme/automerge-off-mid-revalidation"
	sc := armedCandidate(ctx, t, rig, repoFullName, "automerge-off-mid-revalidation", 22, "sha-off-mid")
	offErr := turnOffOnFirstGetOpenPR(t, rig, sc)
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}
	if *offErr != nil {
		t.Fatalf("turn GitHub outbound off during re-validation: %v", *offErr)
	}
	if got := sc.getOpenPRCallCount(); got != 1 {
		t.Fatalf("GetOpenPR calls = %d, want 1: the candidate was re-validated before the off", got)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Errorf("MergePR calls = %d, want 0: GitHub outbound was turned off during re-validation", got)
	}
	if got := countAuditLogEntries(t, rig.pool, "auto_merge.merged"); got != 0 {
		t.Errorf("auto_merge.merged audit rows = %d, want 0", got)
	}
}

// TestAutoMerge_GitHubOutboundOffMidTick_NoLaterCandidate: with two
// candidates in one armed repository and the off committed during the
// first one's re-validation, neither merges, and the second is never read
// on GitHub: the worker reads the switch per candidate, not once per tick.
func TestAutoMerge_GitHubOutboundOffMidTick_NoLaterCandidate(t *testing.T) {
	rig := newAutomergeTestRig(t)
	ctx := context.Background()
	const repoFullName, repo = "acme/automerge-off-mid-tick", "automerge-off-mid-tick"
	sc := armedCandidate(ctx, t, rig, repoFullName, repo, 23, "sha-off-23")
	htmlURL := rig.seedEligiblePR(ctx, t, repoFullName, 24, "sha-off-24")
	sc.prsByKey[repoFullName+"#24"] = ports.OpenPR{
		Owner: "acme", Repo: repo, Number: 24, HTMLURL: htmlURL,
		HeadSHA: "sha-off-24", BaseRef: testEligibleBaseRef, BaseSHA: testEligibleBaseSHA, CIConclusion: ports.CIConclusionSuccess,
	}
	offErr := turnOffOnFirstGetOpenPR(t, rig, sc)
	worker := rig.newWorker(t, sc)

	if err := worker.PumpOnce(ctx, time.Now()); err != nil {
		t.Fatalf("PumpOnce() error = %v, want nil", err)
	}
	if *offErr != nil {
		t.Fatalf("turn GitHub outbound off during re-validation: %v", *offErr)
	}
	if got := sc.mergeCallCount(); got != 0 {
		t.Errorf("MergePR calls = %d, want 0: GitHub outbound was turned off during the first candidate's re-validation", got)
	}
	if got := sc.getOpenPRCallCount(); got != 1 {
		t.Errorf("GetOpenPR calls = %d, want 1: the second candidate starts after the off and is never read", got)
	}
}

// turnOffOnFirstGetOpenPR turns GitHub outbound off at runtime inside the
// first GetOpenPR sc answers, and clears it when the test ends. The hook
// runs on the worker's goroutine, so it records its error for the test
// goroutine to check.
func turnOffOnFirstGetOpenPR(t *testing.T, rig *automergeTestRig, sc *fakeAutoMergeSourceControl) *error {
	t.Helper()
	settings := narvipg.NewPlatformSettingsStore(rig.pool)
	t.Cleanup(func() { _, _ = settings.ClearSwitch(context.Background(), string(platformswitch.OutboundGitHub)) })
	var offErr error
	var once sync.Once
	sc.onGetOpenPR = func() {
		once.Do(func() {
			_, offErr = settings.TurnSwitchOff(context.Background(), string(platformswitch.OutboundGitHub), pgtype.UUID{}, "an incident: off mid re-validation")
		})
	}
	return &offErr
}

package guard_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/autoapproval"
	domainautonomy "github.com/narvidev/narvi/internal/domain/autonomy"
	"github.com/narvidev/narvi/internal/domain/guard"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/domain/review"
	"github.com/narvidev/narvi/internal/domain/sessionguard"
)

// TestRegistry_WellFormed holds every entry to the registry's own rules:
// one entry per key and per source, a key named for its family, a
// case-counted guard hosted by counted hosts only, an event-counted one a
// switch with its counter, and every backstop or appear-only case guard
// saying why.
func TestRegistry_WellFormed(t *testing.T) {
	t.Parallel()
	counted := map[guard.Host]bool{}
	for _, h := range guard.CountedHosts() {
		counted[h] = true
	}
	keys, sources := map[guard.Key]bool{}, map[string]bool{}
	for _, g := range guard.Registry() {
		if keys[g.Key] {
			t.Errorf("%s is registered twice", g.Key)
		}
		keys[g.Key] = true
		prefix := map[guard.Family]string{guard.FamilyFloor: "floor.", guard.FamilyCriterion: "criterion.", guard.FamilySessionBound: "session.", guard.FamilySwitch: "switch."}[g.Family]
		if prefix == "" || !strings.HasPrefix(string(g.Key), prefix) || strings.TrimPrefix(string(g.Key), prefix) == "" {
			t.Errorf("%s: key does not name its family %q", g.Key, g.Family)
		}
		if g.Family != guard.FamilySwitch {
			if g.Source == "" || sources[string(g.Family)+"/"+g.Source] {
				t.Errorf("%s: source %q is empty or registered twice", g.Key, g.Source)
			}
			sources[string(g.Family)+"/"+g.Source] = true
		}
		if len(g.Hosts) == 0 {
			t.Errorf("%s: no host", g.Key)
		}
		switch g.Counting {
		case guard.CountingCase:
			if g.Family == guard.FamilySwitch {
				t.Errorf("%s: a switch is counted by its own event counter, never by case", g.Key)
			}
			for _, h := range g.Hosts {
				if !counted[h] {
					t.Errorf("%s: host %q is not a counted host", g.Key, h)
				}
			}
		case guard.CountingEvent:
			if g.Family != guard.FamilySwitch || g.EventCounter == "" || g.Readout != guard.ReadoutAppear {
				t.Errorf("%s: an event-counted guard is a switch with its counter, appearing only", g.Key)
			}
		default:
			t.Errorf("%s: counting %q", g.Key, g.Counting)
		}
		if g.Readout != guard.ReadoutAlert && g.Readout != guard.ReadoutAppear {
			t.Errorf("%s: readout %q", g.Key, g.Readout)
		}
		if (g.Backstop || g.Readout == guard.ReadoutAppear) && len(strings.Fields(g.Note)) < 8 {
			t.Errorf("%s: a backstop or appear-only guard says why, got note %q", g.Key, g.Note)
		}
		if g.Backstop && g.Readout != guard.ReadoutAppear {
			t.Errorf("%s: a backstop cannot refuse, so its readout never alerts", g.Key)
		}
		seen := map[guard.Reason]bool{}
		for _, r := range g.Reasons {
			if r == "" || seen[r] {
				t.Errorf("%s: reason %q empty or listed twice", g.Key, r)
			}
			seen[r] = true
		}
		if len(g.Reasons) == 0 && g.Key != guard.CriterionSentinelFixFollowUp {
			t.Errorf("%s: no reason, but it is not the one criterion that never refuses", g.Key)
		}
		got, ok := guard.Lookup(g.Key)
		if !ok || !reflect.DeepEqual(got, g) {
			t.Errorf("Lookup(%s) = %+v, %v, want the registry's entry", g.Key, got, ok)
		}
	}
	if _, ok := guard.Lookup("floor.nothing"); ok {
		t.Error("Lookup of an unregistered key found one")
	}
}

// TestRegistry_CoversTheDomain checks, from the domain's own results, what
// internal/ops.ScanGuardRegistry checks from its source: every floor
// ComputeShippable names but the risk level, every criterion of Criteria in
// its order, both session bounds, both freeze reasons and every platform
// switch, in display order, are registered.
func TestRegistry_CoversTheDomain(t *testing.T) {
	t.Parallel()
	bySource := map[guard.Family][]string{}
	for _, g := range guard.Registry() {
		bySource[g.Family] = append(bySource[g.Family], g.Source)
	}

	// Every input raised at once names every floor as a blocker.
	raised := review.ComputeShippable("", "", "", "", "", review.OpenFindings{Known: true, High: 1, CouldNotRead: review.SeverityCounts{High: 1}}, "")
	var floors []string
	for _, b := range raised.Blockers() {
		if b.Input != review.ShippableInputRiskLevel {
			floors = append(floors, string(b.Input))
		}
	}
	if !reflect.DeepEqual(bySource[guard.FamilyFloor], floors) {
		t.Errorf("floors registered %v, ComputeShippable names %v", bySource[guard.FamilyFloor], floors)
	}

	var criteria []string
	for _, c := range autoapproval.Criteria() {
		criteria = append(criteria, string(c))
	}
	if !reflect.DeepEqual(bySource[guard.FamilyCriterion], criteria) {
		t.Errorf("criteria registered %v, Criteria() %v", bySource[guard.FamilyCriterion], criteria)
	}

	if want := []string{string(sessionguard.ReasonSpendCap), string(sessionguard.ReasonNoProgress)}; !reflect.DeepEqual(bySource[guard.FamilySessionBound], want) {
		t.Errorf("session bounds registered %v, want %v", bySource[guard.FamilySessionBound], want)
	}

	freeze, _ := guard.Lookup(guard.SwitchAutonomyFreeze)
	if want := []guard.Reason{guard.Reason(domainautonomy.SkipFrozen), guard.Reason(domainautonomy.SkipFreezeUnreadable)}; !reflect.DeepEqual(freeze.Reasons, want) {
		t.Errorf("the freeze's reasons %v, want %v", freeze.Reasons, want)
	}
	if len(freeze.Hosts) != len(domainautonomy.AllSites) {
		t.Errorf("the freeze has %d hosts, %d sites read it", len(freeze.Hosts), len(domainautonomy.AllSites))
	}

	var platform, wantPlatform []string
	for _, s := range bySource[guard.FamilySwitch] {
		if s != "" {
			platform = append(platform, s)
		}
	}
	for _, s := range platformswitch.All() {
		wantPlatform = append(wantPlatform, string(s))
	}
	if !reflect.DeepEqual(platform, wantPlatform) {
		t.Errorf("platform switches registered %v, platformswitch.All() %v", platform, wantPlatform)
	}
}

// TestRegistry_IsACopy: a caller cannot change the registry.
func TestRegistry_IsACopy(t *testing.T) {
	t.Parallel()
	r := guard.Registry()
	r[0].Key = "tampered"
	r[1].Reasons[0] = "tampered"
	again := guard.Registry()
	if again[0].Key == "tampered" || again[1].Reasons[0] == "tampered" {
		t.Errorf("a caller's write reached the registry: %+v, %+v", again[0], again[1])
	}
}

// TestGuard_Alerts pins the owner's decision of 2026-12-18: only "never
// evaluated" alerts, and only for a guard whose readout is alert.
func TestGuard_Alerts(t *testing.T) {
	t.Parallel()
	premise, _ := guard.Lookup(guard.FloorPremise)
	coverage, _ := guard.Lookup(guard.FloorTestsCoverage)
	spendCap, _ := guard.Lookup(guard.SessionSpendCap)
	for _, s := range []guard.Status{guard.StatusNotMeasured, guard.StatusNeverEvaluated, guard.StatusNeverRefusing, guard.StatusAlwaysRefusing, guard.StatusRefusing} {
		if got, want := premise.Alerts(s), s == guard.StatusNeverEvaluated; got != want {
			t.Errorf("premise Alerts(%s) = %v, want %v", s, got, want)
		}
		if coverage.Alerts(s) || spendCap.Alerts(s) {
			t.Errorf("an appear-only guard alerts on %s", s)
		}
	}
}

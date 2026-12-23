package ops

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/guard"
)

// The guard readout's files (technical plan §33.6).
const (
	guardReadoutAlertsFile    = "deploy/observability/alerts/guards.json"
	guardReadoutDashboardFile = "deploy/observability/dashboards/guards.json"
	guardReadoutQueryFile     = "deploy/observability/queries/guard-cases.sql"
	guardReadoutRunbook       = "docs/runbooks/guard-readout.md"
	guardReadoutAlertName     = "GuardNeverEvaluated"
)

// The case counters the readout reads, as internal/app/guardcount
// registers them.
const (
	guardHostCasesMetric = "guard_host_cases_total"
	guardEvaluatedMetric = "guard_cases_evaluated_total"
	guardRefusedMetric   = "guard_cases_refused_total"
)

// registeredLine is one line of the case query's registered list.
var registeredLine = regexp.MustCompile(`\('([a-z_.]+)', '([a-z_]+)', '([a-z]+)'\)`)

// guardStatuses is every status guard.Classify can give, found by calling
// it over every ordering of its counts against the minimum, so a status the
// domain gains is required of the readout without this list changing.
func guardStatuses() []guard.Status {
	seen := map[guard.Status]bool{}
	m := guard.ReadoutMinimumCases
	for _, host := range []int{0, m - 1, m, m + 1} {
		for _, evaluated := range []int{0, 1, m - 1, m, m + 1} {
			for _, refused := range []int{0, 1, m - 1, m, m + 1} {
				if refused <= evaluated {
					seen[guard.Classify(host, evaluated, refused, m)] = true
				}
			}
		}
	}
	out := make([]guard.Status, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TestGuardReadout_CoversRegistry: the readout reads every guard the
// registry holds, iterating the registry itself, so a guard it gains joins
// every check below. The case query lists every case-counted guard at each
// of its hosts with its readout, and nothing else, and names every status
// guard.Classify gives; every guard whose readout alerts is counted by case,
// where the alert reads it; the alert reads the two counters its condition
// names over the owner's window and minimum and sends an operator to the
// runbook; the dashboard plots each case counter, their ratio and every
// switch's event counter; the runbook's checked block names the three
// counters.
func TestGuardReadout_CoversRegistry(t *testing.T) {
	root := repoRoot(t)

	want := map[string]bool{}
	for _, g := range guard.Registry() {
		if g.Readout == guard.ReadoutAlert && g.Counting != guard.CountingCase {
			t.Errorf("guard %s alerts but is counted by %s: the alert reads the case counters alone", g.Key, g.Counting)
		}
		if g.Counting != guard.CountingCase {
			continue
		}
		for _, h := range g.Hosts {
			want[fmt.Sprintf("('%s', '%s', '%s')", g.Key, h, g.Readout)] = true
		}
	}
	if len(want) == 0 {
		t.Fatal("the registry holds no case-counted guard")
	}

	raw, err := os.ReadFile(filepath.Join(root, guardReadoutQueryFile))
	if err != nil {
		t.Fatalf("read the case query: %v", err)
	}
	query := string(raw)
	listed := map[string]int{}
	for _, m := range registeredLine.FindAllString(query, -1) {
		listed[m]++
	}
	for line := range want {
		if listed[line] == 0 {
			t.Errorf("%s lists no %s: add that line to its registered list", guardReadoutQueryFile, line)
		}
	}
	for line, n := range listed {
		switch {
		case !want[line]:
			t.Errorf("%s lists %s, which is no case-counted guard at that host with that readout in the registry", guardReadoutQueryFile, line)
		case n > 1:
			t.Errorf("%s lists %s %d times", guardReadoutQueryFile, line, n)
		}
	}
	for _, s := range guardStatuses() {
		if !strings.Contains(query, "'"+string(s)+"'") {
			t.Errorf("%s never gives the status %q that guard.Classify gives", guardReadoutQueryFile, s)
		}
	}

	alerts, err := LoadAlerts(filepath.Join(root, "deploy", "observability", "alerts"))
	if err != nil {
		t.Fatalf("LoadAlerts: %v", err)
	}
	var alert *Alert
	for i := range alerts {
		if alerts[i].Name == guardReadoutAlertName {
			alert = &alerts[i]
		}
	}
	if alert == nil {
		t.Fatalf("no %s alert under deploy/observability/alerts", guardReadoutAlertName)
	}
	if got := filepath.ToSlash(alert.SourcePath()); !strings.HasSuffix(got, guardReadoutAlertsFile) {
		t.Errorf("%s is declared in %s, want %s", guardReadoutAlertName, got, guardReadoutAlertsFile)
	}
	if got, want := strings.Join(alert.Metrics, ","), guardHostCasesMetric+","+guardEvaluatedMetric; got != want {
		t.Errorf("%s reads %s, want %s", guardReadoutAlertName, got, want)
	}
	for _, part := range []string{
		`readout="alert"`,
		fmt.Sprintf("sum(increase(%s{host}[%dd])) >= %d", guardHostCasesMetric, guard.ReadoutWindowDays, guard.ReadoutMinimumCases),
		fmt.Sprintf("sum(increase(%s{guard, host}[%dd])) == 0", guardEvaluatedMetric, guard.ReadoutWindowDays),
	} {
		if !strings.Contains(alert.Condition, part) {
			t.Errorf("%s's condition %q does not read %q", guardReadoutAlertName, alert.Condition, part)
		}
	}
	if alert.Runbook != guardReadoutRunbook {
		t.Errorf("%s's runbook %q, want %s", guardReadoutAlertName, alert.Runbook, guardReadoutRunbook)
	}

	dashboards, err := LoadDashboards(filepath.Join(root, "deploy", "observability", "dashboards"))
	if err != nil {
		t.Fatalf("LoadDashboards: %v", err)
	}
	plotted := map[string]bool{}
	for _, d := range dashboards {
		if !strings.HasSuffix(filepath.ToSlash(d.SourcePath()), guardReadoutDashboardFile) {
			continue
		}
		for _, p := range d.Panels {
			plotted[string(p.Type)+":"+strings.Join(p.Metrics, "/")] = true
		}
	}
	wantPanels := []string{
		string(PanelTypeCounterRate) + ":" + guardHostCasesMetric,
		string(PanelTypeCounterRate) + ":" + guardEvaluatedMetric,
		string(PanelTypeCounterRate) + ":" + guardRefusedMetric,
		string(PanelTypeRatio) + ":" + guardRefusedMetric + "/" + guardEvaluatedMetric,
	}
	for _, g := range guard.Registry() {
		if g.Counting == guard.CountingEvent {
			wantPanels = append(wantPanels, string(PanelTypeCounterRate)+":"+g.EventCounter)
		}
	}
	for _, p := range wantPanels {
		if !plotted[p] {
			t.Errorf("%s has no %s panel", guardReadoutDashboardFile, p)
		}
	}

	claims, err := LoadRunbookMetrics(filepath.Join(root, "docs", "runbooks"))
	if err != nil {
		t.Fatalf("LoadRunbookMetrics: %v", err)
	}
	named := map[string]bool{}
	for _, c := range claims {
		if strings.HasSuffix(filepath.ToSlash(c.SourcePath()), guardReadoutRunbook) {
			for _, m := range c.Metrics {
				named[m] = true
			}
		}
	}
	for _, m := range []string{guardHostCasesMetric, guardEvaluatedMetric, guardRefusedMetric} {
		if !named[m] {
			t.Errorf("%s's narvi-metrics block does not name %s", guardReadoutRunbook, m)
		}
	}
}

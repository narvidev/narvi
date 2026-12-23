package ops

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckInstrumentReaders holds the check to both of its directions and
// to its excuses: an instrument no reader names fails unless excused, a
// reader of any kind naming an unregistered instrument fails, and an
// excuse fails once the instrument is read or no longer registered.
func TestCheckInstrumentReaders(t *testing.T) {
	t.Parallel()
	registered := map[string]RegisteredInstrument{
		"a_total": {Name: "a_total", File: "a.go", Line: 1},
		"b_total": {Name: "b_total", File: "b.go", Line: 2},
	}
	read := func(kind, metric string) MetricRead {
		return MetricRead{Kind: kind, Source: "src", Item: "item", Metric: metric}
	}
	excuse := func(metric string) UnreadExcuse {
		return UnreadExcuse{Metric: metric, Reason: "a reason that says why nothing reads this instrument"}
	}

	for _, tc := range []struct {
		name    string
		reads   []MetricRead
		excuses []UnreadExcuse
		want    []string // kind and metric of each error, in order
	}{
		{name: "every instrument read", reads: []MetricRead{read(ReaderDashboard, "a_total"), read(ReaderAlert, "b_total")}},
		{name: "a runbook and an SLO read too", reads: []MetricRead{read(ReaderRunbook, "a_total"), read(ReaderSLO, "b_total")}},
		{name: "an instrument read by nothing", reads: []MetricRead{read(ReaderDashboard, "a_total")}, want: []string{"unread b_total"}},
		{name: "every instrument read by nothing", want: []string{"unread a_total", "unread b_total"}},
		{name: "an unread instrument excused", reads: []MetricRead{read(ReaderAlert, "a_total")}, excuses: []UnreadExcuse{excuse("b_total")}},
		{name: "a dashboard names an unregistered instrument", reads: []MetricRead{read(ReaderDashboard, "a_total"), read(ReaderDashboard, "b_total"), read(ReaderDashboard, "ghost_total")}, want: []string{"unregistered ghost_total"}},
		{name: "an alert names an unregistered instrument", reads: []MetricRead{read(ReaderAlert, "a_total"), read(ReaderAlert, "b_total"), read(ReaderAlert, "ghost_total")}, want: []string{"unregistered ghost_total"}},
		{name: "a runbook names an unregistered instrument", reads: []MetricRead{read(ReaderRunbook, "a_total"), read(ReaderRunbook, "b_total"), read(ReaderRunbook, "ghost_total")}, want: []string{"unregistered ghost_total"}},
		{name: "an SLO names an unregistered instrument", reads: []MetricRead{read(ReaderSLO, "a_total"), read(ReaderSLO, "b_total"), read(ReaderSLO, "ghost_total")}, want: []string{"unregistered ghost_total"}},
		{name: "a read of an unregistered name does not read a registered one", reads: []MetricRead{read(ReaderAlert, "a_total"), read(ReaderAlert, "b_totals")}, want: []string{"unread b_total", "unregistered b_totals"}},
		{name: "an excuse for a read instrument", reads: []MetricRead{read(ReaderAlert, "a_total"), read(ReaderAlert, "b_total")}, excuses: []UnreadExcuse{excuse("b_total")}, want: []string{"excuse_read b_total"}},
		{name: "an excuse for an unregistered instrument", reads: []MetricRead{read(ReaderAlert, "a_total"), read(ReaderAlert, "b_total")}, excuses: []UnreadExcuse{excuse("gone_total")}, want: []string{"excuse_unregistered gone_total"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, e := range CheckInstrumentReaders(registered, tc.reads, tc.excuses) {
				got = append(got, e.Kind+" "+e.Metric)
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("errors = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCollectMetricReads: every reader kind contributes each name it reads,
// under its own kind.
func TestCollectMetricReads(t *testing.T) {
	t.Parallel()
	dashboards := []Dashboard{{Title: "T", Panels: []Panel{{ID: "p", Metrics: []string{"d_total"}}}}}
	alerts := []Alert{{Name: "A", Metrics: []string{"a_total", "b_total"}}}
	runbooks := []MetricsClaim{{Metrics: []string{"r_total"}}}
	slos := []MetricsClaim{{Metrics: []string{"s_total"}}}
	var got []string
	for _, r := range CollectMetricReads(dashboards, alerts, runbooks, slos) {
		got = append(got, r.Kind+":"+r.Metric)
	}
	want := []string{"dashboard:d_total", "alert:a_total", "alert:b_total", "runbook:r_total", "slo:s_total"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("reads = %q, want %q", got, want)
	}
}

// TestParseUnreadExcuses: an excuse names one instrument once, with a
// reason that says why; anything else fails the load.
func TestParseUnreadExcuses(t *testing.T) {
	t.Parallel()
	const reason = "a reason that says why nothing reads this instrument"
	for _, tc := range []struct {
		name    string
		raw     string
		want    int
		wantErr string
	}{
		{name: "none", raw: `{"excused": []}`},
		{name: "one", raw: `{"excused": [{"metric": "a_total", "reason": "` + reason + `"}]}`, want: 1},
		{name: "unknown field", raw: `{"excused": [{"metric": "a_total", "reason": "` + reason + `", "until": "never"}]}`, wantErr: "unknown field"},
		{name: "no name", raw: `{"excused": [{"metric": " ", "reason": "` + reason + `"}]}`, wantErr: "names no instrument"},
		{name: "twice", raw: `{"excused": [{"metric": "a_total", "reason": "` + reason + `"}, {"metric": "a_total", "reason": "` + reason + `"}]}`, wantErr: "excused twice"},
		{name: "short reason", raw: `{"excused": [{"metric": "a_total", "reason": "unused"}]}`, wantErr: "at least"},
		{name: "stock reason", raw: `{"excused": [{"metric": "a_total", "reason": "internal only, not applicable, admin only"}]}`, wantErr: "stock non-answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseUnreadExcuses("unread.json", []byte(tc.raw))
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || len(got) != tc.want {
				t.Fatalf("got %d excuses, err %v; want %d, nil", len(got), err, tc.want)
			}
		})
	}
}

// TestCheckAlertConditions: an alert's condition and its metrics list name
// the same instruments, so the list every other check reads is the one the
// condition evaluates.
func TestCheckAlertConditions(t *testing.T) {
	t.Parallel()
	registered := map[string]RegisteredInstrument{"a_total": {}, "b_total": {}, "c_gauge": {}, "a.library.duration": {}}
	for _, tc := range []struct {
		name  string
		alert Alert
		want  []string
	}{
		{name: "agree", alert: Alert{Name: "X", Metrics: []string{"a_total"}, Condition: "increase(a_total[5m]) > 0"}},
		{name: "a ratio agrees", alert: Alert{Name: "X", Metrics: []string{"a_total", "b_total"}, Condition: "ratio(a_total, b_total) > 0.1"}},
		{name: "the condition reads an unlisted instrument", alert: Alert{Name: "X", Metrics: []string{"a_total"}, Condition: "increase(a_total[5m]) > 0 and c_gauge >= 1"}, want: []string{"condition c_gauge"}},
		{name: "a listed instrument the condition never reads", alert: Alert{Name: "X", Metrics: []string{"a_total", "b_total"}, Condition: "increase(a_total[5m]) > 0"}, want: []string{"condition b_total"}},
		{name: "a library's dotted name", alert: Alert{Name: "X", Metrics: []string{"a.library.duration"}, Condition: `count(a.library.duration{a.status="500"}) > 0.5`}},
		{name: "a dotted name unlisted", alert: Alert{Name: "X", Metrics: []string{"a_total"}, Condition: "increase(a_total[5m]) > 0 and a.library.duration > 1"}, want: []string{"condition a.library.duration"}},
		{name: "a longer name is not the listed one", alert: Alert{Name: "X", Metrics: []string{"a_total"}, Condition: "increase(a_totals[5m]) > 0"}, want: []string{"condition a_total"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			for _, e := range CheckAlertConditions([]Alert{tc.alert}, registered) {
				got = append(got, e.Kind+" "+e.Metric)
			}
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("errors = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEveryInstrumentIsRead is technical plan §51.1's check on the real
// tree: every instrument internal/, cmd/ and controlplane/ register is
// named by an alert, a dashboard panel, an SLO or a runbook narvi-metrics
// block, or excused in deploy/observability/unread.json; every reader names
// registered instruments only; every excuse is current; and every alert's
// condition reads exactly the instruments it lists.
func TestEveryInstrumentIsRead(t *testing.T) {
	root := repoRoot(t)
	registered, err := ScanRegisteredInstruments(
		filepath.Join(root, "internal"),
		filepath.Join(root, "cmd"),
		filepath.Join(root, "controlplane"),
	)
	if err != nil {
		t.Fatalf("ScanRegisteredInstruments: %v", err)
	}
	if len(registered) == 0 {
		t.Fatal("ScanRegisteredInstruments found zero instruments: a scan-path bug")
	}
	obs := filepath.Join(root, "deploy", "observability")
	dashboards, err := LoadDashboards(filepath.Join(obs, "dashboards"))
	if err != nil {
		t.Fatalf("LoadDashboards: %v", err)
	}
	alerts, err := LoadAlerts(filepath.Join(obs, "alerts"))
	if err != nil {
		t.Fatalf("LoadAlerts: %v", err)
	}
	runbooks, err := LoadRunbookMetrics(filepath.Join(root, "docs", "runbooks"))
	if err != nil {
		t.Fatalf("LoadRunbookMetrics: %v", err)
	}
	slos, err := LoadDocMetrics(filepath.Join(root, "docs", "SLOS.md"))
	if err != nil {
		t.Fatalf("LoadDocMetrics: %v", err)
	}
	excuses, err := LoadUnreadExcuses(filepath.Join(obs, "unread.json"))
	if err != nil {
		t.Fatalf("LoadUnreadExcuses: %v", err)
	}

	errs := CheckInstrumentReaders(registered, CollectMetricReads(dashboards, alerts, runbooks, slos), excuses)
	errs = append(errs, CheckAlertConditions(alerts, registered)...)
	for _, e := range errs {
		t.Error(e)
	}
	t.Logf("%d instruments registered, %d excused", len(registered), len(excuses))
}

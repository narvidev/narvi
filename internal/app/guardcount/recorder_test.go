package guardcount_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/guardcount"
	"github.com/narvidev/narvi/internal/domain/guard"
)

var otelReader *sdkmetric.ManualReader

func TestMain(m *testing.M) {
	otelReader = sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(otelReader))
	otel.SetMeterProvider(mp)
	code := m.Run()
	_ = mp.Shutdown(context.Background())
	os.Exit(code)
}

// points is every data point of the named counter, by its attribute set.
func points(t *testing.T, name string) map[attribute.Distinct]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := otelReader.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	out := map[attribute.Distinct]int64{}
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
				out[p.Attributes.Equivalent()] = p.Value
			}
		}
	}
	return out
}

func set(kv ...string) attribute.Distinct {
	attrs := make([]attribute.KeyValue, 0, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		attrs = append(attrs, attribute.String(kv[i], kv[i+1]))
	}
	s := attribute.NewSet(attrs...)
	return s.Equivalent()
}

// fakeStore records what it was asked to write and answers with changes,
// or err.
type fakeStore struct {
	got     []postgres.GuardCase
	changes []postgres.GuardCaseChange
	err     error
}

func (f *fakeStore) Record(_ context.Context, c postgres.GuardCase) ([]postgres.GuardCaseChange, error) {
	f.got = append(f.got, c)
	return f.changes, f.err
}

var prCase = guard.PullRequestSubject("acme/widgets", 7, "sha-1")

// TestRecorder_SeedsZeroSeries: building a recorder starts every registered
// series, so a guard never evaluated reads a 0 rather than no series: each
// case-counted guard at each of its hosts, each of its reasons there, and
// each counted host. Nothing else is seeded.
func TestRecorder_SeedsZeroSeries(t *testing.T) {
	guardcount.NewRecorderWithStore(&fakeStore{})
	evaluated, refused, hostCases := points(t, "guard_cases_evaluated_total"), points(t, "guard_cases_refused_total"), points(t, "guard_host_cases_total")
	wantEvaluated, wantRefused := 0, 0
	for _, g := range guard.Registry() {
		if g.Counting != guard.CountingCase {
			continue
		}
		for _, h := range g.Hosts {
			wantEvaluated++
			if _, ok := evaluated[set("guard", string(g.Key), "host", string(h), "readout", string(g.Readout))]; !ok {
				t.Errorf("no evaluated series for %s at %s", g.Key, h)
			}
			for _, r := range g.Reasons {
				wantRefused++
				if _, ok := refused[set("guard", string(g.Key), "host", string(h), "readout", string(g.Readout), "reason", string(r))]; !ok {
					t.Errorf("no refused series for %s at %s, reason %s", g.Key, h, r)
				}
			}
		}
	}
	for _, h := range guard.CountedHosts() {
		if _, ok := hostCases[set("host", string(h))]; !ok {
			t.Errorf("no host series for %s", h)
		}
	}
	if len(evaluated) < wantEvaluated || len(refused) < wantRefused || len(hostCases) != len(guard.CountedHosts()) {
		t.Errorf("seeded %d evaluated, %d refused, %d host series; want at least %d, %d and exactly %d", len(evaluated), len(refused), len(hostCases), wantEvaluated, wantRefused, len(guard.CountedHosts()))
	}
	for _, g := range guard.Registry() {
		if g.Counting != guard.CountingEvent {
			continue
		}
		for _, h := range g.Hosts {
			if _, ok := evaluated[set("guard", string(g.Key), "host", string(h), "readout", string(g.Readout))]; ok {
				t.Errorf("an event-counted guard %s has a case series at %s", g.Key, h)
			}
		}
	}
}

// TestRecorder_WritesTheHostRowAndEachOutcome: a record writes the host's own
// row, then each outcome, a reason only for a refusal; an outcome the
// registry does not count at this host is not written.
func TestRecorder_WritesTheHostRowAndEachOutcome(t *testing.T) {
	store := &fakeStore{}
	r := guardcount.NewRecorderWithStore(store)
	r.RecordAndCount(context.Background(), guard.HostVerdictPosted, prCase, []guard.Outcome{
		{Guard: guard.FloorPremise, Refused: true, Reason: "questionable"},
		{Guard: guard.FloorOpenFindings},
		{Guard: guard.CriterionCI, Refused: true, Reason: "failed"},          // not counted at verdict_posted
		{Guard: guard.SwitchAutonomyFreeze, Refused: true, Reason: "frozen"}, // counted by event, never by case
		{Guard: "floor.unregistered"},
	})
	want := []postgres.GuardCase{{
		Host: "verdict_posted", SubjectKind: "pull_request", SubjectRef: "acme/widgets#7", SubjectRev: "sha-1",
		Writes: []postgres.GuardCaseWrite{{Guard: "*"}, {Guard: "floor.premise", RefusedReason: "questionable"}, {Guard: "floor.open_findings"}},
	}}
	if !reflect.DeepEqual(store.got, want) {
		t.Errorf("wrote %+v, want %+v", store.got, want)
	}
}

// TestRecorder_CountsWhatTheStoreReports: the counters add one for each row
// the store reports changed, and nothing for a case already recorded.
func TestRecorder_CountsWhatTheStoreReports(t *testing.T) {
	premise, _ := guard.Lookup(guard.FloorPremise)
	findings, _ := guard.Lookup(guard.FloorOpenFindings)
	host := string(guard.HostVerdictPosted)
	hostKey := set("host", host)
	premiseEvaluated := set("guard", string(premise.Key), "host", host, "readout", string(premise.Readout))
	premiseRefused := set("guard", string(premise.Key), "host", host, "readout", string(premise.Readout), "reason", "questionable")
	findingsEvaluated := set("guard", string(findings.Key), "host", host, "readout", string(findings.Readout))
	findingsRefused := set("guard", string(findings.Key), "host", host, "readout", string(findings.Readout), "reason", "present")

	store := &fakeStore{}
	r := guardcount.NewRecorderWithStore(store)
	read := func() [5]int64 {
		e, f, h := points(t, "guard_cases_evaluated_total"), points(t, "guard_cases_refused_total"), points(t, "guard_host_cases_total")
		return [5]int64{h[hostKey], e[premiseEvaluated], f[premiseRefused], e[findingsEvaluated], f[findingsRefused]}
	}
	for _, tc := range []struct {
		name    string
		changes []postgres.GuardCaseChange
		want    [5]int64 // host, premise evaluated, premise refused, findings evaluated, findings refused
	}{
		{"a first evaluation, one floor refusing", []postgres.GuardCaseChange{
			{Guard: "*", Inserted: true}, {Guard: "floor.premise", Inserted: true, RefusedReason: "questionable"}, {Guard: "floor.open_findings", Inserted: true},
		}, [5]int64{1, 1, 1, 1, 0}},
		{"the same case again: nothing changed", nil, [5]int64{}},
		{"a refusal set on a case already evaluated", []postgres.GuardCaseChange{
			{Guard: "floor.open_findings", RefusedReason: "present"},
		}, [5]int64{0, 0, 0, 0, 1}},
	} {
		before := read()
		store.changes = tc.changes
		r.RecordAndCount(context.Background(), guard.HostVerdictPosted, prCase, []guard.Outcome{{Guard: guard.FloorPremise}, {Guard: guard.FloorOpenFindings}})
		after := read()
		var got [5]int64
		for i := range got {
			got[i] = after[i] - before[i]
		}
		if got != tc.want {
			t.Errorf("%s: counted %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestRecorder_NeverFailsItsCaller: a store error, a case with no subject and
// a nil recorder count nothing and return nothing for a host to act on.
func TestRecorder_NeverFailsItsCaller(t *testing.T) {
	total := func() int64 {
		var n int64
		for _, name := range []string{"guard_cases_evaluated_total", "guard_cases_refused_total", "guard_host_cases_total"} {
			for _, v := range points(t, name) {
				n += v
			}
		}
		return n
	}
	before := total()

	failing := &fakeStore{err: errors.New("guard_cases unavailable"), changes: []postgres.GuardCaseChange{{Guard: "*", Inserted: true}}}
	guardcount.NewRecorderWithStore(failing).RecordAndCount(context.Background(), guard.HostVerdictPosted, prCase, []guard.Outcome{{Guard: guard.FloorPremise, Refused: true, Reason: "questionable"}})

	noSubject := &fakeStore{changes: []postgres.GuardCaseChange{{Guard: "*", Inserted: true}}}
	r := guardcount.NewRecorderWithStore(noSubject)
	r.RecordAndCount(context.Background(), guard.HostVerdictPosted, guard.PullRequestSubject("acme/widgets", 7, ""), nil)
	r.RecordAndCount(context.Background(), guard.HostVerdictPosted, guard.Subject{}, nil)
	if len(noSubject.got) != 0 {
		t.Errorf("a case with no subject was written: %+v", noSubject.got)
	}

	var nilRecorder *guardcount.Recorder
	nilRecorder.RecordAndCount(context.Background(), guard.HostVerdictPosted, prCase, []guard.Outcome{{Guard: guard.FloorPremise}})

	if after := total(); after != before {
		t.Errorf("counted %d after a failed record, a case with no subject and a nil recorder, want nothing", after-before)
	}
}

// sessionCase is a session's case at the host turn_admitted.
var sessionCase = guard.SessionSubject("0b3c8f0e-6a4f-4f5e-9d0a-1c2b3d4e5f60")

// TestRecorder_RecordCountsOnlyWhenTheHostCounts: a record in a host's
// transaction writes what RecordAndCount writes, and counts nothing until
// the host counts what it returned (once its transaction commits); a store
// error, a case with no subject and a nil recorder return nothing to
// count.
func TestRecorder_RecordCountsOnlyWhenTheHostCounts(t *testing.T) {
	spendCap, _ := guard.Lookup(guard.SessionSpendCap)
	noProgress, _ := guard.Lookup(guard.SessionNoProgress)
	host := string(guard.HostTurnAdmitted)
	hostKey := set("host", host)
	capEvaluated := set("guard", string(spendCap.Key), "host", host, "readout", string(spendCap.Readout))
	noProgressRefused := set("guard", string(noProgress.Key), "host", host, "readout", string(noProgress.Readout), "reason", "no_progress")
	read := func() [3]int64 {
		e, f, h := points(t, "guard_cases_evaluated_total"), points(t, "guard_cases_refused_total"), points(t, "guard_host_cases_total")
		return [3]int64{h[hostKey], e[capEvaluated], f[noProgressRefused]}
	}
	outcomes := []guard.Outcome{{Guard: guard.SessionSpendCap}, {Guard: guard.SessionNoProgress, Refused: true, Reason: "no_progress"}}
	changes := []postgres.GuardCaseChange{{Guard: "*", Inserted: true}, {Guard: "session.spend_cap", Inserted: true}, {Guard: "session.no_progress", Inserted: true, RefusedReason: "no_progress"}}
	for _, tc := range []struct {
		name        string
		store       *fakeStore
		nilRecorder bool
		subject     guard.Subject
		writes      int
		want        [3]int64 // host cases, cap evaluated, no-progress refused, once counted
	}{
		{"a first evaluation", &fakeStore{changes: changes}, false, sessionCase, 1, [3]int64{1, 1, 1}},
		{"a store error", &fakeStore{changes: changes, err: errors.New("guard_cases unavailable")}, false, sessionCase, 1, [3]int64{}},
		{"a session with no id", &fakeStore{changes: changes}, false, guard.SessionSubject(""), 0, [3]int64{}},
		{"a nil recorder", &fakeStore{changes: changes}, true, sessionCase, 0, [3]int64{}},
	} {
		r := guardcount.NewRecorderWithStore(tc.store)
		if tc.nilRecorder {
			r = nil
		}
		before := read()
		pending := r.Record(context.Background(), nil, guard.HostTurnAdmitted, tc.subject, outcomes)
		if got := read(); got != before {
			t.Errorf("%s: counted %v before the host counted, want nothing", tc.name, [3]int64{got[0] - before[0], got[1] - before[1], got[2] - before[2]})
		}
		if len(tc.store.got) != tc.writes {
			t.Errorf("%s: wrote %d case(s), want %d", tc.name, len(tc.store.got), tc.writes)
		}
		pending.Count(context.Background())
		after := read()
		if got := [3]int64{after[0] - before[0], after[1] - before[1], after[2] - before[2]}; got != tc.want {
			t.Errorf("%s: counted %v, want %v", tc.name, got, tc.want)
		}
	}
	var zero guardcount.Pending
	before := read()
	zero.Count(context.Background())
	if read() != before {
		t.Error("the zero Pending counted")
	}
}

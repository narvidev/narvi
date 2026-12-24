package ops

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/platform"
)

// intervalLoopExemptions are the functions that open a ticker and are no
// loop the control plane runs, each with what it is instead.
var intervalLoopExemptions = map[string]string{
	"internal/adapters/inbound/wshub/client.go:pingClientLoop":           "one per browser socket, ended with it: it pings that socket's peer",
	"internal/adapters/inbound/wshub/client.go:recheckClientAccessLoop":  "one per browser socket, ended with it: it rechecks that socket's reader, and counts each check itself",
	"internal/app/modelrelay/relay.go:Relay.stream":                      "one per relayed model call, ended with it: it keeps that call's host awake while the provider is silent",
	"internal/adapters/outbound/opencode/adapter.go:Adapter.waitForTurn": "one per turn, inside the sandbox's agent, which is another process",
}

// declaredWorkers are the names of internal/platform's Worker constants.
func declaredWorkers(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "../platform/workerticks.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	ast.Inspect(file, func(n ast.Node) bool {
		if spec, ok := n.(*ast.ValueSpec); ok {
			if typ, ok := spec.Type.(*ast.Ident); ok && typ.Name == "Worker" {
				names = append(names, spec.Names[0].Name)
			}
		}
		return true
	})
	if len(names) != len(platform.Workers()) {
		t.Fatalf("%d Worker constants, %d in platform.Workers()", len(names), len(platform.Workers()))
	}
	return names
}

// TestEveryIntervalLoopCountsItsTicks: every function of the control plane
// that opens a ticker counts its ticks under a worker of its own, or is
// exempt with the reason it is no loop of the control plane's.
func TestEveryIntervalLoopCountsItsTicks(t *testing.T) {
	t.Parallel()

	loops, err := ScanIntervalLoops("../../controlplane", "../../cmd/control-plane", "../../internal")
	if err != nil {
		t.Fatal(err)
	}
	inControlPlane := loops[:0]
	for _, l := range loops {
		l.Key = strings.TrimPrefix(l.Key, "../../")
		if strings.HasPrefix(l.Key, "internal/sandboxagent/") {
			continue // another process, inside the sandbox
		}
		inControlPlane = append(inControlPlane, l)
	}
	for _, e := range CheckIntervalLoops(inControlPlane, declaredWorkers(t), intervalLoopExemptions) {
		t.Error(e)
	}
}

// TestCheckIntervalLoops: each way a loop can go uncounted is an error.
func TestCheckIntervalLoops(t *testing.T) {
	t.Parallel()

	const reason = "one per connection, ended with it, never the process's own"
	scan := func(t *testing.T, body string) []IntervalLoop {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "loop.go"), []byte("package p\n"+body), 0o600); err != nil {
			t.Fatal(err)
		}
		loops, err := ScanIntervalLoops(dir)
		if err != nil {
			t.Fatal(err)
		}
		for i := range loops {
			loops[i].Key = loops[i].Key[strings.LastIndex(loops[i].Key, "/")+1:]
		}
		return loops
	}
	const counted = `func (b *B) Run() { tk := time.NewTicker(d); ticks := platform.StartWorkerTicks(ctx, platform.WorkerA); for range tk.C { ticks.Count(ctx, b.Once()) } }`
	for _, tc := range []struct {
		name, body string
		workers    []string
		exempt     map[string]string
		want       string
	}{
		{"counted", counted, []string{"WorkerA"}, nil, ""},
		{"counted inside a closure", `func Run() { tk := time.NewTicker(d); ticks := platform.StartWorkerTicks(ctx, platform.WorkerA); tick := func() { ticks.Count(ctx, nil) }; tick(); _ = tk }`, []string{"WorkerA"}, nil, ""},
		{"no ticker", `func Run() { x.Count(ctx, nil) }`, nil, nil, ""},
		{"uncounted", `func (b *B) Run() { tk := time.NewTicker(d); _ = tk }`, nil, nil, "loop.go:B.Run opens a ticker and counts no tick"},
		{"uncounted, on time.Tick", `func Run() { for range time.Tick(d) {} }`, nil, nil, "loop.go:Run opens a ticker and counts no tick"},
		{"exempt", `func Run() { tk := time.NewTicker(d); _ = tk }`, nil, map[string]string{"loop.go:Run": reason}, ""},
		{"exempt for no reason", `func Run() { tk := time.NewTicker(d); _ = tk }`, nil, map[string]string{"loop.go:Run": "not ours"}, "needs a reason"},
		{"a stale exemption", counted, []string{"WorkerA"}, map[string]string{"loop.go:B.Run": reason}, "is stale"},
		{"started, never counted", `func Run() { tk := time.NewTicker(d); ticks := platform.StartWorkerTicks(ctx, platform.WorkerA); other.Count(ctx, nil); _ = tk }`, []string{"WorkerA"}, nil, "never counts a tick"},
		{"two loops under one worker", counted + "\n" + strings.Replace(counted, "Run", "Again", 1), []string{"WorkerA"}, nil, "platform.WorkerA is counted by loop.go:B.Again and loop.go:B.Run"},
		{"a worker with no loop", counted, []string{"WorkerA", "WorkerB"}, nil, "platform.WorkerB is counted by no loop"},
		{"an undeclared worker", counted, nil, nil, "is no declared worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := CheckIntervalLoops(scan(t, tc.body), tc.workers, tc.exempt)
			if tc.want == "" {
				if len(got) != 0 {
					t.Errorf("errors %q, want none", got)
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], tc.want) {
				t.Errorf("errors %q, want one naming %q", got, tc.want)
			}
		})
	}
}

// promDuration is d as an alert's condition writes it: whole hours, else
// whole minutes.
func promDuration(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", d/time.Hour)
	}
	return fmt.Sprintf("%dm", d/time.Minute)
}

// TestStallAlertsReadTheShippedTimeouts: the thresholds of the three stall
// alerts are the ones the shipped timeouts give, a worker's window among
// them, so an interval that moves takes its alert along.
func TestStallAlertsReadTheShippedTimeouts(t *testing.T) {
	t.Parallel()

	timeouts := platform.DefaultTimeouts()
	windows := make([]string, 0, len(platform.Workers()))
	for _, w := range platform.Workers() {
		windows = append(windows, fmt.Sprintf("%s %s", w, promDuration(timeouts.WorkerStallAfter(w))))
	}
	want := map[string]string{
		"TurnProcessingStuck": fmt.Sprintf("max(turn_processing_oldest_seconds) > %d for 5m", int(timeouts.TurnProcessingStuckAfter().Seconds())),
		"TimerPumpBehind":     fmt.Sprintf("max(session_timer_due_oldest_seconds) > %d for 5m", int(timeouts.TimerPumpBehindAfter().Seconds())),
		"WorkerStalled": `for each worker on each replica: increase(worker_ticks_total{outcome="ok"}[W]) == 0 and worker_ticks_total{outcome="ok"} >= 0 and worker_ticks_total{outcome="ok"} offset W >= 0, W by worker: ` +
			strings.Join(windows, ", "),
	}
	alerts, err := LoadAlerts("../../deploy/observability/alerts")
	if err != nil {
		t.Fatal(err)
	}
	for name, condition := range want {
		i := slices.IndexFunc(alerts, func(a Alert) bool { return a.Name == name })
		if i < 0 {
			t.Errorf("no alert %s", name)
			continue
		}
		if alerts[i].Condition != condition {
			t.Errorf("%s reads\n  %s\nwant, from the shipped timeouts,\n  %s", name, alerts[i].Condition, condition)
		}
	}
}

package services_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/domain/servicemanifest"
	"github.com/narvidev/narvi/internal/sandboxagent/boot"
	"github.com/narvidev/narvi/internal/sandboxagent/services"
	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
)

// --- small test helpers -----------------------------------------------

func intPtr(v int) *int       { return &v }
func strPtr(v string) *string { return &v }

// freePort binds to 127.0.0.1:0, reads back the actual ephemeral port the
// kernel assigned, then immediately closes the listener -- so the caller
// gets a real, currently-unused port number without ever hardcoding one.
// Between this Close and the service's own bind, any other socket can take
// the port, and portReady's dial then reaches that stranger: so it is only
// for TestRun_PortReadiness, whose subject is the port probe itself. A
// service that must never be reported ready takes neverBoundPort, and one
// whose test reads what it did takes fileReadinessURL.
func freePort(t *testing.T) int {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// neverBoundPort is a fixed, low TCP port for every test whose service
// must never be reported ready: the two timeout tests
// (TestRun_PrimaryTimeoutIsFatal, TestRun_SecondaryTimeoutLeavesProcessRunning)
// and the three whose primary exits before readiness
// (TestRun_PrimaryCrashIsFatal, TestRun_PrimaryCleanExitIsAlsoFatal,
// TestRun_MixedOutcomes_OneCrashesOneSucceeds). Each needs a port
// GUARANTEED to stay closed for as long as Run waits, not merely at one
// instant -- freePort's own "bind, read the port, close" pattern only
// proves the port was free the moment it was checked. Once closed, the
// kernel is free to hand that exact ephemeral port to any other socket on
// the machine for the rest of the test, another test's own freePort
// listener included; when it does, portReady's TCP dial legitimately
// succeeds against that unrelated listener, and Run wrongly observes
// PhaseReady -- not a bug in the code under test, but the test's own port
// choice. A timeout test then sees PhaseReady instead of PhaseTimeout
// (observed once on a loaded CI runner). A crash test sees it instead of
// PhaseFailed whenever the dial wins the race with the exit's reap, and
// Run returns nil (observed on CI and in a Linux container; a listener
// planted on the released port reproduces it every time).
//
// 1 (TCPMUX, RFC 1078) is below every mainstream OS's own ephemeral/
// dynamic port range floor (Linux and macOS/BSD both start at 32768 or
// higher), so the kernel's automatic port allocator -- the actual
// mechanism that stole freePort's own released port above -- can never
// hand it to an unrelated process, on a loaded machine or otherwise. That
// holds independent of the test process's own privilege level: the
// restriction is on what the kernel auto-assigns, not on who may
// explicitly bind low ports. Nothing on an ordinary CI runner or dev
// machine binds it on purpose either -- unlike e.g. 22 (ssh) or 631
// (cups on macOS), TCPMUX has no real-world users to collide with.
const neverBoundPort = 1

// fileReadinessURL is a health URL the test serves, answering 200 once path
// exists and 503 before: a readiness only the service that writes path can
// satisfy. Unlike a port freePort released, no other socket can answer it,
// and the service binds nothing it could be refused. The server listens for
// the whole test.
func fileReadinessURL(t *testing.T, path string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := os.Stat(path); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	return server.URL + "/ready"
}

// tcpListenerCmd is a real, separate process (python3, reliably present on
// both macOS and Linux CI) that opens a TCP listener on port after
// sleeping delaySeconds, then stays up long enough for the test to observe
// it. listen() alone (no accept() call) is sufficient for a TCP dial to
// this port to succeed, since the kernel completes the handshake into the
// backlog.
func tcpListenerCmd(port int, delaySeconds float64) string {
	return fmt.Sprintf(
		`python3 -c "import socket,time;time.sleep(%v);s=socket.socket();s.setsockopt(socket.SOL_SOCKET,socket.SO_REUSEADDR,1);s.bind(('127.0.0.1', %d));s.listen(1);time.sleep(30)"`,
		delaySeconds, port,
	)
}

// probeEnvCmd is a real, separate process (python3) that writes
// NARVI_SESSION_CONFIG's own value as seen by ITS OWN os.environ (or the
// literal "ABSENT" if unset/empty) to probeFile, whole, by a rename, then
// stays up -- so fileReadinessURL(probeFile) reports it ready once the
// file it reads is complete, without any time.Sleep-based synchronization
// on the test's own side.
func probeEnvCmd(probeFile string) string {
	return fmt.Sprintf(
		`python3 -c "import os,time; open('%s.tmp','w').write(os.environ.get('NARVI_SESSION_CONFIG') or 'ABSENT'); os.replace('%s.tmp', '%s'); time.sleep(30)"`,
		probeFile, probeFile, probeFile,
	)
}

// sleepWithPIDFileCmd records its own pid to pidFile immediately, then
// sleeps -- used to independently prove (via syscall.Kill(pid, 0), the
// same POSIX signal-0 liveness check internal/sandboxagent/supervisor's
// own tests use) that a service Run() left running is genuinely still
// alive, not proactively stopped.
func sleepWithPIDFileCmd(pidFile string, sleepSeconds int) string {
	return fmt.Sprintf(`echo $$ > '%s'; sleep %d`, pidFile, sleepSeconds)
}

func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func waitForPIDFile(t *testing.T, path string) int {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			trimmed := strings.TrimSpace(string(raw))
			if trimmed != "" {
				pid, convErr := strconv.Atoi(trimmed)
				if convErr == nil {
					return pid
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("pid file %s never populated", path)
	return 0
}

// eventCollector is a test ProgressReporter that records every event it
// receives, safe for concurrent use since Run reports from multiple
// per-service goroutines.
type eventCollector struct {
	mu     sync.Mutex
	events []services.BootProgressEvent
}

func (c *eventCollector) report(e services.BootProgressEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *eventCollector) all() []services.BootProgressEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]services.BootProgressEvent(nil), c.events...)
}

func (c *eventCollector) forService(name string) []services.BootProgressEvent {
	c.mu.Lock()
	defer c.mu.Unlock()

	var out []services.BootProgressEvent
	for _, e := range c.events {
		if e.ServiceName == name {
			out = append(out, e)
		}
	}
	return out
}

// assertSequence checks collector recorded exactly [PhaseStarting, want]
// for serviceName, in that order.
func assertSequence(t *testing.T, collector *eventCollector, serviceName string, want services.Phase) {
	t.Helper()

	got := collector.forService(serviceName)
	if len(got) != 2 {
		t.Fatalf("service %q: got %d events, want 2 (PhaseStarting then %s): %+v", serviceName, len(got), want, got)
	}
	if got[0].Phase != services.PhaseStarting {
		t.Errorf("service %q: first event phase = %s, want %s", serviceName, got[0].Phase, services.PhaseStarting)
	}
	if got[1].Phase != want {
		t.Errorf("service %q: second event phase = %s, want %s", serviceName, got[1].Phase, want)
	}
	if want == services.PhaseFailed && got[1].Err == nil {
		t.Errorf("service %q: PhaseFailed event has nil Err, want non-nil", serviceName)
	}
	if want != services.PhaseFailed && got[1].Err != nil {
		t.Errorf("service %q: phase %s event has non-nil Err = %v, want nil", serviceName, want, got[1].Err)
	}
}

func stopAllOnCleanup(t *testing.T, sup *supervisor.Supervisor) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = sup.StopAll(ctx, time.Second)
	})
}

// --- tests --------------------------------------------------------------

func TestRun_PortReadiness(t *testing.T) {
	t.Parallel()

	port := freePort(t)
	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	manifest := servicemanifest.Manifest{Services: []servicemanifest.Service{
		{
			Name:        "web",
			Cmd:         tcpListenerCmd(port, 0),
			Readiness:   servicemanifest.Readiness{Port: intPtr(port)},
			Criticality: servicemanifest.CriticalityPrimary,
		},
	}}

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, nil, collector.report,
		5*time.Second, 50*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}

	assertSequence(t, collector, "web", services.PhaseReady)
}

// TestRun_EnvExcludesSessionConfig proves the real regression this Step's
// env-leak remediation fixes: a services.yml command spawned via Run must
// NOT inherit NARVI_SESSION_CONFIG (the sandbox's own plaintext bearer
// token) when the caller passes supervisor.EnvWithout(boot.
// SessionConfigEnvVar) as Run's own env parameter -- exactly what
// internal/sandboxagent/boot.RunBoot does in production (runboot.go).
// t.Setenv sets the marker on the TEST process itself; EnvWithout reads it
// straight from os.Environ() at call time, so this is a real, observed
// process-level exclusion, not a mock.
func TestRun_EnvExcludesSessionConfig(t *testing.T) {
	// Not t.Parallel(): t.Setenv forbids combining the two.
	t.Setenv("NARVI_SESSION_CONFIG", "marker-should-not-reach-child")

	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	probeFile := filepath.Join(t.TempDir(), "probe")
	manifest := servicemanifest.Manifest{Services: []servicemanifest.Service{
		{
			Name:        "probe",
			Cmd:         probeEnvCmd(probeFile),
			Readiness:   servicemanifest.Readiness{Health: strPtr(fileReadinessURL(t, probeFile))},
			Criticality: servicemanifest.CriticalityPrimary,
		},
	}}

	env := supervisor.EnvWithout(boot.SessionConfigEnvVar)

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, env, collector.report,
		5*time.Second, 50*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	assertSequence(t, collector, "probe", services.PhaseReady)

	got, err := os.ReadFile(probeFile)
	if err != nil {
		t.Fatalf("read probe file: %v", err)
	}
	if string(got) != "ABSENT" {
		t.Errorf("probe file = %q, want %q (NARVI_SESSION_CONFIG must not reach the spawned service)", got, "ABSENT")
	}
}

func TestRun_HealthReadiness(t *testing.T) {
	t.Parallel()

	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	// The health URL answers 503 until the service, after a short delay,
	// writes started: the readiness poll loop is exercised rather than
	// succeeding on the very first attempt.
	started := filepath.Join(t.TempDir(), "started")
	manifest := servicemanifest.Manifest{Services: []servicemanifest.Service{
		{
			Name:        "mock-api",
			Cmd:         fmt.Sprintf(`sleep 0.3 && touch '%s' && exec sleep 30`, started),
			Readiness:   servicemanifest.Readiness{Health: strPtr(fileReadinessURL(t, started))},
			Criticality: servicemanifest.CriticalityPrimary,
		},
	}}

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, nil, collector.report,
		5*time.Second, 50*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}

	assertSequence(t, collector, "mock-api", services.PhaseReady)
}

func TestRun_PrimaryCrashIsFatal(t *testing.T) {
	t.Parallel()

	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	manifest := servicemanifest.Manifest{Services: []servicemanifest.Service{
		{
			Name:        "crashes",
			Cmd:         "exit 1",
			Readiness:   servicemanifest.Readiness{Port: intPtr(neverBoundPort)}, // never opened by "exit 1"
			Criticality: servicemanifest.CriticalityPrimary,
		},
	}}

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, nil, collector.report,
		5*time.Second, 50*time.Millisecond, nil)
	if err == nil {
		t.Fatal("Run() error = nil, want a fatal error (primary service crashed before ready)")
	}

	assertSequence(t, collector, "crashes", services.PhaseFailed)
}

// TestRun_PrimaryCleanExitIsAlsoFatal proves the foreground-only assumption
// documented in doc.go/exitErr: a CLEAN exit (code 0) before readiness is
// just as much a failure as a nonzero one -- a service is expected to keep
// running once started, so any exit at all before it ever became ready is
// unexpected, regardless of exit code. This exercises exitErr's final
// branch (Err == nil, ExitCode == 0), which TestRun_PrimaryCrashIsFatal's
// "exit 1" case does not reach.
func TestRun_PrimaryCleanExitIsAlsoFatal(t *testing.T) {
	t.Parallel()

	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	manifest := servicemanifest.Manifest{Services: []servicemanifest.Service{
		{
			Name:        "exits-cleanly",
			Cmd:         "exit 0",
			Readiness:   servicemanifest.Readiness{Port: intPtr(neverBoundPort)}, // never opened by "exit 0"
			Criticality: servicemanifest.CriticalityPrimary,
		},
	}}

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, nil, collector.report,
		5*time.Second, 50*time.Millisecond, nil)
	if err == nil {
		t.Fatal("Run() error = nil, want a fatal error (a clean exit(0) before readiness is still a crash here)")
	}

	// assertSequence itself asserts a non-nil Err for PhaseFailed -- this is
	// what proves exitErr's clean-exit branch produces a real, non-nil
	// error rather than being mistaken for success.
	assertSequence(t, collector, "exits-cleanly", services.PhaseFailed)
}

// TestRun_MixedOutcomes_OneCrashesOneSucceeds proves there is no cross-talk
// between concurrently-running services: one primary service crashing must
// not affect a SIBLING primary service's own independent readiness outcome,
// and Run's fatal path must not proactively stop the sibling that DID
// succeed (matching internal/sandboxagent/boot.RunHooks' own precedent of
// never calling StopAll on a fatal failure).
func TestRun_MixedOutcomes_OneCrashesOneSucceeds(t *testing.T) {
	t.Parallel()

	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	pidFile := filepath.Join(t.TempDir(), "survivor.pid")

	manifest := servicemanifest.Manifest{Services: []servicemanifest.Service{
		{
			Name:        "crashes",
			Cmd:         "exit 1",
			Readiness:   servicemanifest.Readiness{Port: intPtr(neverBoundPort)}, // never opened by "exit 1"
			Criticality: servicemanifest.CriticalityPrimary,
		},
		{
			Name:        "survives",
			Cmd:         sleepWithPIDFileCmd(pidFile, 30),
			Readiness:   servicemanifest.Readiness{Health: strPtr(fileReadinessURL(t, pidFile))},
			Criticality: servicemanifest.CriticalityPrimary,
		},
	}}

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, nil, collector.report,
		5*time.Second, 50*time.Millisecond, nil)
	if err == nil {
		t.Fatal("Run() error = nil, want a fatal error naming the crashed service")
	}
	if !strings.Contains(err.Error(), "crashes") {
		t.Errorf("Run() error = %v, want it to name the crashed service %q", err, "crashes")
	}

	assertSequence(t, collector, "crashes", services.PhaseFailed)
	assertSequence(t, collector, "survives", services.PhaseReady)

	survivorPID := waitForPIDFile(t, pidFile)
	if !processAlive(survivorPID) {
		t.Errorf("survivor pid %d not alive after Run() returned -- a sibling's crash must not stop it "+
			"(Run never calls StopAll on its own fatal path)", survivorPID)
	}
}

func TestRun_SecondaryTimeoutLeavesProcessRunning(t *testing.T) {
	t.Parallel()

	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	pidFile := filepath.Join(t.TempDir(), "svc.pid")
	manifest := servicemanifest.Manifest{Services: []servicemanifest.Service{
		{
			Name:        "slow-secondary",
			Cmd:         sleepWithPIDFileCmd(pidFile, 30),
			Readiness:   servicemanifest.Readiness{Port: intPtr(neverBoundPort)}, // never opened by the script above
			Criticality: servicemanifest.CriticalitySecondary,
		},
	}}

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, nil, collector.report,
		300*time.Millisecond, 30*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("Run() error = %v, want nil (a secondary service's timeout is only a warning)", err)
	}

	assertSequence(t, collector, "slow-secondary", services.PhaseTimeout)

	pid := waitForPIDFile(t, pidFile)
	if !processAlive(pid) {
		t.Errorf("pid %d not alive after Run() timed out on a secondary service -- it must be left running, not killed", pid)
	}
}

func TestRun_PrimaryTimeoutIsFatal(t *testing.T) {
	t.Parallel()

	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	pidFile := filepath.Join(t.TempDir(), "svc.pid")
	manifest := servicemanifest.Manifest{Services: []servicemanifest.Service{
		{
			Name:        "slow-primary",
			Cmd:         sleepWithPIDFileCmd(pidFile, 30),
			Readiness:   servicemanifest.Readiness{Port: intPtr(neverBoundPort)}, // never opened by the script above
			Criticality: servicemanifest.CriticalityPrimary,
		},
	}}

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, nil, collector.report,
		300*time.Millisecond, 30*time.Millisecond, nil)
	if err == nil {
		t.Fatal("Run() error = nil, want a fatal error (primary service never became ready)")
	}

	assertSequence(t, collector, "slow-primary", services.PhaseTimeout)
}

// TestRun_ServicesRunConcurrently proves, by order and not by elapsed
// time, that Run starts every service before any of them is ready and
// waits on their readiness all at once -- not one service at a time, in
// any order.
//
// Each service's readiness is a health URL on a server this test runs.
// The server answers 503 to every probe until each of the three URLs has
// been probed at least once, and 200 from then on. A readiness wait ends
// only on a 200, so none can end before all three waits have probed. At
// the moment the last of them first probes, all three are in flight
// together.
//
// A Run that waits on one service at a time probes only that service's
// URL, whichever service it starts with. It gets 503 until the readiness
// timeout, and Run returns an error. The same happens to a Run that waits
// on two services at a time, and to a Run that spawns one service and
// waits for it before spawning the next.
//
// So the readiness timeout below only detects a hang. The passing path
// does not have to beat it: nothing waits on a clock, and a loaded runner
// only makes the probes slower. The services only sleep, and readiness is
// the test's own server, so the test needs neither python3 nor a port that
// freePort released.
//
// An earlier form of this test bounded Run's elapsed time by the sum of
// three staggered sleeps. That is a wall-clock bound over interpreter
// start-up, and a busy runner broke it with the code correct ("Run()
// took 2.206698958s, want well under the sequential sum 2s").
func TestRun_ServicesRunConcurrently(t *testing.T) {
	t.Parallel()

	names := []string{"first", "second", "third"}

	var (
		mu     sync.Mutex
		probed = map[string]bool{}
	)
	barrier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		probed[strings.TrimPrefix(r.URL.Path, "/")] = true
		allProbed := len(probed) == len(names)
		mu.Unlock()
		if !allProbed {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(barrier.Close)

	manifest := servicemanifest.Manifest{}
	for _, name := range names {
		manifest.Services = append(manifest.Services, servicemanifest.Service{
			Name:        name,
			Cmd:         "exec sleep 120",
			Readiness:   servicemanifest.Readiness{Health: strPtr(barrier.URL + "/" + name)},
			Criticality: servicemanifest.CriticalityPrimary,
		})
	}

	sup := supervisor.New()
	stopAllOnCleanup(t, sup)

	collector := &eventCollector{}
	err := services.Run(context.Background(), sup, t.TempDir(), manifest, nil, collector.report,
		30*time.Second, 50*time.Millisecond, nil)
	if err != nil {
		t.Fatalf("Run() error = %v, want nil -- a readiness wait that never got its 200 means Run did not wait on all three services at once", err)
	}

	mu.Lock()
	gotProbed := len(probed)
	mu.Unlock()
	if gotProbed != len(names) {
		t.Errorf("the barrier saw %d of %d readiness URLs probed, want all of them -- Run reported ready without checking", gotProbed, len(names))
	}

	// Run spawns, and so reports PhaseStarting, in manifest order. The
	// ready reports may come in any order, but only after every start.
	got := collector.all()
	if len(got) != 2*len(names) {
		t.Fatalf("events = %+v, want each service started, then each ready", got)
	}
	for i, name := range names {
		if got[i].ServiceName != name || got[i].Phase != services.PhaseStarting {
			t.Errorf("event[%d] = %+v, want %s starting -- every service starts before any is ready", i, got[i], name)
		}
	}
	ready := map[string]bool{}
	for _, e := range got[len(names):] {
		if e.Phase != services.PhaseReady || e.Err != nil {
			t.Errorf("event %+v after the starts, want only ready events", e)
		}
		ready[e.ServiceName] = true
	}
	if len(ready) != len(names) {
		t.Errorf("ready events %+v name %d services, want each of %v once", got[len(names):], len(ready), names)
	}
}

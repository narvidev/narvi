package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/narvidev/narvi/internal/domain/platformswitch"
)

// switchOn reads the switch as on: the runtime has turned nothing off.
func switchOn(context.Context) bool { return true }

// fakeSwitches answers from a fixed set of runtime offs, as the real
// reader folds them (platformswitch.Effective), and counts its reads.
type fakeSwitches struct {
	offs  platformswitch.Offs
	read  bool
	reads int
}

// on is the reader's On bound to s, as controlplane/serve.go binds it.
func (f *fakeSwitches) on(s platformswitch.Switch) func(context.Context) bool {
	return func(context.Context) bool {
		f.reads++
		return platformswitch.Effective(s, true, f.offs, f.read)
	}
}

// TestRequireEnabled pins the gate's answers: the environment's off
// answers 503 with no read, as before; a runtime off, an implied one and
// an unreadable store answer the same 503 body; only an effective switch
// reaches next.
func TestRequireEnabled(t *testing.T) {
	for _, tc := range []struct {
		name       string
		configured bool
		switches   *fakeSwitches
		s          platformswitch.Switch
		wantNext   bool
		wantReads  int
	}{
		{name: "configured off", configured: false, switches: &fakeSwitches{read: true}, s: platformswitch.MCP, wantNext: false, wantReads: 0},
		{name: "configured on, nothing off", configured: true, switches: &fakeSwitches{read: true}, s: platformswitch.MCP, wantNext: true, wantReads: 1},
		{name: "turned off at runtime", configured: true, switches: &fakeSwitches{read: true, offs: platformswitch.Offs{platformswitch.MCP: true}}, s: platformswitch.MCP, wantNext: false, wantReads: 1},
		{name: "dynamic registration off at runtime", configured: true, switches: &fakeSwitches{read: true, offs: platformswitch.Offs{platformswitch.MCPDCR: true}}, s: platformswitch.MCPDCR, wantNext: false, wantReads: 1},
		{name: "another switch off", configured: true, switches: &fakeSwitches{read: true, offs: platformswitch.Offs{platformswitch.MCPDCR: true}}, s: platformswitch.MCP, wantNext: true, wantReads: 1},
		{name: "unreadable", configured: true, switches: &fakeSwitches{read: false}, s: platformswitch.MCP, wantNext: false, wantReads: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var called bool
			h := RequireEnabled(tc.configured, tc.switches.on(tc.s))(passthroughHandler(&called))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mcp", nil))

			if called != tc.wantNext {
				t.Fatalf("next called = %v, want %v", called, tc.wantNext)
			}
			if tc.switches.reads != tc.wantReads {
				t.Errorf("reads = %d, want %d", tc.switches.reads, tc.wantReads)
			}
			if tc.wantNext {
				if rec.Code != http.StatusTeapot {
					t.Errorf("status = %d, want the passthrough sentinel %d", rec.Code, http.StatusTeapot)
				}
				return
			}
			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
			}
			if got := rec.Body.String(); got != disabledBody {
				t.Errorf("body = %q, want %q", got, disabledBody)
			}
			if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
		})
	}
}

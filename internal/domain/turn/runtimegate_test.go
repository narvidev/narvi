package turn

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// TestDecideRuntimeGate pins the gate's truth table: a turn is sent to a
// gen whose agent stated the session's runtime; an OpenCode session is
// never held, since an agent that states no runtime predates the statement
// and runs OpenCode; a pi session waits for a gen that has sent no ready,
// and is never sent to one whose agent stated none, whatever its
// SESSION_CONFIG asked for. A gen running another runtime is retired, its
// snapshot cleared, only while a snapshot could bring it back; a fresh one
// is refused, never retired.
func TestDecideRuntimeGate(t *testing.T) {
	t.Parallel()
	const (
		oc = agentruntime.OpenCode
		pi = agentruntime.Pi
	)
	for _, tc := range []struct {
		name string
		f    RuntimeGateFacts
		want RuntimeGateAction
	}{
		{name: "opencode: a current agent states opencode", f: RuntimeGateFacts{Session: oc, Stated: oc}, want: RuntimeProceed},
		{name: "opencode: an older agent states none", f: RuntimeGateFacts{Session: oc}, want: RuntimeProceed},
		{name: "opencode: an older agent states none, with a snapshot", f: RuntimeGateFacts{Session: oc, HasSnapshot: true}, want: RuntimeProceed},
		{name: "opencode: a gen awaiting its ready", f: RuntimeGateFacts{Session: oc, AwaitingReady: true}, want: RuntimeProceed},
		{name: "opencode: a fresh gen states pi", f: RuntimeGateFacts{Session: oc, Stated: pi}, want: RuntimeRefuse},
		{name: "opencode: a gen with a snapshot states pi", f: RuntimeGateFacts{Session: oc, Stated: pi, HasSnapshot: true}, want: RuntimeRetireGen},
		{name: "pi: a current agent states pi", f: RuntimeGateFacts{Session: pi, Stated: pi}, want: RuntimeProceed},
		{name: "pi: a current agent states pi, with a snapshot", f: RuntimeGateFacts{Session: pi, Stated: pi, HasSnapshot: true}, want: RuntimeProceed},
		{name: "pi: a gen awaiting its ready", f: RuntimeGateFacts{Session: pi, AwaitingReady: true}, want: RuntimeWait},
		{name: "pi: a gen awaiting its ready, with a snapshot", f: RuntimeGateFacts{Session: pi, AwaitingReady: true, HasSnapshot: true}, want: RuntimeWait},
		{name: "pi: an older agent states none, fresh gen", f: RuntimeGateFacts{Session: pi}, want: RuntimeRefuse},
		{name: "pi: an older agent states none, with a snapshot", f: RuntimeGateFacts{Session: pi, HasSnapshot: true}, want: RuntimeRetireGen},
		{name: "pi: a fresh gen states opencode", f: RuntimeGateFacts{Session: pi, Stated: oc}, want: RuntimeRefuse},
		{name: "pi: a gen with a snapshot states opencode", f: RuntimeGateFacts{Session: pi, Stated: oc, HasSnapshot: true}, want: RuntimeRetireGen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DecideRuntimeGate(tc.f); got != tc.want {
				t.Errorf("DecideRuntimeGate(%+v) = %s, want %s", tc.f, got, tc.want)
			}
		})
	}
}

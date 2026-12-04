package turn

import "testing"

// TestDecideControlPlanePushGate pins the gate's truth table: a session
// whose turns push nothing -- a review session, a shadow session, one with
// no repo naming a branch -- is never held, whatever its gen; a session
// that pushes is sent only to a gen that advertised it pushes through the
// control plane. A gen without it is retired, its snapshot cleared, only
// while a snapshot could bring it back; a fresh one is refused, never
// retired; one awaiting its ready is waited for.
func TestDecideControlPlanePushGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		f    ControlPlanePushGateFacts
		want ControlPlanePushGateAction
	}{
		{name: "pushes: a capable gen", f: ControlPlanePushGateFacts{PushesABranch: true, GenCapable: true}, want: ControlPlanePushProceed},
		{name: "pushes: a capable gen with a snapshot", f: ControlPlanePushGateFacts{PushesABranch: true, GenCapable: true, HasSnapshot: true}, want: ControlPlanePushProceed},
		{name: "pushes: a gen awaiting its ready", f: ControlPlanePushGateFacts{PushesABranch: true, AwaitingReady: true}, want: ControlPlanePushWait},
		{name: "pushes: a gen awaiting its ready, with a snapshot", f: ControlPlanePushGateFacts{PushesABranch: true, AwaitingReady: true, HasSnapshot: true}, want: ControlPlanePushWait},
		{name: "pushes: an old gen with a snapshot", f: ControlPlanePushGateFacts{PushesABranch: true, HasSnapshot: true}, want: ControlPlanePushRetireGen},
		{name: "pushes: an old fresh gen", f: ControlPlanePushGateFacts{PushesABranch: true}, want: ControlPlanePushRefuse},
		{name: "review: an old gen with a snapshot", f: ControlPlanePushGateFacts{Review: true, PushesABranch: true, HasSnapshot: true}, want: ControlPlanePushProceed},
		{name: "review: an old fresh gen", f: ControlPlanePushGateFacts{Review: true, PushesABranch: true}, want: ControlPlanePushProceed},
		{name: "review: a gen awaiting its ready", f: ControlPlanePushGateFacts{Review: true, PushesABranch: true, AwaitingReady: true}, want: ControlPlanePushProceed},
		{name: "shadow: an old gen with a snapshot", f: ControlPlanePushGateFacts{Shadow: true, PushesABranch: true, HasSnapshot: true}, want: ControlPlanePushProceed},
		{name: "shadow: an old fresh gen", f: ControlPlanePushGateFacts{Shadow: true, PushesABranch: true}, want: ControlPlanePushProceed},
		{name: "no branch: an old gen with a snapshot", f: ControlPlanePushGateFacts{HasSnapshot: true}, want: ControlPlanePushProceed},
		{name: "no branch: an old fresh gen", f: ControlPlanePushGateFacts{}, want: ControlPlanePushProceed},
		{name: "no branch: a gen awaiting its ready", f: ControlPlanePushGateFacts{AwaitingReady: true}, want: ControlPlanePushProceed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := DecideControlPlanePushGate(tc.f); got != tc.want {
				t.Errorf("DecideControlPlanePushGate(%+v) = %s, want %s", tc.f, got, tc.want)
			}
		})
	}
}

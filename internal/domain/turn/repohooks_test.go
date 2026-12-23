package turn

import "testing"

// TestDecideRepoHooksGate pins the gate's whole truth table: a review
// session's turn is sent only to a gen that was told to skip the
// repository's hooks and advertised it honours that; a gen that was not
// told is retired.
func TestDecideRepoHooksGate(t *testing.T) {
	for _, tc := range []struct {
		name string
		f    RepoHooksGateFacts
		want RepoHooksGateAction
	}{
		{name: "told, a capable gen", f: RepoHooksGateFacts{Told: true, GenCapable: true}, want: RepoHooksProceed},
		{name: "told, a capable gen with a snapshot", f: RepoHooksGateFacts{Told: true, GenCapable: true, HasSnapshot: true}, want: RepoHooksProceed},
		{name: "told, a gen awaiting its ready", f: RepoHooksGateFacts{Told: true, AwaitingReady: true, HasSnapshot: true}, want: RepoHooksWait},
		{name: "told, an old gen with a snapshot", f: RepoHooksGateFacts{Told: true, HasSnapshot: true}, want: RepoHooksRetireGen},
		{name: "told, an old fresh gen", f: RepoHooksGateFacts{Told: true}, want: RepoHooksRefuse},
		{name: "not told, a capable gen", f: RepoHooksGateFacts{GenCapable: true}, want: RepoHooksRetireNotTold},
		{name: "not told, a capable gen with a snapshot", f: RepoHooksGateFacts{GenCapable: true, HasSnapshot: true}, want: RepoHooksRetireNotTold},
		{name: "not told, a gen awaiting its ready", f: RepoHooksGateFacts{AwaitingReady: true}, want: RepoHooksRetireNotTold},
		{name: "not told, an old gen", f: RepoHooksGateFacts{}, want: RepoHooksRetireNotTold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecideRepoHooksGate(tc.f); got != tc.want {
				t.Errorf("DecideRepoHooksGate(%+v) = %s, want %s", tc.f, got, tc.want)
			}
		})
	}
}

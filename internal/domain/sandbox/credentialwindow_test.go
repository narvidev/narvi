package sandbox_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/sandbox"
)

// TestBootWindow pins the boot window: a gen in spawning, connecting or
// booting, or suspect after one of those, with no turn dispatched to it.
// Every known state is a row, with and without a dispatched turn, and so
// is every state a suspect gen can be suspected from.
func TestBootWindow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		facts sandbox.BootWindowFacts
		want  bool
	}{
		{name: "pending", facts: sandbox.BootWindowFacts{Status: sandbox.StatePending}},
		{name: "spawning", facts: sandbox.BootWindowFacts{Status: sandbox.StateSpawning}, want: true},
		{name: "connecting", facts: sandbox.BootWindowFacts{Status: sandbox.StateConnecting}, want: true},
		{name: "booting", facts: sandbox.BootWindowFacts{Status: sandbox.StateBooting}, want: true},
		{name: "ready", facts: sandbox.BootWindowFacts{Status: sandbox.StateReady}},
		{name: "snapshotting", facts: sandbox.BootWindowFacts{Status: sandbox.StateSnapshotting}},
		{name: "stopped", facts: sandbox.BootWindowFacts{Status: sandbox.StateStopped}},
		{name: "failed", facts: sandbox.BootWindowFacts{Status: sandbox.StateFailed}},
		{name: "stale", facts: sandbox.BootWindowFacts{Status: sandbox.StateStale}},
		{name: "an unknown state", facts: sandbox.BootWindowFacts{Status: sandbox.State("some_future_status")}},

		{name: "suspect, nothing recorded before", facts: sandbox.BootWindowFacts{Status: sandbox.StateSuspect}},
		{name: "suspect, from spawning", facts: sandbox.BootWindowFacts{Status: sandbox.StateSuspect, PreSuspectStatus: sandbox.StateSpawning}, want: true},
		{name: "suspect, from connecting", facts: sandbox.BootWindowFacts{Status: sandbox.StateSuspect, PreSuspectStatus: sandbox.StateConnecting}, want: true},
		{name: "suspect, from booting", facts: sandbox.BootWindowFacts{Status: sandbox.StateSuspect, PreSuspectStatus: sandbox.StateBooting}, want: true},
		{name: "suspect, from ready", facts: sandbox.BootWindowFacts{Status: sandbox.StateSuspect, PreSuspectStatus: sandbox.StateReady}},
		{name: "suspect, from snapshotting", facts: sandbox.BootWindowFacts{Status: sandbox.StateSuspect, PreSuspectStatus: sandbox.StateSnapshotting}},
		{name: "suspect, from an unknown state", facts: sandbox.BootWindowFacts{Status: sandbox.StateSuspect, PreSuspectStatus: sandbox.State("some_future_status")}},
		{name: "a boot state recorded, but not suspect", facts: sandbox.BootWindowFacts{Status: sandbox.StateReady, PreSuspectStatus: sandbox.StateBooting}},

		{name: "spawning, a turn dispatched", facts: sandbox.BootWindowFacts{Status: sandbox.StateSpawning, TurnDispatched: true}},
		{name: "connecting, a turn dispatched", facts: sandbox.BootWindowFacts{Status: sandbox.StateConnecting, TurnDispatched: true}},
		{name: "booting, a turn dispatched", facts: sandbox.BootWindowFacts{Status: sandbox.StateBooting, TurnDispatched: true}},
		{name: "suspect from booting, a turn dispatched", facts: sandbox.BootWindowFacts{Status: sandbox.StateSuspect, PreSuspectStatus: sandbox.StateBooting, TurnDispatched: true}},
		{name: "ready, a turn dispatched", facts: sandbox.BootWindowFacts{Status: sandbox.StateReady, TurnDispatched: true}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sandbox.BootWindow(tc.facts); got != tc.want {
				t.Errorf("BootWindow(%+v) = %v, want %v", tc.facts, got, tc.want)
			}
		})
	}
}

// TestPushDeliveryOpen pins the push window: open only for a live push
// decision, not cancelled, whose delivery is under way. Every other
// combination of the three facts is closed.
func TestPushDeliveryOpen(t *testing.T) {
	t.Parallel()

	live, shadow := false, true
	tests := []struct {
		name  string
		facts sandbox.PushDeliveryFacts
		want  bool
	}{
		{name: "live, delivery open", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &live, DeliveryOpen: true}, want: true},
		{name: "live, delivery closed", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &live}},
		{name: "live, cancelled, delivery open", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &live, Cancelled: true, DeliveryOpen: true}},
		{name: "live, cancelled, delivery closed", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &live, Cancelled: true}},
		{name: "shadow, delivery open", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &shadow, DeliveryOpen: true}},
		{name: "shadow, delivery closed", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &shadow}},
		{name: "no decision outstanding, delivery open", facts: sandbox.PushDeliveryFacts{DeliveryOpen: true}},
		{name: "no decision outstanding, cancelled, delivery open", facts: sandbox.PushDeliveryFacts{Cancelled: true, DeliveryOpen: true}},
		{name: "nothing recorded", facts: sandbox.PushDeliveryFacts{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := sandbox.PushDeliveryOpen(tc.facts); got != tc.want {
				t.Errorf("PushDeliveryOpen(%+v) = %v, want %v", tc.facts, got, tc.want)
			}
		})
	}
}

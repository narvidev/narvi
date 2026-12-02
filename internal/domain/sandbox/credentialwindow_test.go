package sandbox_test

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/sandbox"
)

// TestBootWindow pins the boot window over every known state: exactly
// spawning, connecting and booting. Suspect, ready, snapshotting, the dead
// states and an unknown state all read as outside it.
func TestBootWindow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status sandbox.State
		want   bool
	}{
		{sandbox.StatePending, false},
		{sandbox.StateSpawning, true},
		{sandbox.StateConnecting, true},
		{sandbox.StateBooting, true},
		{sandbox.StateReady, false},
		{sandbox.StateSnapshotting, false},
		{sandbox.StateSuspect, false},
		{sandbox.StateStopped, false},
		{sandbox.StateFailed, false},
		{sandbox.StateStale, false},
		{sandbox.State("some_future_status"), false}, // allow-list, not deny-list
	}

	for _, tc := range tests {
		t.Run(string(tc.status), func(t *testing.T) {
			t.Parallel()
			if got := sandbox.BootWindow(tc.status); got != tc.want {
				t.Errorf("BootWindow(%s) = %v, want %v", tc.status, got, tc.want)
			}
		})
	}
}

// TestPushDeliveryOpen pins the push window: open only for a live push
// decision, not cancelled, whose delivery has started. Every other
// combination of the three facts is closed.
func TestPushDeliveryOpen(t *testing.T) {
	t.Parallel()

	live, shadow := false, true
	tests := []struct {
		name  string
		facts sandbox.PushDeliveryFacts
		want  bool
	}{
		{name: "live, delivery started", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &live, DeliveryStarted: true}, want: true},
		{name: "live, delivery closed", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &live}},
		{name: "live, cancelled, delivery started", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &live, Cancelled: true, DeliveryStarted: true}},
		{name: "live, cancelled, delivery closed", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &live, Cancelled: true}},
		{name: "shadow, delivery started", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &shadow, DeliveryStarted: true}},
		{name: "shadow, delivery closed", facts: sandbox.PushDeliveryFacts{SuppressedInShadow: &shadow}},
		{name: "no decision outstanding, delivery started", facts: sandbox.PushDeliveryFacts{DeliveryStarted: true}},
		{name: "no decision outstanding, cancelled, delivery started", facts: sandbox.PushDeliveryFacts{Cancelled: true, DeliveryStarted: true}},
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

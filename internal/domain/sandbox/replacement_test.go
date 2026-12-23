package sandbox

import (
	"slices"
	"testing"
)

// TestReplacementFor: each trigger that supersedes a gen records its own
// name, a rotation records the rotation, and every value is a declared one.
func TestReplacementFor(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		trigger  TriggerKind
		rotating bool
		want     Replacement
	}{
		{TriggerSpawn, false, ReplacedBySpawn},
		{TriggerForceRespawn, false, ReplacedByForceRespawn},
		{TriggerRestore, false, ReplacedByRestore},
		{TriggerResume, false, ReplacedByResume},
		{TriggerSpawn, true, ReplacedByRotation},
		{TriggerRestore, true, ReplacedByRotation},
	} {
		got := ReplacementFor(tc.trigger, tc.rotating)
		if got != tc.want {
			t.Errorf("ReplacementFor(%s, rotating %v) = %q, want %q", tc.trigger, tc.rotating, got, tc.want)
		}
		if !slices.Contains(Replacements(), got) {
			t.Errorf("ReplacementFor(%s, rotating %v) = %q, which Replacements does not list", tc.trigger, tc.rotating, got)
		}
	}
}

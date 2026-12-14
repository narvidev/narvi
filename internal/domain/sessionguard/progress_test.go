package sessionguard

import "testing"

// TestProgressKinds: the kinds a writer stores are the column's default and
// §40.3's three signals, spelled as sessions.progress_observed_kind stores
// them, and the window measured since the migration is the empty kind,
// stored as NULL and never written.
func TestProgressKinds(t *testing.T) {
	t.Parallel()
	want := []string{"session_started", "pr_created", "pr_merged", "person_resumed"}
	got := ProgressKinds()
	if len(got) != len(want) {
		t.Fatalf("ProgressKinds() = %q, want %q", got, want)
	}
	for i, k := range got {
		if string(k) != want[i] {
			t.Errorf("ProgressKinds()[%d] = %q, want %q", i, k, want[i])
		}
		if k == ProgressSinceMeasured {
			t.Errorf("ProgressKinds() holds the empty kind, which is never written")
		}
	}
	if ProgressSinceMeasured != "" {
		t.Errorf("ProgressSinceMeasured = %q, want the empty kind (NULL)", ProgressSinceMeasured)
	}
}

// TestMarksProgress: only a person's act admitted by the guard is a
// resumption. An automatic producer, a turn an MCP client drives (both
// OriginAutomatic) and a queued turn's dispatch are not (the owner,
// 2026-12-14).
func TestMarksProgress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		origin Origin
		want   bool
	}{
		{OriginPerson, true},
		{OriginAutomatic, false},
		{OriginDispatch, false},
		{Origin(0), false},
	} {
		if got := MarksProgress(tc.origin); got != tc.want {
			t.Errorf("MarksProgress(%s) = %t, want %t", tc.origin, got, tc.want)
		}
	}
}

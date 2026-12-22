package sessionactor

import (
	"context"
	"testing"
)

func TestMetricRuntime(t *testing.T) {
	t.Parallel()

	name := func(s string) *string { return &s }
	for _, tt := range []struct {
		name    string
		runtime *string
		want    string
	}{
		{"OpenCode", name("opencode"), "opencode"},
		{"pi", name("pi"), "pi"},
		{"never dispatched", nil, "none"},
		{"an empty name", name(""), "none"},
		{"a name this release does not know", name("a-later-runtime"), "other"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := metricRuntime(tt.runtime); got != tt.want {
				t.Errorf("metricRuntime = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestCountCommitted_RunsEachCountOnce: the counts an attempt owes run in
// order, once, and none is left for the next commit.
func TestCountCommitted_RunsEachCountOnce(t *testing.T) {
	t.Parallel()

	a := &Actor{}
	var ran []int
	for i := range 3 {
		a.owedOnCommit(func(context.Context) { ran = append(ran, i) })
	}
	a.countCommitted(context.Background())
	a.countCommitted(context.Background())
	if len(ran) != 3 || ran[0] != 0 || ran[1] != 1 || ran[2] != 2 {
		t.Fatalf("counts ran %v, want 0, 1, 2 once each", ran)
	}
}

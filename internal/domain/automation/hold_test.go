package automation

import (
	"testing"

	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

func TestHoldsLaunch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts agentruntime.ModelFacts
		want  ModelHold
		held  bool
	}{
		{name: "a model the catalogue lists", facts: agentruntime.ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true}},
		{name: "a model no catalogue lists and never added", facts: agentruntime.ModelFacts{Model: "anthropic/claude-nope"}},
		{name: "no model", facts: agentruntime.ModelFacts{}},
		{name: "added and active", facts: agentruntime.ModelFacts{Model: "anthropic/claude-next-1", Added: &agentruntime.AddedFacts{Active: true}}},
		{
			name:  "added, no probe at this pin",
			facts: agentruntime.ModelFacts{Model: "anthropic/claude-next-1", Added: &agentruntime.AddedFacts{Inactive: "runtime_changed"}},
			want:  ModelHold{Model: "anthropic/claude-next-1", Reason: "runtime_changed"},
			held:  true,
		},
		{
			name:  "added, its probe failed",
			facts: agentruntime.ModelFacts{Model: "openai/gpt-next", Added: &agentruntime.AddedFacts{Inactive: "probe_failed"}},
			want:  ModelHold{Model: "openai/gpt-next", Reason: "probe_failed"},
			held:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, held := HoldsLaunch(tc.facts)
			if held != tc.held || got != tc.want {
				t.Fatalf("HoldsLaunch = %+v, %v; want %+v, %v", got, held, tc.want, tc.held)
			}
		})
	}
}

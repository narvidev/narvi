package modelcatalog

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/modelrelay"
)

type addedRows struct {
	stored map[string]addedmodel.Stored
	err    error
}

func (r addedRows) AddedModel(_ context.Context, provider, id string) (addedmodel.Stored, bool, error) {
	s, ok := r.stored[provider+"/"+id]
	return s, ok, r.err
}

// TestResolver_RelayModel: a generated model comes with the provider's own
// limits and every price tier; an added one with its prices alone, and only
// while it is active; anything else with no price, which the relay refuses.
func TestResolver_RelayModel(t *testing.T) {
	added := func(retired bool) addedmodel.Stored {
		row := addedmodel.Row{Provider: "anthropic", ModelID: "claude-next", Prices: addedmodel.Prices{Input: 4e6, Output: 20e6}, Revision: 1, Retired: retired, DefaultEffort: "high"}
		return addedmodel.Stored{
			Row: row, DeclaredEfforts: []string{"high"}, ContextWindow: 5_000_000,
			Probes: []addedmodel.Probe{{QueuedFor: "1.10.0", RuntimeVersion: "1.10.0", State: addedmodel.ProbePassed, Kept: []string{"high"}}},
		}
	}
	rows := addedRows{stored: map[string]addedmodel.Stored{"anthropic/claude-next": added(false), "anthropic/claude-gone": added(true)}}
	resolver := NewResolver("1.10.0", 1)
	for _, tc := range []struct {
		name string
		want modelrelay.Model
	}{
		{"anthropic/claude-haiku-5-5", modelrelay.Model{
			ID: "claude-haiku-5-5", ContextWindow: 1_000_000, MaxOutputTokens: 128_000,
			Prices: addedmodel.Prices{Input: 100_000, Output: 500_000, CacheRead: 10_000, CacheWrite: 125_000},
			Tiers: []modelrelay.Tier{{InputTokensAbove: 100_000, Prices: addedmodel.Prices{
				Input: 500_000, Output: 2_500_000, CacheRead: 50_000, CacheWrite: 625_000,
			}}},
		}},
		{"anthropic/claude-next", modelrelay.Model{ID: "claude-next", Prices: addedmodel.Prices{Input: 4e6, Output: 20e6}}},
		{"anthropic/claude-gone", modelrelay.Model{ID: "claude-gone"}},
		{"anthropic/claude-never", modelrelay.Model{ID: "claude-never"}},
		{"openai/claude-haiku-5-5", modelrelay.Model{ID: "claude-haiku-5-5"}},
	} {
		got, err := resolver.RelayModel(context.Background(), rows, tc.name)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("RelayModel(%s) = %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	failure := errors.New("no database")
	if _, err := resolver.RelayModel(context.Background(), addedRows{err: failure}, "anthropic/claude-next"); !errors.Is(err, failure) {
		t.Errorf("a read that failed = %v, want %v", err, failure)
	}
}

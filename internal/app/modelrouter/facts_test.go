package modelrouter_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	appmodelrouter "github.com/narvidev/narvi/internal/app/modelrouter"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// pin is the pi version the resolver judges added models at.
const pin = "1.8.0"

// fakeAdded is a modelcatalog.AddedReader over fixed rows keyed
// "<provider>/<id>".
type fakeAdded struct {
	rows map[string]addedmodel.Stored
	err  error
}

func (f fakeAdded) AddedModel(_ context.Context, provider, modelID string) (addedmodel.Stored, bool, error) {
	if f.err != nil {
		return addedmodel.Stored{}, false, f.err
	}
	s, ok := f.rows[provider+"/"+modelID]
	return s, ok, nil
}

// added is a model added in Settings as provider/id, in band, declared low
// to high, with probes.
func added(provider, id string, probes ...addedmodel.Probe) addedmodel.Stored {
	return addedmodel.Stored{
		Row: addedmodel.Row{
			Provider: provider, ModelID: id, Revision: 1, PricesSetBy: "a1", DefaultEffort: "medium",
			Prices: addedmodel.Prices{Input: 2_500_000, Output: 10_000_000, CacheRead: 250_000, CacheWrite: 3_000_000},
		},
		DeclaredEfforts: []string{"low", "medium", "high"}, ContextWindow: 200_000,
		Probes: probes,
	}
}

func passedAt(kept ...string) addedmodel.Probe {
	return addedmodel.Probe{State: addedmodel.ProbePassed, QueuedFor: pin, RuntimeVersion: pin, Kept: kept}
}

func TestFacts(t *testing.T) {
	resolver := modelcatalog.NewResolver(pin, 3)
	rows := fakeAdded{rows: map[string]addedmodel.Stored{
		"anthropic/claude-next-1": added("anthropic", "claude-next-1", passedAt("medium", "high")),
		"anthropic/claude-wait-1": added("anthropic", "claude-wait-1"),
	}}
	priced, _ := modelcatalog.PiModelOf("anthropic", "claude-fable-5")
	for _, tc := range []struct {
		name  string
		model string
		want  modelrouter.CandidateFacts
	}{
		{name: "a priced generated model", model: "anthropic/claude-fable-5",
			want: modelrouter.CandidateFacts{Found: true, Active: true, Priced: true, Efforts: priced.Variants}},
		{name: "an unpriced generated model", model: "google/gemma-4-26b-a4b-it",
			want: modelrouter.CandidateFacts{Found: true, Active: true, Priced: false}},
		{name: "an active added model serves what its probe kept", model: "anthropic/claude-next-1",
			want: modelrouter.CandidateFacts{Found: true, Active: true, Priced: true, Efforts: []string{"medium", "high"}}},
		{name: "an added model awaiting its probe", model: "anthropic/claude-wait-1",
			want: modelrouter.CandidateFacts{Found: true, Active: false, Inactive: string(addedmodel.ReasonProbePending), Priced: true}},
		{name: "a model found nowhere", model: "anthropic/no-such-model",
			want: modelrouter.CandidateFacts{}},
		{name: "a provider pi does not run", model: "mistral/large",
			want: modelrouter.CandidateFacts{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := appmodelrouter.Facts(context.Background(), resolver, rows, []string{tc.model})
			if err != nil {
				t.Fatalf("Facts: %v", err)
			}
			f, ok := got[tc.model]
			if !ok {
				t.Fatalf("Facts holds no entry for %s", tc.model)
			}
			if f.Found != tc.want.Found || f.Active != tc.want.Active || f.Inactive != tc.want.Inactive || f.Priced != tc.want.Priced || f.Refusal != tc.want.Refusal {
				t.Fatalf("Facts(%s) = %+v, want %+v", tc.model, f, tc.want)
			}
			if tc.want.Efforts != nil && !slices.Equal(f.Efforts, tc.want.Efforts) {
				t.Fatalf("Facts(%s).Efforts = %v, want %v", tc.model, f.Efforts, tc.want.Efforts)
			}
			if tc.name == "an unpriced generated model" && len(f.Efforts) == 0 {
				t.Fatalf("an unpriced generated model serves no effort: %+v", f)
			}
		})
	}
}

func TestFacts_ReadErrorIsReturned(t *testing.T) {
	boom := errors.New("boom")
	_, err := appmodelrouter.Facts(context.Background(), modelcatalog.NewResolver(pin, 3), fakeAdded{err: boom}, []string{"anthropic/claude-next-1"})
	if !errors.Is(err, boom) {
		t.Fatalf("Facts = %v, want the read's error", err)
	}
}

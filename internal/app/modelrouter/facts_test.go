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
	"github.com/narvidev/narvi/internal/domain/providercredential"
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

func TestCandidates(t *testing.T) {
	resolver := modelcatalog.NewResolver(pin, 3)
	rows := fakeAdded{rows: map[string]addedmodel.Stored{
		"anthropic/claude-next-1": added("anthropic", "claude-next-1", passedAt("medium", "high")),
		"anthropic/claude-wait-1": added("anthropic", "claude-wait-1"),
	}}
	apiKeys := appmodelrouter.CredentialFacts{Kinds: map[providercredential.Provider]providercredential.Kind{
		providercredential.ProviderAnthropic: providercredential.KindAPIKey,
		providercredential.ProviderOpenAI:    providercredential.KindAPIKey,
	}}
	oauthOpenAI := appmodelrouter.CredentialFacts{Kinds: map[providercredential.Provider]providercredential.Kind{
		providercredential.ProviderOpenAI: providercredential.KindOAuth,
	}}
	anthropicOnly := appmodelrouter.CredentialFacts{Kinds: map[providercredential.Provider]providercredential.Kind{
		providercredential.ProviderAnthropic: providercredential.KindAPIKey,
	}}
	personalAnthropic := appmodelrouter.CredentialFacts{
		Kinds:    apiKeys.Kinds,
		Personal: map[providercredential.Provider]bool{providercredential.ProviderAnthropic: true},
	}
	for _, tc := range []struct {
		name          string
		model         string
		creds         appmodelrouter.CredentialFacts
		wantEligible  bool
		wantDefault   string
		wantEffortsOK bool
	}{
		{name: "a priced generated model", model: "anthropic/claude-fable-5", creds: apiKeys, wantEligible: true, wantDefault: "medium", wantEffortsOK: true},
		{name: "an unpriced generated model", model: "google/gemma-4-26b-a4b-it", creds: apiKeys, wantDefault: "high", wantEffortsOK: true},
		{name: "an active added model", model: "anthropic/claude-next-1", creds: apiKeys, wantEligible: true, wantDefault: "medium", wantEffortsOK: true},
		{name: "an added model awaiting its probe", model: "anthropic/claude-wait-1", creds: apiKeys, wantDefault: "medium"},
		{name: "a model found nowhere", model: "anthropic/no-such-model", creds: apiKeys},
		{name: "a credential of a kind pi does not take", model: "openai/chat-latest", creds: oauthOpenAI, wantDefault: "medium", wantEffortsOK: true},
		{name: "the same model on an API key", model: "openai/chat-latest", creds: apiKeys, wantEligible: true, wantDefault: "medium", wantEffortsOK: true},
		{name: "a person's own credential", model: "anthropic/claude-fable-5", creds: personalAnthropic, wantDefault: "medium", wantEffortsOK: true},
		{name: "no credential resolved for the model's provider", model: "openai/chat-latest", creds: anthropicOnly, wantDefault: "medium", wantEffortsOK: true},
		{name: "no credential at all", model: "anthropic/claude-fable-5", creds: appmodelrouter.CredentialFacts{}, wantDefault: "medium", wantEffortsOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := appmodelrouter.Candidates(context.Background(), resolver, rows, tc.creds, []string{tc.model})
			if err != nil {
				t.Fatalf("Candidates: %v", err)
			}
			c, ok := got[tc.model]
			if !ok || c.Eligible != tc.wantEligible || c.DefaultEffort != tc.wantDefault || (len(c.Efforts) > 0) != tc.wantEffortsOK {
				t.Fatalf("Candidates(%s) = %+v (present %v), want eligible %v, default %q, efforts %v", tc.model, c, ok, tc.wantEligible, tc.wantDefault, tc.wantEffortsOK)
			}
		})
	}
	if _, err := appmodelrouter.Candidates(context.Background(), resolver, fakeAdded{err: errors.New("boom")}, apiKeys, []string{"anthropic/claude-next-1"}); err == nil {
		t.Fatal("Candidates with a failing read = nil error, want the read's error")
	}
}

func TestReplayCandidates(t *testing.T) {
	resolver := modelcatalog.NewResolver(pin, 3)
	rows := fakeAdded{rows: map[string]addedmodel.Stored{
		"anthropic/claude-next-1": added("anthropic", "claude-next-1", passedAt("medium", "high")),
		"anthropic/claude-wait-1": added("anthropic", "claude-wait-1"),
	}}
	apiKeys := map[providercredential.Provider][]providercredential.Kind{
		providercredential.ProviderAnthropic: {providercredential.KindAPIKey},
		providercredential.ProviderOpenAI:    {providercredential.KindAPIKey},
	}
	oauthOpenAI := map[providercredential.Provider][]providercredential.Kind{
		providercredential.ProviderOpenAI: {providercredential.KindOAuth},
	}
	bothOpenAI := map[providercredential.Provider][]providercredential.Kind{
		providercredential.ProviderOpenAI: {providercredential.KindAPIKey, providercredential.KindOAuth},
	}
	for _, tc := range []struct {
		name          string
		model         string
		served        map[providercredential.Provider][]providercredential.Kind
		wantEligible  bool
		wantDefault   string
		wantEffortsOK bool
	}{
		{name: "a priced generated model", model: "anthropic/claude-fable-5", served: apiKeys, wantEligible: true, wantDefault: "medium", wantEffortsOK: true},
		{name: "no credential served for the model's provider", model: "anthropic/claude-fable-5", served: oauthOpenAI, wantDefault: "medium", wantEffortsOK: true},
		{name: "no credential served at all", model: "anthropic/claude-fable-5", wantDefault: "medium", wantEffortsOK: true},
		{name: "an unpriced generated model", model: "google/gemma-4-26b-a4b-it", served: apiKeys, wantDefault: "high", wantEffortsOK: true},
		{name: "an active added model", model: "anthropic/claude-next-1", served: apiKeys, wantEligible: true, wantDefault: "medium", wantEffortsOK: true},
		{name: "an added model awaiting its probe", model: "anthropic/claude-wait-1", served: apiKeys, wantDefault: "medium"},
		{name: "a model found nowhere", model: "anthropic/no-such-model", served: apiKeys},
		{name: "a credential of a kind pi does not take, the runtime's refusal", model: "openai/chat-latest", served: oauthOpenAI, wantDefault: "medium", wantEffortsOK: true},
		{name: "one of the provider's kinds pi takes", model: "openai/chat-latest", served: bothOpenAI, wantEligible: true, wantDefault: "medium", wantEffortsOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := appmodelrouter.ReplayCandidates(context.Background(), resolver, rows, tc.served, []string{tc.model})
			if err != nil {
				t.Fatalf("ReplayCandidates: %v", err)
			}
			c, ok := got[tc.model]
			if !ok || c.Eligible != tc.wantEligible || c.DefaultEffort != tc.wantDefault || (len(c.Efforts) > 0) != tc.wantEffortsOK {
				t.Fatalf("ReplayCandidates(%s) = %+v (present %v), want eligible %v, default %q, efforts %v", tc.model, c, ok, tc.wantEligible, tc.wantDefault, tc.wantEffortsOK)
			}
		})
	}
	if _, err := appmodelrouter.ReplayCandidates(context.Background(), resolver, fakeAdded{err: errors.New("boom")}, apiKeys, []string{"anthropic/claude-next-1"}); err == nil {
		t.Fatal("ReplayCandidates with a failing read = nil error, want the read's error")
	}
}

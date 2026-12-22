package modelcatalog

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
)

// fakeAdded is an AddedReader over a fixed set of rows, keyed
// "<provider>/<id>", that records every read.
type fakeAdded struct {
	rows  map[string]addedmodel.Stored
	err   error
	reads []string
}

func (f *fakeAdded) AddedModel(_ context.Context, provider, modelID string) (addedmodel.Stored, bool, error) {
	f.reads = append(f.reads, provider+"/"+modelID)
	if f.err != nil {
		return addedmodel.Stored{}, false, f.err
	}
	s, ok := f.rows[provider+"/"+modelID]
	return s, ok, nil
}

// storedNext is claude-next-1, in band, declared low to xhigh at medium,
// with probes.
func storedNext(probes ...addedmodel.Probe) addedmodel.Stored {
	return addedmodel.Stored{
		Row: addedmodel.Row{
			Provider: "anthropic", ModelID: "claude-next-1", Revision: 2, PricesSetBy: "a1", DefaultEffort: "medium",
			Prices: addedmodel.Prices{Input: 2_500_000, Output: 10_000_000, CacheRead: 250_000, CacheWrite: 3_000_000},
		},
		Name: "Claude Next", DeclaredEfforts: []string{"low", "medium", "high", "xhigh"}, ContextWindow: 200_000,
		Probes: probes,
	}
}

func passed(pin string, kept ...string) addedmodel.Probe {
	return addedmodel.Probe{State: addedmodel.ProbePassed, QueuedFor: pin, RuntimeVersion: pin, Kept: kept}
}

// TestResolver: the generated catalogue answers first and alone for what
// it lists, so a generated model's read touches no added row; an unlisted
// pi model is looked up among the added ones and judged at the resolver's
// pin; OpenCode's open catalogue reads nothing.
func TestResolver(t *testing.T) {
	t.Parallel()
	const pin = "1.8.0"
	listed := firstPiModel(t)
	listedProvider, listedID, _ := strings.Cut(listed, "/")
	generated, _ := PiModelOf(listedProvider, listedID)
	for _, tc := range []struct {
		name        string
		runtime     agentruntime.Name
		model       string
		rows        map[string]addedmodel.Stored
		wantListed  bool
		wantAdded   *agentruntime.AddedFacts
		wantEfforts []string
		// wantLevels are Facts.Levels: the one source of the levels the
		// effort check and the router read.
		wantLevels []string
		wantReads  []string
	}{
		{name: "a generated model reads no added row", runtime: agentruntime.Pi, model: listed, wantListed: true, wantLevels: generated.Variants,
			rows: map[string]addedmodel.Stored{listed: storedNext(passed(pin, "medium"))}},
		{name: "no model reads nothing", runtime: agentruntime.Pi, model: ""},
		{name: "OpenCode reads nothing", runtime: agentruntime.OpenCode, model: "anthropic/claude-next-1", wantListed: true,
			rows: map[string]addedmodel.Stored{"anthropic/claude-next-1": storedNext(passed(pin, "medium"))}},
		{name: "no provider reads nothing", runtime: agentruntime.Pi, model: "claude-next-1"},
		{name: "unlisted with no row", runtime: agentruntime.Pi, model: "anthropic/claude-other-9", wantReads: []string{"anthropic/claude-other-9"}},
		{name: "active at this pin", runtime: agentruntime.Pi, model: "anthropic/claude-next-1",
			rows:      map[string]addedmodel.Stored{"anthropic/claude-next-1": storedNext(passed(pin, "high", "medium", "low"))},
			wantAdded: &agentruntime.AddedFacts{Active: true}, wantEfforts: []string{"low", "medium", "high"}, wantLevels: []string{"low", "medium", "high"}, wantReads: []string{"anthropic/claude-next-1"}},
		{name: "passed at another pin only: runtime changed", runtime: agentruntime.Pi, model: "anthropic/claude-next-1",
			rows:      map[string]addedmodel.Stored{"anthropic/claude-next-1": storedNext(passed("1.7.0", "medium"))},
			wantAdded: &agentruntime.AddedFacts{Inactive: string(addedmodel.ReasonRuntimeChanged)}, wantReads: []string{"anthropic/claude-next-1"}},
		{name: "no probe: probe pending", runtime: agentruntime.Pi, model: "anthropic/claude-next-1",
			rows:      map[string]addedmodel.Stored{"anthropic/claude-next-1": storedNext()},
			wantAdded: &agentruntime.AddedFacts{Inactive: string(addedmodel.ReasonProbePending)}, wantReads: []string{"anthropic/claude-next-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rows := &fakeAdded{rows: tc.rows}
			res, err := NewResolver(pin, 3).Resolve(context.Background(), rows, tc.runtime, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if res.Facts.Model != tc.model || res.Facts.Listed != tc.wantListed {
				t.Errorf("facts %+v, want model %q listed %v", res.Facts, tc.model, tc.wantListed)
			}
			switch {
			case tc.wantAdded == nil && (res.Facts.Added != nil || res.Added != nil):
				t.Errorf("added %+v, want none read", res.Facts.Added)
			case tc.wantAdded != nil && (res.Facts.Added == nil || *res.Facts.Added != *tc.wantAdded || res.Added == nil):
				t.Errorf("added %+v, want %+v", res.Facts.Added, tc.wantAdded)
			}
			if !slices.Equal(res.Efforts, tc.wantEfforts) {
				t.Errorf("efforts %v, want %v", res.Efforts, tc.wantEfforts)
			}
			if !slices.Equal(res.Facts.Levels, tc.wantLevels) || (tc.wantLevels == nil) != (res.Facts.Levels == nil) {
				t.Errorf("levels %v, want %v", res.Facts.Levels, tc.wantLevels)
			}
			if !slices.Equal(rows.reads, tc.wantReads) {
				t.Errorf("reads %v, want %v", rows.reads, tc.wantReads)
			}
		})
	}
}

// TestResolver_Linked: on pi, Facts.Linked is the model as openai-codex
// lists it, where pi's catalogue lists its id there too: the name a
// refusal of a linked ChatGPT account's credential on openai/<id> names.
// It is "" where openai-codex does not list the id, for any other
// provider, for openai-codex's own models, and on OpenCode. The ids come
// from the catalogue.
func TestResolver_Linked(t *testing.T) {
	t.Parallel()
	both, openAIOnly := linkedIDs(t)
	other := ""
	for _, p := range PiCatalog().Providers {
		if p.ID != "openai" && p.ID != string(agentruntime.ProviderOpenAICodex) && len(p.Models) > 0 {
			other = p.ID + "/" + p.Models[0].ID
			break
		}
	}
	for _, tc := range []struct {
		name    string
		runtime agentruntime.Name
		model   string
		want    string
	}{
		{"an openai model openai-codex lists", agentruntime.Pi, "openai/" + both, "openai-codex/" + both},
		{"an openai model openai-codex does not list", agentruntime.Pi, "openai/" + openAIOnly, ""},
		{"an unlisted openai model", agentruntime.Pi, "openai/gpt-nonexistent-9", ""},
		{"an openai-codex model", agentruntime.Pi, "openai-codex/" + both, ""},
		{"another provider's model", agentruntime.Pi, other, ""},
		{"no provider", agentruntime.Pi, both, ""},
		{"OpenCode", agentruntime.OpenCode, "openai/" + both, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			facts, err := NewResolver("1.8.0", 3).Facts(context.Background(), &fakeAdded{}, tc.runtime, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if facts.Linked != tc.want {
				t.Errorf("Linked = %q, want %q", facts.Linked, tc.want)
			}
		})
	}
}

// linkedIDs are, from pi's catalogue, an id openai and openai-codex both
// list, and one openai lists alone.
func linkedIDs(t *testing.T) (both, openAIOnly string) {
	t.Helper()
	codex := map[string]bool{}
	var openAI []string
	for _, p := range PiCatalog().Providers {
		for _, m := range p.Models {
			switch p.ID {
			case string(agentruntime.ProviderOpenAICodex):
				codex[m.ID] = true
			case "openai":
				openAI = append(openAI, m.ID)
			}
		}
	}
	for _, id := range openAI {
		switch {
		case codex[id] && both == "":
			both = id
		case !codex[id] && openAIOnly == "":
			openAIOnly = id
		}
	}
	if both == "" || openAIOnly == "" {
		t.Fatalf("pi's catalogue lists no id under both openai and openai-codex (%q), or none under openai alone (%q)", both, openAIOnly)
	}
	return both, openAIOnly
}

// TestResolver_ReadErrorIsReturned: a read that fails is never taken as a
// verdict.
func TestResolver_ReadErrorIsReturned(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	_, err := NewResolver("1.8.0", 3).Facts(context.Background(), &fakeAdded{err: boom}, agentruntime.Pi, "anthropic/claude-next-1")
	if !errors.Is(err, boom) {
		t.Fatalf("err %v, want it to wrap the read's", err)
	}
}

// TestResolver_SupersededRowNeverServes: an added row whose id the
// generated catalogue lists is never read for a turn (the generated model
// answers), and Serving reads it superseded.
func TestResolver_SupersededRowNeverServes(t *testing.T) {
	t.Parallel()
	listed := firstPiModel(t)
	provider, id, _ := strings.Cut(listed, "/")
	row := storedNext(passed("1.8.0", "medium"))
	row.Row.Provider, row.Row.ModelID = provider, id
	rows := &fakeAdded{rows: map[string]addedmodel.Stored{listed: row}}
	r := NewResolver("1.8.0", 3)
	res, err := r.Resolve(context.Background(), rows, agentruntime.Pi, listed)
	if err != nil {
		t.Fatal(err)
	}
	if res.Facts.Added != nil || len(rows.reads) != 0 {
		t.Fatalf("a listed id read the added row: %+v, reads %v", res.Facts.Added, rows.reads)
	}
	if efforts, active, reason := r.Serving(row); active || reason != addedmodel.ReasonSuperseded || efforts != nil {
		t.Fatalf("Serving = %v, %v, %q; want superseded", efforts, active, reason)
	}
}

// firstPiModel is the first model of pi's generated catalogue, as a turn
// names it.
func firstPiModel(t *testing.T) string {
	t.Helper()
	for _, p := range PiCatalog().Providers {
		for _, m := range p.Models {
			return p.ID + "/" + m.ID
		}
	}
	t.Fatal("pi's generated catalogue is empty")
	return ""
}

// TestResolver_AdmittedProviderRunsOnPi: every provider of pi's generated
// catalogue is one pi's declaration runs, so nothing it lists is refused
// for its provider; an admitted provider's model reads as listed, with its
// levels, and pi runs it on an API key, or with none resolved, and refuses
// it on an OAuth credential, naming the provider the model names before
// its first "/". The models come from the catalogue.
func TestResolver_AdmittedProviderRunsOnPi(t *testing.T) {
	t.Parallel()
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	var listed []providercredential.Provider
	seen := 0
	for _, p := range PiCatalog().Providers {
		listed = append(listed, providercredential.Provider(p.ID))
		if _, admitted := admittedProviders[p.ID]; !admitted {
			continue
		}
		seen++
		model := p.ID + "/" + p.Models[0].ID
		t.Run(p.ID, func(t *testing.T) {
			t.Parallel()
			facts, err := NewResolver("1.8.0", 3).Facts(context.Background(), &fakeAdded{}, agentruntime.Pi, model)
			if err != nil {
				t.Fatal(err)
			}
			if !facts.Listed || !slices.Equal(facts.Levels, p.Models[0].Variants) {
				t.Fatalf("facts %+v, want %s listed with its levels %v", facts, model, p.Models[0].Variants)
			}
			for _, kind := range []providercredential.Kind{"", providercredential.KindAPIKey} {
				f := facts
				f.ResolvedKind = kind
				if got, refused := agentruntime.CheckModel(pi, f); refused {
					t.Errorf("CheckModel(pi, %s, kind %q) = %+v, want it run", model, kind, got)
				}
			}
			facts.ResolvedKind = providercredential.KindOAuth
			if got, refused := agentruntime.CheckModel(pi, facts); !refused || got.Reason != agentruntime.RefusalCredentialKind || string(got.Provider) != p.ID {
				t.Errorf("CheckModel(pi, %s, oauth) = %+v, %v; want the credential's kind refused, naming %s", model, got, refused, p.ID)
			}
		})
	}
	if seen != len(admittedProviders) {
		t.Errorf("the catalogue holds %d admitted providers, want %d", seen, len(admittedProviders))
	}
	slices.Sort(listed)
	if declared := slices.Sorted(maps.Keys(pi.Providers)); !slices.Equal(listed, declared) {
		t.Errorf("pi's catalogue holds the providers\n  %v\nand pi declares\n  %v", listed, declared)
	}
}

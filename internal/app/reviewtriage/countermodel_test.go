package reviewtriage_test

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/reviewtriage"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/review"
)

// apiKeys resolves an API key for each of providers.
func apiKeys(providers ...providercredential.Provider) map[providercredential.Provider]providercredential.Kind {
	out := make(map[providercredential.Provider]providercredential.Kind, len(providers))
	for _, p := range providers {
		out[p] = providercredential.KindAPIKey
	}
	return out
}

// candidatesOn is what the session actor builds for a session on name,
// resolving resolved.
func candidatesOn(t *testing.T, name agentruntime.Name, resolved map[providercredential.Provider]providercredential.Kind) reviewtriage.CounterCandidates {
	t.Helper()
	have, ok := agentruntime.Declared(name)
	if !ok {
		t.Fatalf("runtime %q is not declared", name)
	}
	return reviewtriage.NewCounterCandidates(reviewtriage.RuntimeCatalogue(name), have, resolved)
}

// allOnOpenCode is every test's default input on OpenCode unless it is
// about the filter: every catalogue provider, each with an API key.
func allOnOpenCode(t *testing.T) reviewtriage.CounterCandidates {
	return candidatesOn(t, agentruntime.OpenCode, apiKeys(providercredential.AllProviders...))
}

func TestResolveCounterReviewerModel(t *testing.T) {
	tests := []struct {
		name            string
		authoringModel  string
		wantPin         review.CounterReviewPin
		wantNotProvider string
	}{
		{"empty authoring model (human-authored PR, the common case) records nothing", "", "", ""},
		{"malformed authoring model (no slash) records nothing", "bogus-no-slash", "", ""},
		{"anthropic authoring model opposes to a non-anthropic provider", "anthropic/claude-opus-4-5", review.CounterReviewPinOpposed, "anthropic"},
		{"openai authoring model opposes to a non-openai provider", "openai/gpt-5.4", review.CounterReviewPinOpposed, "openai"},
		{"google authoring model opposes to a non-google provider", "google/gemini-2.5-flash", review.CounterReviewPinOpposed, "google"},
		{"unrecognized provider in authoring model still opposes (no provider to skip)", "unknown-provider/some-model", review.CounterReviewPinOpposed, ""},
		{"mixed-case authoring provider still excludes its own family (B10)", "Anthropic/claude-opus-4-5", review.CounterReviewPinOpposed, "anthropic"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, pin := reviewtriage.ResolveCounterReviewerModel(tt.authoringModel, allOnOpenCode(t))
			if pin != tt.wantPin {
				t.Fatalf("ResolveCounterReviewerModel(%q) pin = %q, want %q", tt.authoringModel, pin, tt.wantPin)
			}
			if tt.wantPin == "" {
				if got != "" {
					t.Errorf("ResolveCounterReviewerModel(%q) = %q, want no override", tt.authoringModel, got)
				}
				return
			}
			provider, model, ok := strings.Cut(got, "/")
			if !ok || provider == "" || model == "" {
				t.Fatalf("ResolveCounterReviewerModel(%q) = %q, want a \"provider/model\" shaped string", tt.authoringModel, got)
			}
			if tt.wantNotProvider != "" && provider == tt.wantNotProvider {
				t.Errorf("ResolveCounterReviewerModel(%q) = %q, provider must NEVER match the authoring family %q", tt.authoringModel, got, tt.wantNotProvider)
			}
		})
	}
}

// TestResolveCounterReviewerModel_MakerOfAServedModel: a model another
// provider serves under its maker's name is of that maker's family, so the
// maker's own models never count as opposed to it, and with no other key
// the review says it ran in the same family.
func TestResolveCounterReviewerModel_MakerOfAServedModel(t *testing.T) {
	for _, tc := range []struct {
		authoring string
		maker     providercredential.Provider // "" when the id names none of the three
	}{
		{"openrouter/anthropic/claude-fable-5", providercredential.ProviderAnthropic},
		{"openrouter/~anthropic/claude-sonnet-latest", providercredential.ProviderAnthropic},
		{"vercel-ai-gateway/openai/gpt-4.1", providercredential.ProviderOpenAI},
		{"huggingface/Google/gemma-3-12b-it", providercredential.ProviderGoogle},
		{"openai-codex/gpt-5.4", providercredential.ProviderOpenAI},
		{"openrouter/some-maker/openai", ""},
		{"cerebras/gpt-oss-120b", ""},
		{"mistral/large-1", ""},
	} {
		for _, provider := range []providercredential.Provider{providercredential.ProviderAnthropic, providercredential.ProviderOpenAI, providercredential.ProviderGoogle} {
			got, pin := reviewtriage.ResolveCounterReviewerModel(tc.authoring, candidatesOn(t, agentruntime.Pi, apiKeys(provider)))
			if provider == tc.maker {
				if got != "" || pin != review.CounterReviewPinSameFamily {
					t.Errorf("%s, a key for %s alone: (%q, %q), want no pin, same family", tc.authoring, provider, got, pin)
				}
				continue
			}
			if !strings.HasPrefix(got, string(provider)+"/") || pin != review.CounterReviewPinOpposed {
				t.Errorf("%s, a key for %s alone: (%q, %q), want one of its models, opposed", tc.authoring, provider, got, pin)
			}
		}
	}
}

// TestResolveCounterReviewerModel_OpenedProviderNeverPinned: a provider
// opened to pi since the three mostly serves several makers' models, so
// its own are never pinned as opposed, even with its key alone.
func TestResolveCounterReviewerModel_OpenedProviderNeverPinned(t *testing.T) {
	for _, provider := range providercredential.AllProviders {
		switch provider {
		case providercredential.ProviderAnthropic, providercredential.ProviderOpenAI, providercredential.ProviderGoogle:
			continue
		}
		candidates := candidatesOn(t, agentruntime.Pi, apiKeys(provider))
		if len(candidates[provider]) == 0 {
			t.Errorf("%s: no candidate on pi, so this proves nothing", provider)
		}
		got, pin := reviewtriage.ResolveCounterReviewerModel("anthropic/claude-opus-4-5", candidates)
		if got != "" || pin != review.CounterReviewPinSameFamily {
			t.Errorf("a key for %s alone: (%q, %q), want no pin, same family", provider, got, pin)
		}
	}
}

// TestResolveCounterReviewerModel_CredentialGating is B2's own regression
// test: "prefer no pin over guessing when the opposing provider is not
// known-credentialed". A provider the session resolves no credential for
// is no candidate, and an authoring model with nothing of another family
// left is same_family, never a guess.
func TestResolveCounterReviewerModel_CredentialGating(t *testing.T) {
	tests := []struct {
		name     string
		resolved map[providercredential.Provider]providercredential.Kind
		want     string
		wantPin  review.CounterReviewPin
	}{
		{
			name:     "opposing provider not credentialed falls through to the next credentialed preference provider",
			resolved: apiKeys(providercredential.ProviderGoogle), // openai (preference order's first non-anthropic entry) deliberately absent
			want:     "google/gemini-3-pro-preview",
			wantPin:  review.CounterReviewPinOpposed,
		},
		{
			name:     "no preference provider credentialed at all pins nothing, same family",
			resolved: apiKeys(),
			wantPin:  review.CounterReviewPinSameFamily,
		},
		{
			name:     "nil resolution degrades identically to an empty one",
			resolved: nil,
			wantPin:  review.CounterReviewPinSameFamily,
		},
		{
			name:     "a credential for the EXCLUDED authoring family alone pins nothing, same family",
			resolved: apiKeys(providercredential.ProviderAnthropic),
			wantPin:  review.CounterReviewPinSameFamily,
		},
		{
			name:     "every preference provider credentialed resolves the normal, highest-priority pick",
			resolved: apiKeys(providercredential.AllProviders...),
			want:     "openai/gpt-5.6-fast",
			wantPin:  review.CounterReviewPinOpposed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, pin := reviewtriage.ResolveCounterReviewerModel("anthropic/claude-opus-4-5", candidatesOn(t, agentruntime.OpenCode, tt.resolved))
			if got != tt.want || pin != tt.wantPin {
				t.Errorf("ResolveCounterReviewerModel(anthropic, %v) = (%q, %q), want (%q, %q)", tt.resolved, got, pin, tt.want, tt.wantPin)
			}
		})
	}
}

// TestResolveCounterReviewerModel_RuntimeFilter is exit E5 (technical plan
// §45.2, docs/DECISIONS.md decision 19): the counter-reviewer is pinned
// only to a model its session's runtime runs, with the credential the
// session resolves, from the runtime's own catalogue, and the outcome says
// when no other family was runnable.
func TestResolveCounterReviewerModel_RuntimeFilter(t *testing.T) {
	// singleProvider is a runtime that runs anthropic alone, with an API
	// key: the shape a test Offer gives a runtime lacking a provider.
	singleProvider := agentruntime.Capabilities{Providers: map[providercredential.Provider][]providercredential.Kind{
		providercredential.ProviderAnthropic: {providercredential.KindAPIKey},
	}}
	pi, _ := agentruntime.Declared(agentruntime.Pi)
	openCode, _ := agentruntime.Declared(agentruntime.OpenCode)
	everyKey := apiKeys(providercredential.AllProviders...)
	oauthOpenAI := apiKeys(providercredential.ProviderAnthropic, providercredential.ProviderGoogle)
	oauthOpenAI[providercredential.ProviderOpenAI] = providercredential.KindOAuth

	tests := []struct {
		name      string
		authoring string
		catalogue map[providercredential.Provider][]reviewtriage.Candidate
		have      agentruntime.Capabilities
		resolved  map[providercredential.Provider]providercredential.Kind
		want      string
		wantPin   review.CounterReviewPin
	}{
		{
			name:      "single_provider/same_family",
			authoring: "anthropic/claude-opus-4-5",
			catalogue: reviewtriage.RuntimeCatalogue(agentruntime.OpenCode),
			have:      singleProvider,
			resolved:  everyKey,
			wantPin:   review.CounterReviewPinSameFamily,
		},
		{
			name:      "single_provider/other_provider_authoring",
			authoring: "openai/gpt-5.4",
			catalogue: reviewtriage.RuntimeCatalogue(agentruntime.OpenCode),
			have:      singleProvider,
			resolved:  everyKey,
			want:      "anthropic/claude-fable-5",
			wantPin:   review.CounterReviewPinOpposed,
		},
		{
			// pi takes API keys only: the session resolves an OAuth
			// credential for openai, so openai is no candidate, and the
			// next provider in preference order is pinned.
			name:      "oauth_on_key_only",
			authoring: "anthropic/claude-opus-4-5",
			catalogue: reviewtriage.RuntimeCatalogue(agentruntime.Pi),
			have:      pi,
			resolved:  oauthOpenAI,
			want:      "google/gemini-4-argon",
			wantPin:   review.CounterReviewPinOpposed,
		},
		{
			name:      "oauth_on_key_only/nothing_else",
			authoring: "anthropic/claude-opus-4-5",
			catalogue: reviewtriage.RuntimeCatalogue(agentruntime.Pi),
			have:      pi,
			resolved:  map[providercredential.Provider]providercredential.Kind{providercredential.ProviderOpenAI: providercredential.KindOAuth},
			wantPin:   review.CounterReviewPinSameFamily,
		},
		{
			// OpenCode's table accepts OAuth for openai alone: an OAuth
			// winner for google, which the schema allows, is no
			// candidate, where the resolver before the runtime was read
			// pinned it.
			name:      "opencode/oauth_google",
			authoring: "openai/gpt-5.4",
			catalogue: reviewtriage.RuntimeCatalogue(agentruntime.OpenCode),
			have:      openCode,
			resolved:  map[providercredential.Provider]providercredential.Kind{providercredential.ProviderGoogle: providercredential.KindOAuth},
			wantPin:   review.CounterReviewPinSameFamily,
		},
		{
			name:      "opencode/oauth_anthropic",
			authoring: "openai/gpt-5.4",
			catalogue: reviewtriage.RuntimeCatalogue(agentruntime.OpenCode),
			have:      openCode,
			resolved:  map[providercredential.Provider]providercredential.Kind{providercredential.ProviderAnthropic: providercredential.KindOAuth},
			wantPin:   review.CounterReviewPinSameFamily,
		},
		{
			// pi's own catalogue, which prices some models as null, is
			// what is ranked: its openai list, not OpenCode's.
			name:      "pi_catalogue",
			authoring: "anthropic/claude-opus-4-5",
			catalogue: reviewtriage.RuntimeCatalogue(agentruntime.Pi),
			have:      pi,
			resolved:  everyKey,
			want:      "openai/gpt-5.4-pro",
			wantPin:   review.CounterReviewPinOpposed,
		},
		{
			name:      "null_price/ranks_below_a_price",
			authoring: "anthropic/claude-opus-4-5",
			catalogue: map[providercredential.Provider][]reviewtriage.Candidate{
				providercredential.ProviderOpenAI: {
					{ID: "a-unpriced", Reasoning: true, ContextWindow: 400000},
					{ID: "b-priced", Reasoning: true, ContextWindow: 400000, OutputPrice: price(0.4)},
				},
			},
			have:     pi,
			resolved: everyKey,
			want:     "openai/b-priced",
			wantPin:  review.CounterReviewPinOpposed,
		},
		{
			name:      "null_price/alone_still_pinned",
			authoring: "anthropic/claude-opus-4-5",
			catalogue: map[providercredential.Provider][]reviewtriage.Candidate{
				providercredential.ProviderGoogle: {
					{ID: "b-unpriced", ContextWindow: 128000},
					{ID: "a-unpriced", ContextWindow: 128000},
				},
			},
			have:     pi,
			resolved: everyKey,
			want:     "google/a-unpriced",
			wantPin:  review.CounterReviewPinOpposed,
		},
		{
			name:      "unknown_authoring_model",
			authoring: "",
			catalogue: reviewtriage.RuntimeCatalogue(agentruntime.Pi),
			have:      pi,
			resolved:  everyKey,
		},
		{
			name:      "unknown_runtime_runs_nothing",
			authoring: "anthropic/claude-opus-4-5",
			catalogue: reviewtriage.RuntimeCatalogue("unknown"),
			have:      agentruntime.Capabilities{},
			resolved:  everyKey,
			wantPin:   review.CounterReviewPinSameFamily,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, pin := reviewtriage.ResolveCounterReviewerModel(tt.authoring, reviewtriage.NewCounterCandidates(tt.catalogue, tt.have, tt.resolved))
			if got != tt.want || pin != tt.wantPin {
				t.Fatalf("ResolveCounterReviewerModel(%q) = (%q, %q), want (%q, %q)", tt.authoring, got, pin, tt.want, tt.wantPin)
			}
			if got == "" {
				return
			}
			provider, id, _ := strings.Cut(got, "/")
			if !tt.have.Accepts(providercredential.Provider(provider), tt.resolved[providercredential.Provider(provider)]) {
				t.Errorf("pinned %q, whose provider the runtime does not run with the session's %q credential", got, tt.resolved[providercredential.Provider(provider)])
			}
			listed := false
			for _, c := range tt.catalogue[providercredential.Provider(provider)] {
				listed = listed || c.ID == id
			}
			if !listed {
				t.Errorf("pinned %q, which the runtime's catalogue does not list", got)
			}
		})
	}
}

func price(p float64) *float64 { return &p }

// legacyOpenCodePin is ResolveCounterReviewerModel as it stood before the
// runtime was read, verbatim but for its names: OpenCode's catalogue, the
// providers the session resolves any credential for, the same preference
// and ranking. TestResolveCounterReviewerModel_OpenCodeUnchanged pins the
// new resolver to it.
func legacyOpenCodePin(authoringModel string, credentialedProviders map[string]bool) string {
	authoringProvider, _, ok := strings.Cut(authoringModel, "/")
	authoringProvider = strings.ToLower(strings.TrimSpace(authoringProvider))
	if !ok || authoringProvider == "" {
		return ""
	}
	byProvider := map[string][]modelcatalog.Model{}
	for _, p := range modelcatalog.Catalog() {
		byProvider[p.ID] = p.Models
	}
	for _, providerID := range []string{"anthropic", "openai", "google"} {
		if providerID == authoringProvider || !credentialedProviders[providerID] {
			continue
		}
		models := byProvider[providerID]
		if len(models) == 0 {
			continue
		}
		pool := models
		var reasoning []modelcatalog.Model
		for _, m := range models {
			if m.Reasoning {
				reasoning = append(reasoning, m)
			}
		}
		if len(reasoning) > 0 {
			pool = reasoning
		}
		sort.Slice(pool, func(i, j int) bool {
			a, b := pool[i], pool[j]
			if a.ContextWindow != b.ContextWindow {
				return a.ContextWindow > b.ContextWindow
			}
			if a.Cost.Output != b.Cost.Output {
				return a.Cost.Output > b.Cost.Output
			}
			return a.ID < b.ID
		})
		return providerID + "/" + pool[0].ID
	}
	return ""
}

// TestResolveCounterReviewerModel_OpenCodeUnchanged proves OpenCode's
// counter-reviewer pin did not change where it was reachable: for every
// authoring model shape and every set of providers the session resolves a
// credential for, of every kind OpenCode's table accepts for them (an API
// key, and OAuth for openai alone, the ChatGPT link), the new resolver
// over OpenCode's declaration and catalogue pins what the resolver before
// it pinned, and says opposed exactly when it pins, same_family exactly
// when a known authoring model got none. The parity holds over those
// kinds only: an OAuth winner for anthropic or google, which the table
// refuses, is no candidate any more
// (TestResolveCounterReviewerModel_RuntimeFilter's opencode/oauth cases).
// The sets are those of the three providers the resolver before it knew,
// each with none of the providers opened since and with all of them, which
// must change nothing.
func TestResolveCounterReviewerModel_OpenCodeUnchanged(t *testing.T) {
	authoring := []string{"", "bogus-no-slash", "/no-provider", "anthropic/claude-opus-4-5", "openai/gpt-5.4", "google/gemini-2.5-flash", "Anthropic/claude-opus-4-5", " openai /gpt-5.4", "unknown-provider/some-model"}
	known := []providercredential.Provider{providercredential.ProviderAnthropic, providercredential.ProviderOpenAI, providercredential.ProviderGoogle}
	checked := 0
	for mask := range 1 << (len(known) + 1) { // the last bit: the opened providers
		for _, openAIKind := range providercredential.AllKinds {
			resolved := map[providercredential.Provider]providercredential.Kind{}
			legacy := map[string]bool{}
			for _, p := range providercredential.AllProviders {
				bit := slices.Index(known, p)
				if bit < 0 {
					bit = len(known)
				}
				if mask&(1<<bit) == 0 {
					continue
				}
				resolved[p] = providercredential.KindAPIKey
				if p == providercredential.ProviderOpenAI {
					resolved[p] = openAIKind
				}
				legacy[string(p)] = true
			}
			for _, a := range authoring {
				t.Run(fmt.Sprintf("%s/%v", a, resolved), func(t *testing.T) {
					want := legacyOpenCodePin(a, legacy)
					got, pin := reviewtriage.ResolveCounterReviewerModel(a, candidatesOn(t, agentruntime.OpenCode, resolved))
					if got != want {
						t.Fatalf("pinned %q, the resolver before it pinned %q", got, want)
					}
					wantPin := review.CounterReviewPin("")
					switch {
					case want != "":
						wantPin = review.CounterReviewPinOpposed
					case legacyOpenCodePin(a, map[string]bool{"anthropic": true, "openai": true, "google": true}) != "":
						wantPin = review.CounterReviewPinSameFamily
					}
					if pin != wantPin {
						t.Fatalf("pin outcome %q, want %q", pin, wantPin)
					}
				})
				checked++
			}
		}
	}
	if checked != len(authoring)*(1<<(len(known)+1))*len(providercredential.AllKinds) {
		t.Fatalf("checked %d cases", checked)
	}
}

// TestResolveCounterReviewerModel_RanksByContextWindowThenCost_NotAlphabetical
// is B3's own regression test: pins a LITERAL, hand-computed model ID from
// the embedded catalog snapshot (internal/app/modelcatalog/opencode_snapshot.json),
// so this genuinely exercises rankCounterReviewerCandidates' own
// ContextWindow-desc/output-price-desc/ID-asc ranking, rather than merely
// asserting "some non-blank string came back". "openai/gpt-5.4" as the
// authoring model excludes the openai family, leaving anthropic first in
// counterReviewerProviderPreference: among anthropic's own Reasoning-
// capable models, "claude-fable-5" has the LARGEST ContextWindow (tied
// with several claude-opus-4-*/claude-sonnet-* entries at 1,000,000) and,
// among THOSE, the highest output price (tied with claude-opus-4-8-fast/
// claude-opus-5-fast at 50), winning the final ID-ascending tie-break --
// coincidentally the SAME model a pure-alphabetical ranking would also
// have picked, so a second case below pins a provider where the two
// rankings genuinely diverge.
func TestResolveCounterReviewerModel_RanksByContextWindowThenCost_NotAlphabetical(t *testing.T) {
	got, _ := reviewtriage.ResolveCounterReviewerModel("openai/gpt-5.4", allOnOpenCode(t))
	want := "anthropic/claude-fable-5"
	if got != want {
		t.Errorf("ResolveCounterReviewerModel(%q) = %q, want %q", "openai/gpt-5.4", got, want)
	}
}

// TestResolveCounterReviewerModel_RanksByContextWindowThenCost_DivergesFromAlphabetical
// pins the ONE case in this catalog snapshot where the ContextWindow/price
// ranking and a pure-alphabetical ranking genuinely disagree: excluding
// anthropic leaves openai first in preference order, and alphabetically
// "gpt-5.3-codex-spark" would have won (its own name simply sorts first)
// despite a narrow 128,000-token ContextWindow -- nowhere near openai's
// own catalog maximum of 1,050,000. Under the ranking, the
// largest-ContextWindow tier (1,050,000, many entries) is resolved by its
// own highest output price (60, tied between "gpt-5.6-fast" and
// "gpt-5.6-sol-fast"), and "gpt-5.6-fast" wins the final ID-ascending
// tie-break.
func TestResolveCounterReviewerModel_RanksByContextWindowThenCost_DivergesFromAlphabetical(t *testing.T) {
	got, _ := reviewtriage.ResolveCounterReviewerModel("anthropic/claude-opus-4-5", allOnOpenCode(t))
	want := "openai/gpt-5.6-fast"
	if got != want {
		t.Errorf("ResolveCounterReviewerModel(%q) = %q, want %q (alphabetical would have wrongly picked openai/gpt-5.3-codex-spark, a 128k-context variant, over this catalog's own 1.05M-context/highest-cost tier)", "anthropic/claude-opus-4-5", got, want)
	}
}

// TestResolveCounterReviewerModel_Deterministic pins that repeated calls
// with the same input always return the identical result -- this
// function must never depend on map/slice iteration order (pickReasoningOrFirst's
// own doc comment).
func TestResolveCounterReviewerModel_Deterministic(t *testing.T) {
	candidates := allOnOpenCode(t)
	first, _ := reviewtriage.ResolveCounterReviewerModel("anthropic/claude-opus-4-5", candidates)
	for i := 0; i < 20; i++ {
		if got, _ := reviewtriage.ResolveCounterReviewerModel("anthropic/claude-opus-4-5", candidates); got != first {
			t.Fatalf("ResolveCounterReviewerModel is non-deterministic: call %d = %q, first call = %q", i, got, first)
		}
	}
}

// TestNewCounterCandidates_KeepsTheCataloguesModels pins that the filter
// drops whole providers, never models: a kept provider keeps every model
// its runtime's catalogue lists, and the caller's catalogue is not shared.
func TestNewCounterCandidates_KeepsTheCataloguesModels(t *testing.T) {
	for _, name := range []agentruntime.Name{agentruntime.OpenCode, agentruntime.Pi} {
		t.Run(string(name), func(t *testing.T) {
			catalogue := reviewtriage.RuntimeCatalogue(name)
			have, _ := agentruntime.Declared(name)
			got := reviewtriage.NewCounterCandidates(catalogue, have, apiKeys(providercredential.ProviderGoogle))
			if len(got) != 1 || len(got[providercredential.ProviderGoogle]) != len(catalogue[providercredential.ProviderGoogle]) || len(got[providercredential.ProviderGoogle]) == 0 {
				t.Fatalf("kept %d providers, google with %d of %d models; want google alone, every model", len(got), len(got[providercredential.ProviderGoogle]), len(catalogue[providercredential.ProviderGoogle]))
			}
			got[providercredential.ProviderGoogle][0].ID = "changed"
			if catalogue[providercredential.ProviderGoogle][0].ID == "changed" {
				t.Fatal("the candidates share the catalogue's slice")
			}
		})
	}
}

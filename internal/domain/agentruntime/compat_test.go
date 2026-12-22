package agentruntime

import (
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/providercredential"
)

// anthropicOnly is a runtime that runs one provider of the table, on an
// API key, with a closed catalogue and closed providers: a declaration no
// shipped runtime has, so the undeclared-provider arm is reached.
func anthropicOnly() Capabilities {
	return Capabilities{
		Providers:       map[providercredential.Provider][]providercredential.Kind{providercredential.ProviderAnthropic: {providercredential.KindAPIKey}},
		ClosedCatalogue: true,
	}
}

func TestCheckModel(t *testing.T) {
	t.Parallel()
	pi, _ := Declared(Pi)
	openCode, _ := Declared(OpenCode)
	// closed has neither open providers nor a closed catalogue.
	closed := Capabilities{Providers: apiKeyOnly()}
	oauth, apiKey := providercredential.KindOAuth, providercredential.KindAPIKey
	str := func(s string) *string { return &s }
	// linkedTakesAnotherKind runs openai-codex on openai's credential of a
	// kind no session resolves: a refusal of an OAuth openai credential
	// names no openai-codex model on it.
	linkedTakesAnotherKind := Capabilities{
		Providers: map[providercredential.Provider][]providercredential.Kind{
			providercredential.ProviderOpenAI: {apiKey},
			ProviderOpenAICodex:               {"token"},
		},
		CredentialOf:    map[providercredential.Provider]providercredential.Provider{ProviderOpenAICodex: providercredential.ProviderOpenAI},
		ClosedCatalogue: true,
	}
	// haikuLevels stands for a model's levels as the resolver reads them:
	// this package reads no catalogue.
	haikuLevels := []string{"off", "minimal", "low", "medium", "high"}
	tests := []struct {
		name   string
		have   Capabilities
		facts  ModelFacts
		want   ModelRefusalReason // "" passes
		wantPr providercredential.Provider
		// wantInactive is a RefusalModelInactive's Inactive.
		wantInactive string
		// wantEffort is a RefusalEffortNotServed's effort.
		wantEffort string
		// wantInstead is a RefusalCredentialKind's Instead.
		wantInstead string
	}{
		{name: "empty model on pi", have: pi, facts: ModelFacts{}},
		{name: "empty model on opencode", have: openCode, facts: ModelFacts{}},
		{name: "no provider on an open runtime", have: openCode, facts: ModelFacts{Model: "big-pickle", Listed: true}},
		{name: "no provider on a closed catalogue", have: pi, facts: ModelFacts{Model: "big-pickle"}, want: RefusalNotInCatalogue},
		{name: "no provider on closed providers", have: closed, facts: ModelFacts{Model: "big-pickle", Listed: true}, want: RefusalProviderNotRun},
		// A provider opened on 2026-12-18 (docs/DECISIONS.md) runs as the
		// three do: on an API key alone, its catalogue closed on pi. The
		// ids are made up; one names a maker, and only what precedes the
		// first "/" is the provider.
		{name: "an opened provider on a key", have: pi, facts: ModelFacts{Model: "groq/large-1", Listed: true, ResolvedKind: apiKey}},
		{name: "an opened provider, no credential", have: pi, facts: ModelFacts{Model: "groq/large-1", Listed: true}},
		{name: "an opened provider on oauth", have: pi, facts: ModelFacts{Model: "groq/large-1", Listed: true, ResolvedKind: oauth}, want: RefusalCredentialKind, wantPr: providercredential.ProviderGroq},
		{name: "an opened provider unlisted on pi", have: pi, facts: ModelFacts{Model: "groq/large-1", ResolvedKind: apiKey}, want: RefusalNotInCatalogue, wantPr: providercredential.ProviderGroq},
		{name: "an opened provider's model of another maker", have: pi, facts: ModelFacts{Model: "openrouter/openai/large-1", Listed: true, ResolvedKind: oauth}, want: RefusalCredentialKind, wantPr: providercredential.ProviderOpenRouter},
		{name: "an opened provider on opencode", have: openCode, facts: ModelFacts{Model: "groq/large-1", Listed: true, ResolvedKind: apiKey}},
		{name: "a provider left out, on pi", have: pi, facts: ModelFacts{Model: "zai/large-1", Listed: true, ResolvedKind: apiKey}, want: RefusalProviderNotRun, wantPr: "zai"},
		{name: "unlisted on pi", have: pi, facts: ModelFacts{Model: "anthropic/claude-nonexistent-9", ResolvedKind: apiKey}, want: RefusalNotInCatalogue, wantPr: providercredential.ProviderAnthropic},
		{name: "listed on pi", have: pi, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, ResolvedKind: apiKey}},
		{name: "outside provider open", have: openCode, facts: ModelFacts{Model: "OtherLab/large-1", Listed: true}},
		{name: "outside provider closed", have: closed, facts: ModelFacts{Model: "OtherLab/large-1", Listed: true}, want: RefusalProviderNotRun, wantPr: "otherlab"},
		{name: "outside provider unlisted on pi", have: pi, facts: ModelFacts{Model: "otherlab/large-1"}, want: RefusalNotInCatalogue, wantPr: "otherlab"},
		{name: "undeclared provider", have: anthropicOnly(), facts: ModelFacts{Model: "google/gemini-2.5-pro", Listed: true}, want: RefusalProviderNotRun, wantPr: providercredential.ProviderGoogle},
		{name: "oauth on key only", have: pi, facts: ModelFacts{Model: "openai/gpt-5.4", Listed: true, ResolvedKind: oauth}, want: RefusalCredentialKind, wantPr: providercredential.ProviderOpenAI},
		{name: "oauth on opencode's key-only provider", have: openCode, facts: ModelFacts{Model: "anthropic/claude-opus-4-5", Listed: true, ResolvedKind: oauth}, want: RefusalCredentialKind, wantPr: providercredential.ProviderAnthropic},
		{name: "oauth accepted on opencode's oauth provider", have: openCode, facts: ModelFacts{Model: "openai/gpt-5.4", Listed: true, ResolvedKind: oauth}},
		{name: "no resolved credential", have: pi, facts: ModelFacts{Model: "openai/gpt-5.4", Listed: true}},
		{name: "api key on pi", have: pi, facts: ModelFacts{Model: "openai/gpt-5.4", Listed: true, ResolvedKind: apiKey}},
		// The catalogue arm comes first: an unlisted model is named as
		// unlisted, whatever its credential.
		{name: "unlisted and oauth on pi", have: pi, facts: ModelFacts{Model: "openai/gpt-nonexistent", ResolvedKind: oauth}, want: RefusalNotInCatalogue, wantPr: providercredential.ProviderOpenAI},
		// A model added in Settings (technical plan §45.3): active, it goes
		// on to the arms after the catalogue's; inactive, it is refused
		// naming why; none is not in the catalogue.
		{name: "added and active on pi", have: pi, facts: ModelFacts{Model: "anthropic/claude-next-1", ResolvedKind: apiKey, Added: &AddedFacts{Active: true}}},
		{name: "added and inactive on pi", have: pi, facts: ModelFacts{Model: "anthropic/claude-next-1", ResolvedKind: apiKey, Added: &AddedFacts{Inactive: "probe_failed"}}, want: RefusalModelInactive, wantPr: providercredential.ProviderAnthropic, wantInactive: "probe_failed"},
		{name: "added, inactive, its sandbox predates them", have: pi, facts: ModelFacts{Model: "anthropic/claude-next-1", Added: &AddedFacts{Inactive: SandboxPredatesAddedModels}}, want: RefusalModelInactive, wantPr: providercredential.ProviderAnthropic, wantInactive: SandboxPredatesAddedModels},
		{name: "added and active with an oauth credential", have: pi, facts: ModelFacts{Model: "openai/gpt-next", ResolvedKind: oauth, Added: &AddedFacts{Active: true}}, want: RefusalCredentialKind, wantPr: providercredential.ProviderOpenAI},
		{name: "added and active on an undeclared provider", have: anthropicOnly(), facts: ModelFacts{Model: "google/gemini-next", Added: &AddedFacts{Active: true}}, want: RefusalProviderNotRun, wantPr: providercredential.ProviderGoogle},
		{name: "added and inactive, listed anyway", have: pi, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, ResolvedKind: apiKey, Added: &AddedFacts{Inactive: "retired"}}},
		{name: "added and inactive on an open catalogue", have: openCode, facts: ModelFacts{Model: "anthropic/claude-next-1", Listed: true, Added: &AddedFacts{Inactive: "retired"}}},
		// The effort arm (ResolveEffort over Levels), closed catalogues
		// only, after every model arm.
		{name: "a served effort on pi", have: pi, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, ResolvedKind: apiKey, Effort: str("high"), Levels: haikuLevels}},
		{name: "no effort on pi", have: pi, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, Levels: haikuLevels}},
		{name: "none translated where off is served", have: pi, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, Effort: str("none"), Levels: haikuLevels}},
		{name: "an unserved effort on pi", have: pi, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, ResolvedKind: apiKey, Effort: str("max"), Levels: haikuLevels}, want: RefusalEffortNotServed, wantPr: providercredential.ProviderAnthropic, wantEffort: "max"},
		{name: "the empty effort on pi", have: pi, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, Effort: str(""), Levels: haikuLevels}, want: RefusalEffortNotServed, wantPr: providercredential.ProviderAnthropic, wantEffort: ""},
		{name: "none where off is not served", have: pi, facts: ModelFacts{Model: "anthropic/claude-next-1", Listed: true, Effort: str("none"), Levels: []string{"low", "high"}}, want: RefusalEffortNotServed, wantPr: providercredential.ProviderAnthropic, wantEffort: "none"},
		{name: "an added model's kept efforts", have: pi, facts: ModelFacts{Model: "anthropic/claude-next-1", Effort: str("high"), Levels: []string{"low", "high"}, Added: &AddedFacts{Active: true}}},
		{name: "an effort an added model's probe did not keep", have: pi, facts: ModelFacts{Model: "anthropic/claude-next-1", Effort: str("medium"), Levels: []string{"low", "high"}, Added: &AddedFacts{Active: true}}, want: RefusalEffortNotServed, wantPr: providercredential.ProviderAnthropic, wantEffort: "medium"},
		{name: "any effort on an open catalogue", have: openCode, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, Effort: str("turbo")}},
		{name: "any effort, no model known", have: pi, facts: ModelFacts{Effort: str("turbo")}},
		// A model refusal wins over an effort refusal.
		{name: "unlisted at an unserved effort", have: pi, facts: ModelFacts{Model: "anthropic/claude-nonexistent-9", Effort: str("turbo")}, want: RefusalNotInCatalogue, wantPr: providercredential.ProviderAnthropic},
		{name: "inactive at an unserved effort", have: pi, facts: ModelFacts{Model: "anthropic/claude-next-1", Effort: str("turbo"), Added: &AddedFacts{Inactive: "probe_failed"}}, want: RefusalModelInactive, wantPr: providercredential.ProviderAnthropic, wantInactive: "probe_failed"},
		{name: "undeclared provider at an unserved effort", have: anthropicOnly(), facts: ModelFacts{Model: "google/gemini-2.5-pro", Listed: true, Effort: str("turbo")}, want: RefusalProviderNotRun, wantPr: providercredential.ProviderGoogle},
		{name: "oauth at an unserved effort", have: pi, facts: ModelFacts{Model: "openai/gpt-5.4", Listed: true, ResolvedKind: oauth, Effort: str("turbo"), Levels: []string{"low"}}, want: RefusalCredentialKind, wantPr: providercredential.ProviderOpenAI},
		// openai-codex, a linked ChatGPT account's models: pi runs it on
		// the session's openai credential when that credential is the
		// ChatGPT link, whose access token the sandbox agent writes into
		// pi's auth file, and on nothing else (docs/DECISIONS.md). The ids
		// are made up: the facts say what the catalogue lists.
		{name: "openai-codex on the link", have: pi, facts: ModelFacts{Model: "openai-codex/gpt-linked-1", Listed: true, ResolvedKind: oauth}},
		{name: "openai-codex with no resolved credential", have: pi, facts: ModelFacts{Model: "openai-codex/gpt-linked-1", Listed: true}},
		{name: "openai-codex at an unserved effort", have: pi, facts: ModelFacts{Model: "openai-codex/gpt-linked-1", Listed: true, ResolvedKind: oauth, Effort: str("turbo"), Levels: []string{"low"}}, want: RefusalEffortNotServed, wantPr: ProviderOpenAICodex, wantEffort: "turbo"},
		{name: "openai-codex on an api key", have: pi, facts: ModelFacts{Model: "openai-codex/gpt-linked-1", Listed: true, ResolvedKind: apiKey}, want: RefusalCredentialKind, wantPr: ProviderOpenAICodex},
		{name: "openai-codex unlisted", have: pi, facts: ModelFacts{Model: "openai-codex/gpt-nonexistent", ResolvedKind: oauth}, want: RefusalNotInCatalogue, wantPr: ProviderOpenAICodex},
		{name: "openai-codex on opencode", have: openCode, facts: ModelFacts{Model: "openai-codex/gpt-linked-1", Listed: true, ResolvedKind: apiKey}},
		{name: "openai-codex on closed providers", have: closed, facts: ModelFacts{Model: "openai-codex/gpt-linked-1", Listed: true, ResolvedKind: oauth}, want: RefusalProviderNotRun, wantPr: ProviderOpenAICodex},
		// A linked user's openai/<id> stays refused, and names
		// openai-codex/<id> where the catalogue lists it (Linked); the
		// model is never rewritten.
		{name: "a linked user's openai model", have: pi, facts: ModelFacts{Model: "openai/gpt-linked-1", Listed: true, ResolvedKind: oauth, Linked: "openai-codex/gpt-linked-1"}, want: RefusalCredentialKind, wantPr: providercredential.ProviderOpenAI, wantInstead: "openai-codex/gpt-linked-1"},
		{name: "a linked user's openai model, unlisted", have: pi, facts: ModelFacts{Model: "openai/gpt-nonexistent", ResolvedKind: oauth, Linked: "openai-codex/gpt-nonexistent"}, want: RefusalNotInCatalogue, wantPr: providercredential.ProviderOpenAI},
		{name: "an api key on openai, linked name known", have: pi, facts: ModelFacts{Model: "openai/gpt-linked-1", Listed: true, ResolvedKind: apiKey, Linked: "openai-codex/gpt-linked-1"}},
		{name: "a linked name of another provider's credential", have: pi, facts: ModelFacts{Model: "anthropic/claude-haiku-4-5", Listed: true, ResolvedKind: oauth, Linked: "openai-codex/claude-haiku-4-5"}, want: RefusalCredentialKind, wantPr: providercredential.ProviderAnthropic},
		{name: "a linked name whose provider does not take that kind", have: linkedTakesAnotherKind, facts: ModelFacts{Model: "openai/gpt-linked-1", Listed: true, ResolvedKind: oauth, Linked: "openai-codex/gpt-linked-1"}, want: RefusalCredentialKind, wantPr: providercredential.ProviderOpenAI},
		{name: "a linked name on a runtime with no linked provider", have: openCode, facts: ModelFacts{Model: "anthropic/claude-opus-4-5", Listed: true, ResolvedKind: oauth, Linked: "openai-codex/claude-opus-4-5"}, want: RefusalCredentialKind, wantPr: providercredential.ProviderAnthropic},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, refused := CheckModel(tc.have, tc.facts)
			if refused != (tc.want != "") || got.Reason != tc.want {
				t.Fatalf("CheckModel(%+v) = %+v, %v; want reason %q", tc.facts, got, refused, tc.want)
			}
			if !refused {
				if got != (ModelRefusal{}) {
					t.Errorf("a pass returned %+v, want the zero refusal", got)
				}
				return
			}
			if got.Model != tc.facts.Model || got.Provider != tc.wantPr {
				t.Errorf("refusal names model %q provider %q, want %q %q", got.Model, got.Provider, tc.facts.Model, tc.wantPr)
			}
			wantKind := providercredential.Kind("")
			if tc.want == RefusalCredentialKind {
				wantKind = tc.facts.ResolvedKind
			}
			if got.Kind != wantKind {
				t.Errorf("refusal names kind %q, want %q", got.Kind, wantKind)
			}
			if got.Inactive != tc.wantInactive {
				t.Errorf("refusal names why inactive %q, want %q", got.Inactive, tc.wantInactive)
			}
			if got.Instead != tc.wantInstead {
				t.Errorf("refusal names instead %q, want %q", got.Instead, tc.wantInstead)
			}
			if tc.want != RefusalEffortNotServed {
				if got.Effort != nil {
					t.Errorf("a %s refusal names the effort %+v, want none", got.Reason, *got.Effort)
				}
				return
			}
			if got.Effort == nil || got.Effort.Effort != tc.wantEffort || got.Effort.Model != tc.facts.Model || !slices.Equal(got.Effort.Levels, tc.facts.Levels) {
				t.Errorf("effort refusal %+v, want effort %q, model %q, levels %v", got.Effort, tc.wantEffort, tc.facts.Model, tc.facts.Levels)
			}
		})
	}
}

func TestKindsMatter(t *testing.T) {
	t.Parallel()
	pi, _ := Declared(Pi)
	openCode, _ := Declared(OpenCode)
	for _, tc := range []struct {
		name  string
		have  Capabilities
		model string
		want  bool
	}{
		{"pi, a provider it takes by key only", pi, "anthropic/claude-haiku-4-5", true},
		{"pi, openai", pi, "openai/gpt-5.4", true},
		{"opencode, its oauth provider", openCode, "openai/gpt-5.4", false},
		{"opencode, a provider it takes by key only", openCode, "anthropic/claude-opus-4-5", true},
		{"opencode, a provider outside the table", openCode, "otherlab/large-1", false},
		{"no provider", pi, "big-pickle", false},
		{"no model", pi, "", false},
		{"an undeclared provider", anthropicOnly(), "google/gemini-2.5-pro", false},
		{"pi, openai-codex", pi, "openai-codex/gpt-linked-1", true},
		{"opencode, openai-codex", openCode, "openai-codex/gpt-linked-1", false},
		{"no linked provider, openai-codex", anthropicOnly(), "openai-codex/gpt-linked-1", false},
	} {
		if got := KindsMatter(tc.have, tc.model); got != tc.want {
			t.Errorf("%s: KindsMatter(%q) = %v, want %v", tc.name, tc.model, got, tc.want)
		}
	}
}

func TestCredentialProvider(t *testing.T) {
	t.Parallel()
	pi, _ := Declared(Pi)
	openCode, _ := Declared(OpenCode)
	for _, tc := range []struct {
		name   string
		have   Capabilities
		model  string
		want   providercredential.Provider
		wantOK bool
	}{
		{"a table provider", pi, "anthropic/claude-haiku-4-5", providercredential.ProviderAnthropic, true},
		{"a table provider, as ModelProvider reads it", openCode, " OpenAI/gpt-5.4", providercredential.ProviderOpenAI, true},
		{"pi's openai-codex reads openai", pi, "openai-codex/gpt-linked-1", providercredential.ProviderOpenAI, true},
		{"openai-codex, as ModelProvider reads a provider", pi, " OpenAI-Codex/gpt-linked-1", providercredential.ProviderOpenAI, true},
		{"openai-codex on opencode", openCode, "openai-codex/gpt-linked-1", "", false},
		{"a provider outside the table", pi, "otherlab/large-1", "", false},
		{"no provider", pi, "big-pickle", "", false},
		{"no model", pi, "", "", false},
	} {
		got, ok := CredentialProvider(tc.have, tc.model)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("%s: CredentialProvider(%q) = %q, %v; want %q, %v", tc.name, tc.model, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestLinkOnly(t *testing.T) {
	t.Parallel()
	pi, _ := Declared(Pi)
	openCode, _ := Declared(OpenCode)
	oauth := providercredential.KindOAuth
	openAIByLink := Capabilities{Providers: map[providercredential.Provider][]providercredential.Kind{providercredential.ProviderOpenAI: {oauth}}}
	noKinds := Capabilities{Providers: map[providercredential.Provider][]providercredential.Kind{providercredential.ProviderOpenAI: {}}}
	for _, tc := range []struct {
		name   string
		have   Capabilities
		model  string
		want   providercredential.Provider
		wantOK bool
	}{
		{"pi's openai-codex", pi, "openai-codex/gpt-linked-1", ProviderOpenAICodex, true},
		{"pi's openai-codex, as a provider is read", pi, " OpenAI-Codex/gpt-linked-1", ProviderOpenAICodex, true},
		{"pi's openai, by key", pi, "openai/gpt-5.4", "", false},
		{"pi's anthropic, by key", pi, "anthropic/claude-haiku-4-5", "", false},
		{"opencode's openai, by key or link", openCode, "openai/gpt-5.4", "", false},
		{"openai-codex on opencode, undeclared", openCode, "openai-codex/gpt-linked-1", "", false},
		{"a table provider taken by link alone", openAIByLink, "openai/gpt-5.4", providercredential.ProviderOpenAI, true},
		{"a provider declared with no kind", noKinds, "openai/gpt-5.4", "", false},
		{"no provider", pi, "big-pickle", "", false},
		{"no model", pi, "", "", false},
	} {
		got, ok := LinkOnly(tc.have, tc.model)
		if got != tc.want || ok != tc.wantOK {
			t.Errorf("%s: LinkOnly(%q) = %q, %v; want %q, %v", tc.name, tc.model, got, ok, tc.want, tc.wantOK)
		}
	}
}

func TestRuntimeModelMessage(t *testing.T) {
	t.Parallel()
	pi, _ := Declared(Pi)
	twoKinds := Capabilities{Providers: map[providercredential.Provider][]providercredential.Kind{
		providercredential.ProviderOpenAI: {providercredential.KindAPIKey, "token"},
	}}
	for _, tc := range []struct {
		name    string
		runtime Name
		have    Capabilities
		refusal ModelRefusal
		want    string
	}{
		{
			name: "not in catalogue", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalNotInCatalogue, Model: "anthropic/claude-nonexistent-9", Provider: providercredential.ProviderAnthropic},
			want:    "this session's runtime `pi` cannot run the model `anthropic/claude-nonexistent-9`: its catalogue does not list it",
		},
		{
			name: "added and inactive", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalModelInactive, Model: "anthropic/claude-next-1", Provider: providercredential.ProviderAnthropic, Inactive: "runtime_changed"},
			want:    "this session's runtime `pi` cannot run the model `anthropic/claude-next-1`: it was added in Settings and is not active: runtime_changed",
		},
		{
			name: "added, inactive, no reason", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalModelInactive, Model: "anthropic/claude-next-1", Provider: providercredential.ProviderAnthropic},
			want:    "this session's runtime `pi` cannot run the model `anthropic/claude-next-1`: it was added in Settings and is not active",
		},
		{
			name: "added, its sandbox predates them", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalModelInactive, Model: "anthropic/claude-next-1", Provider: providercredential.ProviderAnthropic, Inactive: SandboxPredatesAddedModels},
			want: "this session's runtime `pi` cannot run the model `anthropic/claude-next-1`: it was added in Settings, " +
				"and this session's sandbox runs an agent that cannot declare it: the session's next sandbox can run it",
		},
		{
			name: "provider not run", runtime: Pi, have: anthropicOnly(),
			refusal: ModelRefusal{Reason: RefusalProviderNotRun, Model: "google/gemini-2.5-pro", Provider: providercredential.ProviderGoogle},
			want:    "this session's runtime `pi` cannot run the model `google/gemini-2.5-pro`: it does not run provider `google`",
		},
		{
			name: "no provider named", runtime: Pi, have: Capabilities{},
			refusal: ModelRefusal{Reason: RefusalProviderNotRun, Model: "big-pickle"},
			want:    "this session's runtime `pi` cannot run the model `big-pickle`: it names no provider",
		},
		{
			name: "credential kind", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalCredentialKind, Model: "openai/gpt-5.4", Provider: providercredential.ProviderOpenAI, Kind: providercredential.KindOAuth},
			want:    "this session's runtime `pi` cannot run the model `openai/gpt-5.4`: the credential this session resolves for `openai` is `oauth`, and `pi` accepts only `api_key` for it",
		},
		{
			name: "credential kind, the linked model named", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalCredentialKind, Model: "openai/gpt-linked-1", Provider: providercredential.ProviderOpenAI, Kind: providercredential.KindOAuth, Instead: "openai-codex/gpt-linked-1"},
			want: "this session's runtime `pi` cannot run the model `openai/gpt-linked-1`: the credential this session resolves for `openai` is `oauth`, " +
				"and `pi` accepts only `api_key` for it; on that credential `pi` runs this model as `openai-codex/gpt-linked-1`",
		},
		{
			name: "credential kind of a linked provider", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalCredentialKind, Model: "openai-codex/gpt-linked-1", Provider: ProviderOpenAICodex, Kind: providercredential.KindAPIKey},
			want: "this session's runtime `pi` cannot run the model `openai-codex/gpt-linked-1`: `openai-codex` runs on the credential this session resolves for `openai`, " +
				"which is `api_key`, and `pi` accepts only `oauth` for `openai-codex`",
		},
		{
			name: "credential kind, two accepted", runtime: OpenCode, have: twoKinds,
			refusal: ModelRefusal{Reason: RefusalCredentialKind, Model: "openai/gpt-5.4", Provider: providercredential.ProviderOpenAI, Kind: providercredential.KindOAuth},
			want:    "this session's runtime `opencode` cannot run the model `openai/gpt-5.4`: the credential this session resolves for `openai` is `oauth`, and `opencode` accepts only `api_key` or `token` for it",
		},
		{
			name: "effort not served", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalEffortNotServed, Model: "anthropic/claude-haiku-4-5", Provider: providercredential.ProviderAnthropic,
				Effort: &EffortRefusal{Effort: "max", Model: "anthropic/claude-haiku-4-5", Levels: []string{"off", "minimal", "low", "medium", "high"}}},
			want: "this session's runtime `pi` cannot run the model `anthropic/claude-haiku-4-5`: it does not serve the effort `max` (it serves off, minimal, low, medium, high)",
		},
		{
			name: "the empty effort", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalEffortNotServed, Model: "anthropic/claude-haiku-4-5", Provider: providercredential.ProviderAnthropic,
				Effort: &EffortRefusal{Model: "anthropic/claude-haiku-4-5", Levels: []string{"off", "high"}}},
			want: "this session's runtime `pi` cannot run the model `anthropic/claude-haiku-4-5`: it does not serve the effort \"\" (it serves off, high)",
		},
		{
			name: "effort not served, nothing named", runtime: Pi, have: pi,
			refusal: ModelRefusal{Reason: RefusalEffortNotServed, Model: "anthropic/claude-haiku-4-5"},
			want:    "this session's runtime `pi` cannot run the model `anthropic/claude-haiku-4-5`: it does not serve the effort asked for",
		},
		{name: "no refusal", runtime: Pi, have: pi, refusal: ModelRefusal{}, want: ""},
	} {
		if got := tc.refusal.Message(tc.runtime, tc.have); got != tc.want {
			t.Errorf("%s: Message = %q, want %q", tc.name, got, tc.want)
		} // Why is the reason alone: the message less its head naming the
		// runtime and the model.
		head := "this session's runtime `" + string(tc.runtime) + "` cannot run the model `" + tc.refusal.Model + "`: "
		if got, want := tc.refusal.Why(tc.runtime, tc.have), strings.TrimPrefix(tc.want, head); got != want {
			t.Errorf("%s: Why = %q, want %q", tc.name, got, want)
		}

	}
}

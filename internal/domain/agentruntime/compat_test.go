package agentruntime

import (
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
	tests := []struct {
		name   string
		have   Capabilities
		facts  ModelFacts
		want   ModelRefusalReason // "" passes
		wantPr providercredential.Provider
	}{
		{name: "empty model on pi", have: pi, facts: ModelFacts{}},
		{name: "empty model on opencode", have: openCode, facts: ModelFacts{}},
		{name: "no provider on an open runtime", have: openCode, facts: ModelFacts{Model: "big-pickle", Listed: true}},
		{name: "no provider on a closed catalogue", have: pi, facts: ModelFacts{Model: "big-pickle"}, want: RefusalNotInCatalogue},
		{name: "no provider on closed providers", have: closed, facts: ModelFacts{Model: "big-pickle", Listed: true}, want: RefusalProviderNotRun},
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
	} {
		if got := KindsMatter(tc.have, tc.model); got != tc.want {
			t.Errorf("%s: KindsMatter(%q) = %v, want %v", tc.name, tc.model, got, tc.want)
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
			name: "credential kind, two accepted", runtime: OpenCode, have: twoKinds,
			refusal: ModelRefusal{Reason: RefusalCredentialKind, Model: "openai/gpt-5.4", Provider: providercredential.ProviderOpenAI, Kind: providercredential.KindOAuth},
			want:    "this session's runtime `opencode` cannot run the model `openai/gpt-5.4`: the credential this session resolves for `openai` is `oauth`, and `opencode` accepts only `api_key` or `token` for it",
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

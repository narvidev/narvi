package agentruntime

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/narvidev/narvi/internal/domain/providercredential"
)

func TestDeclared(t *testing.T) {
	t.Parallel()
	api := []providercredential.Kind{providercredential.KindAPIKey}
	// table is every provider of the credential table on an API key, with
	// the rows a runtime adds or changes.
	table := func(changed map[providercredential.Provider][]providercredential.Kind) map[providercredential.Provider][]providercredential.Kind {
		out := map[providercredential.Provider][]providercredential.Kind{}
		for _, p := range providercredential.AllProviders {
			out[p] = api
		}
		maps.Copy(out, changed)
		return out
	}
	tests := []struct {
		name            Name
		ok              bool
		allow           []Capability
		providers       map[providercredential.Provider][]providercredential.Kind
		credentialOf    map[providercredential.Provider]providercredential.Provider
		openProviders   bool
		closedCatalogue bool
	}{
		{
			name:  OpenCode,
			ok:    true,
			allow: []Capability{Compaction, CostPerStep, PlanMode, Resume, ReviewSubAgents, SentinelFixRestriction, SubTasks, VerdictTool},
			providers: table(map[providercredential.Provider][]providercredential.Kind{
				providercredential.ProviderOpenAI: {providercredential.KindAPIKey, providercredential.KindOAuth},
			}),
			// OpenCode runs a provider outside the table on a key from
			// sandbox secrets, and any model of a provider it runs.
			openProviders: true,
		},
		{
			name:  Pi,
			ok:    true,
			allow: []Capability{Compaction, CostPerStep, DecisionTrace, PlanMode, Resume, SentinelFixRestriction, SubTasks},
			providers: table(map[providercredential.Provider][]providercredential.Kind{
				// A linked ChatGPT account's models, on the ChatGPT link
				// alone.
				ProviderOpenAICodex: {providercredential.KindOAuth},
			}),
			// openai-codex reads the session's openai credential.
			credentialOf: map[providercredential.Provider]providercredential.Provider{ProviderOpenAICodex: providercredential.ProviderOpenAI},
			// pi's set_model refuses a model its catalogue does not list.
			closedCatalogue: true,
		},
		{name: "claude", ok: false},
		{name: "", ok: false},
	}
	for _, tc := range tests {
		t.Run(string(tc.name), func(t *testing.T) {
			t.Parallel()
			got, ok := Declared(tc.name)
			if ok != tc.ok || ok != Known(tc.name) {
				t.Fatalf("Declared(%q) ok = %v, Known = %v, want %v", tc.name, ok, Known(tc.name), tc.ok)
			}
			if !slices.Equal(got.Allow, tc.allow) {
				t.Errorf("Declared(%q).Allow = %v, want %v", tc.name, got.Allow, tc.allow)
			}
			if len(got.Providers) != len(tc.providers) {
				t.Errorf("Declared(%q).Providers = %v, want %v", tc.name, got.Providers, tc.providers)
			}
			for p, kinds := range tc.providers {
				if !slices.Equal(got.Providers[p], kinds) {
					t.Errorf("Declared(%q).Providers[%s] = %v, want %v", tc.name, p, got.Providers[p], kinds)
				}
			}
			if !maps.Equal(got.CredentialOf, tc.credentialOf) {
				t.Errorf("Declared(%q).CredentialOf = %v, want %v", tc.name, got.CredentialOf, tc.credentialOf)
			}
			if got.OpenProviders != tc.openProviders || got.ClosedCatalogue != tc.closedCatalogue {
				t.Errorf("Declared(%q) OpenProviders, ClosedCatalogue = %v, %v; want %v, %v", tc.name, got.OpenProviders, got.ClosedCatalogue, tc.openProviders, tc.closedCatalogue)
			}
			if !slices.IsSorted(got.Allow) {
				t.Errorf("Declared(%q).Allow = %v is not sorted", tc.name, got.Allow)
			}
		})
	}
}

// scribble writes through every slice c holds, and its map: a copy that
// shares any of them with c changes with it.
func scribble(c Capabilities) {
	c.Allow[0] = Skills
	for p := range c.Providers {
		c.Providers[p][0] = providercredential.KindOAuth
	}
	c.Providers["otherlab"] = []providercredential.Kind{providercredential.KindAPIKey}
	if c.CredentialOf != nil {
		c.CredentialOf["otherlab"] = providercredential.ProviderAnthropic
	}
}

// TestDeclared_Copy: a caller that edits its copy changes nobody else's.
// The table is built afresh on every call, so a Declared that skipped its
// clone would pass too: nothing else holds what it returns. The clone's
// depth is pinned where a declaration is held across calls, an Offer's
// (TestOffer, "lookup is a copy").
func TestDeclared_Copy(t *testing.T) {
	t.Parallel()
	for _, name := range []Name{OpenCode, Pi} {
		c, _ := Declared(name)
		scribble(c)
		again, _ := Declared(name)
		want := declared()[name]
		if !reflect.DeepEqual(again, want) {
			t.Errorf("an edited copy changed %s's table: %+v, want %+v", name, again, want)
		}
	}
}

func TestAccepts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     Name
		provider providercredential.Provider
		kind     providercredential.Kind
		want     bool
	}{
		{OpenCode, providercredential.ProviderOpenAI, providercredential.KindOAuth, true},
		{OpenCode, providercredential.ProviderAnthropic, providercredential.KindOAuth, false},
		{Pi, providercredential.ProviderOpenAI, providercredential.KindOAuth, false},
		{Pi, providercredential.ProviderAnthropic, providercredential.KindAPIKey, true},
		{Pi, providercredential.ProviderMistral, providercredential.KindAPIKey, true},
		{Pi, providercredential.ProviderMistral, providercredential.KindOAuth, false},
		{Pi, "zai", providercredential.KindAPIKey, false},
		{Pi, ProviderOpenAICodex, providercredential.KindOAuth, true},
		{Pi, ProviderOpenAICodex, providercredential.KindAPIKey, false},
		{OpenCode, ProviderOpenAICodex, providercredential.KindOAuth, false},
	} {
		c, _ := Declared(tc.name)
		if got := c.Accepts(tc.provider, tc.kind); got != tc.want {
			t.Errorf("%s accepts %s/%s = %v, want %v", tc.name, tc.provider, tc.kind, got, tc.want)
		}
	}
}

func TestNeeds(t *testing.T) {
	t.Parallel()
	base := []Capability{Compaction, CostPerStep, Resume}
	with := func(c ...Capability) []Capability { return sorted(append(slices.Clone(base), c...)...) }
	tests := []struct {
		name  string
		facts TurnFacts
		want  []Capability
	}{
		{"a build turn", TurnFacts{}, base},
		{"a plan-mode turn", TurnFacts{PlanMode: true}, with(PlanMode)},
		{"a sentinel fix", TurnFacts{SentinelFix: true}, with(SentinelFixRestriction)},
		{"a review", TurnFacts{Review: true}, with(VerdictTool, ReviewSubAgents, SubTasks)},
		{"the release composition pass", TurnFacts{Review: true, CompositionPass: true}, base},
		{"a session with skills", TurnFacts{Skills: true}, with(Skills)},
		{"a plan-mode sentinel fix", TurnFacts{PlanMode: true, SentinelFix: true}, with(PlanMode, SentinelFixRestriction)},
		{"everything", TurnFacts{PlanMode: true, SentinelFix: true, Review: true, Skills: true}, slices.DeleteFunc(slices.Clone(AllCapabilities), func(c Capability) bool { return c == DecisionTrace })},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Needs(tc.facts); !slices.Equal(got, tc.want) {
				t.Errorf("Needs(%+v) = %v, want %v", tc.facts, got, tc.want)
			}
		})
	}
}

// TestNeeds_NeverAsksForDecisionTrace: tracing observes and requires
// nothing of a turn (technical plan §52.1), so no turn needs it, and a
// turn on a runtime that does not declare it, OpenCode's, is never refused
// for it, whatever the turn.
func TestNeeds_NeverAsksForDecisionTrace(t *testing.T) {
	t.Parallel()
	openCode, _ := Declared(OpenCode)
	if openCode.Allows(DecisionTrace) {
		t.Fatal("OpenCode declares decision_trace; only pi's adapter records a step's manifest")
	}
	for mask := range 32 {
		facts := TurnFacts{PlanMode: mask&1 != 0, SentinelFix: mask&2 != 0, Review: mask&4 != 0, Skills: mask&8 != 0, CompositionPass: mask&16 != 0}
		if need := Needs(facts); slices.Contains(need, DecisionTrace) {
			t.Errorf("Needs(%+v) = %v asks for decision_trace", facts, need)
		}
		if missing := Missing(Needs(facts), openCode); slices.Contains(missing, DecisionTrace) {
			t.Errorf("a turn %+v on OpenCode is refused for decision_trace: %v", facts, missing)
		}
	}
}

func TestMissing(t *testing.T) {
	t.Parallel()
	pi, _ := Declared(Pi)
	openCode, _ := Declared(OpenCode)
	tests := []struct {
		name    string
		facts   TurnFacts
		have    Capabilities
		missing []Capability
		message string
	}{
		{"a plan-mode turn on pi", TurnFacts{PlanMode: true}, pi, nil, ""},
		{"a sentinel fix on pi", TurnFacts{SentinelFix: true}, pi, nil, ""},
		{"a sentinel fix's plan-mode turn on pi", TurnFacts{PlanMode: true, SentinelFix: true}, pi, nil, ""},
		{"a review on pi", TurnFacts{Review: true}, pi, []Capability{ReviewSubAgents, VerdictTool}, "this session's runtime `pi` does not declare `review_sub_agents`"},
		{"a review on OpenCode", TurnFacts{Review: true}, openCode, nil, ""},
		{"the release composition pass on pi", TurnFacts{Review: true, CompositionPass: true}, pi, nil, ""},
		{"the release composition pass on OpenCode", TurnFacts{Review: true, CompositionPass: true}, openCode, nil, ""},
		{"skills on OpenCode", TurnFacts{Skills: true}, openCode, []Capability{Skills}, "this session's runtime `opencode` does not declare `skills`"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Missing(Needs(tc.facts), tc.have)
			if !slices.Equal(got, tc.missing) {
				t.Errorf("Missing = %v, want %v", got, tc.missing)
			}
			name := Pi
			if slices.Equal(tc.have.Allow, openCode.Allow) {
				name = OpenCode
			}
			if msg := RefusalMessage(name, got); msg != tc.message {
				t.Errorf("RefusalMessage = %q, want %q", msg, tc.message)
			}
		})
	}
}

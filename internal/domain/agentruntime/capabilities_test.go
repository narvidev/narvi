package agentruntime

import (
	"slices"
	"testing"

	"github.com/narvidev/narvi/internal/domain/providercredential"
)

func TestDeclared(t *testing.T) {
	t.Parallel()
	api := []providercredential.Kind{providercredential.KindAPIKey}
	tests := []struct {
		name            Name
		ok              bool
		allow           []Capability
		providers       map[providercredential.Provider][]providercredential.Kind
		openProviders   bool
		closedCatalogue bool
	}{
		{
			name:  OpenCode,
			ok:    true,
			allow: []Capability{Compaction, CostPerStep, PlanMode, Resume, ReviewSubAgents, SentinelFixRestriction, SubTasks, VerdictTool},
			providers: map[providercredential.Provider][]providercredential.Kind{
				providercredential.ProviderAnthropic: api,
				providercredential.ProviderGoogle:    api,
				providercredential.ProviderOpenAI:    {providercredential.KindAPIKey, providercredential.KindOAuth},
			},
			// OpenCode runs a provider outside the table on a key from
			// sandbox secrets, and any model of a provider it runs.
			openProviders: true,
		},
		{
			name:  Pi,
			ok:    true,
			allow: []Capability{Compaction, CostPerStep, PlanMode, Resume, SentinelFixRestriction, SubTasks},
			providers: map[providercredential.Provider][]providercredential.Kind{
				providercredential.ProviderAnthropic: api,
				providercredential.ProviderGoogle:    api,
				providercredential.ProviderOpenAI:    api,
			},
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
			if got.OpenProviders != tc.openProviders || got.ClosedCatalogue != tc.closedCatalogue {
				t.Errorf("Declared(%q) OpenProviders, ClosedCatalogue = %v, %v; want %v, %v", tc.name, got.OpenProviders, got.ClosedCatalogue, tc.openProviders, tc.closedCatalogue)
			}
			if !slices.IsSorted(got.Allow) {
				t.Errorf("Declared(%q).Allow = %v is not sorted", tc.name, got.Allow)
			}
		})
	}
}

// TestDeclared_Copy: a caller that edits its copy changes nobody else's.
func TestDeclared_Copy(t *testing.T) {
	t.Parallel()
	c, _ := Declared(Pi)
	c.Allow[0] = Skills
	c.Providers[providercredential.ProviderOpenAI] = []providercredential.Kind{providercredential.KindOAuth}
	c.Providers[providercredential.ProviderAnthropic][0] = providercredential.KindOAuth
	again, _ := Declared(Pi)
	if again.Allows(Skills) || again.Accepts(providercredential.ProviderOpenAI, providercredential.KindOAuth) ||
		again.Accepts(providercredential.ProviderAnthropic, providercredential.KindOAuth) || !again.ClosedCatalogue {
		t.Fatalf("an edited copy changed the table: %+v", again)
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
		{Pi, "mistral", providercredential.KindAPIKey, false},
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
		{"a session with skills", TurnFacts{Skills: true}, with(Skills)},
		{"a plan-mode sentinel fix", TurnFacts{PlanMode: true, SentinelFix: true}, with(PlanMode, SentinelFixRestriction)},
		{"everything", TurnFacts{PlanMode: true, SentinelFix: true, Review: true, Skills: true}, AllCapabilities},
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

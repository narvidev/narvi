package agentruntime

import (
	"slices"
	"testing"
)

func TestResolveEffort(t *testing.T) {
	t.Parallel()
	const model = "anthropic/a-model"
	withOff := []string{"off", "minimal", "low", "medium", "high"}
	withoutOff := []string{"low", "medium", "high", "xhigh", "max"}
	str := func(s string) *string { return &s }
	tests := []struct {
		name         string
		levels       []string
		requested    *string
		defaultLevel string
		want         string
		refused      bool
	}{
		{name: "nil names the default level", levels: withOff, requested: nil, defaultLevel: "medium", want: "medium"},
		{name: "nil with no default known", levels: withOff, requested: nil, want: ""},
		{name: "a listed name passes as is", levels: withOff, requested: str("high"), defaultLevel: "medium", want: "high"},
		{name: "off listed passes", levels: withOff, requested: str("off"), want: "off"},
		{name: "none is translated where off is listed", levels: withOff, requested: str("none"), defaultLevel: "medium", want: "off"},
		{name: "none is refused where off is not listed", levels: withoutOff, requested: str("none"), refused: true},
		{name: "an unserved level is refused, never clamped", levels: withOff, requested: str("max"), refused: true},
		{name: "the empty string is refused", levels: withOff, requested: str(""), defaultLevel: "medium", refused: true},
		{name: "an unknown name is refused", levels: withOff, requested: str("turbo"), refused: true},
		{name: "a name's case is the catalogue's", levels: withOff, requested: str("High"), refused: true},
		{name: "no levels refuse every name", levels: nil, requested: str("medium"), refused: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, refusal, refused := ResolveEffort(model, tc.levels, tc.requested, tc.defaultLevel)
			if refused != tc.refused {
				t.Fatalf("ResolveEffort refused %v (%+v), want %v", refused, refusal, tc.refused)
			}
			if !refused {
				if got != tc.want {
					t.Fatalf("ResolveEffort = %q, want %q", got, tc.want)
				}
				if refusal.Effort != "" || refusal.Model != "" || refusal.Levels != nil {
					t.Fatalf("a pass returned the refusal %+v, want the zero refusal", refusal)
				}
				return
			}
			if got != "" {
				t.Errorf("a refusal resolved %q, want none", got)
			}
			if refusal.Effort != *tc.requested || refusal.Model != model || !slices.Equal(refusal.Levels, tc.levels) {
				t.Errorf("refusal %+v, want it to name effort %q, model %q and levels %v", refusal, *tc.requested, model, tc.levels)
			}
		})
	}
}

// TestResolveEffort_RefusalOwnsItsLevels: the refusal holds a copy, so a
// caller editing the catalogue's slice never changes what was named.
func TestResolveEffort_RefusalOwnsItsLevels(t *testing.T) {
	t.Parallel()
	levels := []string{"off", "low"}
	effort := "max"
	_, refusal, refused := ResolveEffort("m/x", levels, &effort, "")
	if !refused {
		t.Fatal("max refused: got a pass")
	}
	levels[0] = "edited"
	if refusal.Levels[0] != "off" {
		t.Fatalf("refusal levels %v follow the caller's slice", refusal.Levels)
	}
}

func TestEffortRefusalWhy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal EffortRefusal
		want    string
	}{
		{"a named effort", EffortRefusal{Effort: "max", Model: "m/x", Levels: []string{"off", "low", "medium"}}, "it does not serve the effort `max` (it serves off, low, medium)"},
		{"the empty string", EffortRefusal{Effort: "", Model: "m/x", Levels: []string{"off"}}, `it does not serve the effort "" (it serves off)`},
		{"no level", EffortRefusal{Effort: "low", Model: "m/x"}, "it does not serve the effort `low` (it serves no effort)"},
	} {
		if got := tc.refusal.Why(); got != tc.want {
			t.Errorf("%s: Why = %q, want %q", tc.name, got, tc.want)
		}
	}
}

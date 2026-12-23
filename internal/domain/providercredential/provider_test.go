package providercredential

import (
	"reflect"
	"testing"
)

func TestIsValidProvider(t *testing.T) {
	tests := []struct {
		name string
		p    Provider
		want bool
	}{
		{"google", ProviderGoogle, true},
		{"anthropic", ProviderAnthropic, true},
		{"openai", ProviderOpenAI, true},
		{"an opened provider", ProviderVercelAIGateway, true},
		{"empty", Provider(""), false},
		{"unrecognized", Provider("otherlab"), false},
		{"left out: a subscription plan's endpoint", Provider("zai"), false},
		{"left out: shares moonshotai's variable", Provider("moonshotai-cn"), false},
		{"the ChatGPT link's models, on openai's credential", Provider("openai-codex"), false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsValidProvider(tc.p); got != tc.want {
				t.Errorf("IsValidProvider(%q) = %v, want %v", tc.p, got, tc.want)
			}
		})
	}
}

func TestEnvVarNames(t *testing.T) {
	tests := []struct {
		name string
		p    Provider
		want []string
	}{
		{"google maps to all 3 catalog names", ProviderGoogle, []string{"GOOGLE_API_KEY", "GOOGLE_GENERATIVE_AI_API_KEY", "GEMINI_API_KEY"}},
		{"anthropic maps to 1 name", ProviderAnthropic, []string{"ANTHROPIC_API_KEY"}},
		{"openai maps to 1 name", ProviderOpenAI, []string{"OPENAI_API_KEY"}},
		{"huggingface maps to its token's name", ProviderHuggingFace, []string{"HF_TOKEN"}},
		{"unrecognized provider maps to nil", Provider("otherlab"), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := EnvVarNames(tc.p)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("EnvVarNames(%q) = %v, want %v", tc.p, got, tc.want)
			}
		})
	}
}

// TestEnvVarNames_ReturnsDefensiveCopy proves a caller mutating the
// returned slice can never corrupt what a LATER call returns -- EnvVarNames'
// own doc comment promises a defensive copy, not the shared backing array.
func TestEnvVarNames_ReturnsDefensiveCopy(t *testing.T) {
	got := EnvVarNames(ProviderGoogle)
	got[0] = "MUTATED"

	again := EnvVarNames(ProviderGoogle)
	if again[0] != "GOOGLE_API_KEY" {
		t.Errorf("second call's first element = %q, want %q (mutating a previous return value must not leak through)", again[0], "GOOGLE_API_KEY")
	}
}

// TestAllProviders_EveryEntryIsValid: the list and the variables' map hold
// one set of providers, each once, and no two providers share a variable,
// since a sandbox's environment holds one key per name.
func TestAllProviders_EveryEntryIsValid(t *testing.T) {
	if len(AllProviders) != len(envVarNames) {
		t.Errorf("AllProviders holds %d providers and the variables' map %d", len(AllProviders), len(envVarNames))
	}
	seen, owner := map[Provider]bool{}, map[string]Provider{}
	for _, p := range AllProviders {
		if !IsValidProvider(p) {
			t.Errorf("AllProviders contains %q, which IsValidProvider rejects", p)
		}
		if seen[p] {
			t.Errorf("AllProviders lists %q twice", p)
		}
		seen[p] = true
		for _, name := range EnvVarNames(p) {
			if other, taken := owner[name]; taken {
				t.Errorf("%s and %s share %s", other, p, name)
			}
			owner[name] = p
		}
	}
}

// TestAllEnvVarNames_IsTheUnionAcrossEveryProvider pins AllEnvVarNames'
// own documented contract (§27.1): the flattened union of every
// Provider's own EnvVarNames, in AllProviders' own declaration order --
// this is the exact set internal/domain/sandboxsecret.ValidateName rejects
// as sandbox_secrets names, so a drift here would silently reopen the
// "one owning mechanism per env-var name" collision §27.1 exists to close.
func TestAllEnvVarNames_IsTheUnionAcrossEveryProvider(t *testing.T) {
	want := []string{
		"GOOGLE_API_KEY", "GOOGLE_GENERATIVE_AI_API_KEY", "GEMINI_API_KEY",
		"ANTHROPIC_API_KEY",
		"OPENAI_API_KEY",
		"BASETEN_API_KEY", "CEREBRAS_API_KEY", "DEEPSEEK_API_KEY", "FIREWORKS_API_KEY", "GROQ_API_KEY",
		"HF_TOKEN", "MINIMAX_API_KEY", "MINIMAX_CN_API_KEY", "MISTRAL_API_KEY", "MOONSHOT_API_KEY",
		"OPENROUTER_API_KEY", "TOGETHER_API_KEY", "AI_GATEWAY_API_KEY", "XAI_API_KEY", "XIAOMI_API_KEY",
	}
	got := AllEnvVarNames()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("AllEnvVarNames() = %v, want %v", got, want)
	}
}

// TestAllEnvVarNames_ReturnsDefensiveCopy mirrors
// TestEnvVarNames_ReturnsDefensiveCopy above -- AllEnvVarNames builds its
// own fresh slice via append, so it never shares backing storage with
// envVarNames' own package-level map values, but this pins that property
// directly rather than leaving it to inference from EnvVarNames' own test.
func TestAllEnvVarNames_ReturnsDefensiveCopy(t *testing.T) {
	got := AllEnvVarNames()
	got[0] = "MUTATED"

	again := AllEnvVarNames()
	if again[0] != "GOOGLE_API_KEY" {
		t.Errorf("second call's first element = %q, want %q (mutating a previous return value must not leak through)", again[0], "GOOGLE_API_KEY")
	}
}

package providercredential

import (
	"errors"
	"slices"
	"strings"
)

// Provider is a model provider Narvi stores a deployment API key for
// (§25.1) -- matches the Postgres provider_credential_provider ENUM
// (migrations/000056_provider_credentials.up.sql, widened by
// migrations/000222_provider_credential_opened_providers.up.sql) verbatim.
type Provider string

// The three providers §25.3 opened with.
const (
	ProviderGoogle    Provider = "google"
	ProviderAnthropic Provider = "anthropic"
	ProviderOpenAI    Provider = "openai"
)

// The providers opened after them (docs/DECISIONS.md, "Models of
// providers outside Narvi's credential table"): each authenticated by one
// deployment key in one variable, at an endpoint fixed in pi's data. The
// ids are pi-ai's, so a model is named "<provider>/<id>" as pi's generated
// catalogue lists it.
const (
	ProviderBaseten         Provider = "baseten"
	ProviderCerebras        Provider = "cerebras"
	ProviderDeepSeek        Provider = "deepseek"
	ProviderFireworks       Provider = "fireworks"
	ProviderGroq            Provider = "groq"
	ProviderHuggingFace     Provider = "huggingface"
	ProviderMiniMax         Provider = "minimax"
	ProviderMiniMaxCN       Provider = "minimax-cn"
	ProviderMistral         Provider = "mistral"
	ProviderMoonshotAI      Provider = "moonshotai"
	ProviderOpenRouter      Provider = "openrouter"
	ProviderTogether        Provider = "together"
	ProviderVercelAIGateway Provider = "vercel-ai-gateway"
	ProviderXAI             Provider = "xai"
	ProviderXiaomi          Provider = "xiaomi"
)

// AllProviders is every recognized Provider, in this file's own
// declaration order -- exported so a caller (e.g. the runtimes'
// declarations, or a test ranging exhaustively) never needs to
// hand-maintain a second list.
var AllProviders = []Provider{
	ProviderGoogle,
	ProviderAnthropic,
	ProviderOpenAI,
	ProviderBaseten,
	ProviderCerebras,
	ProviderDeepSeek,
	ProviderFireworks,
	ProviderGroq,
	ProviderHuggingFace,
	ProviderMiniMax,
	ProviderMiniMaxCN,
	ProviderMistral,
	ProviderMoonshotAI,
	ProviderOpenRouter,
	ProviderTogether,
	ProviderVercelAIGateway,
	ProviderXAI,
	ProviderXiaomi,
}

// IsValidProvider reports whether p is one of AllProviders.
func IsValidProvider(p Provider) bool {
	_, ok := envVarNames[p]
	return ok
}

// envVarNames is §25.3's own verbatim provider->env-var mapping: "provider
// API keys only, mapped provider->env-var name (GOOGLE_API_KEY/
// GOOGLE_GENERATIVE_AI_API_KEY/GEMINI_API_KEY for google, ANTHROPIC_API_KEY,
// OPENAI_API_KEY)".
//
// google deliberately maps to all THREE names, not just one. §25.2's own
// research (verified directly against the pinned OpenCode 1.17.15
// binary's live GET /provider catalog) records the google provider's own
// catalog entry as accepting all three interchangeably ("env:
// GOOGLE_API_KEY, GOOGLE_GENERATIVE_AI_API_KEY, GEMINI_API_KEY") but does
// NOT document which one OpenCode consults first when more than one is
// set, or that setting more than one is unsafe -- there is no documented
// precedence to defer to, and the 3 values this Step ever sets them to
// are always identical (the SAME resolved credential, never 3 different
// ones), so there is no possible conflict from setting all three: at
// worst, 2 of the 3 are redundant for whichever one OpenCode actually
// reads; at no cost is authentication ever LESS likely to succeed than
// picking just one and guessing wrong. This is the conservative choice
// given an underspecified precedence, not a guess disguised as one.
//
// Every provider opened later maps to one variable, the one pi-ai reads its
// key from (piruntime's key table, which a test holds to this one), and no
// two providers share a variable: a sandbox's environment holds one key per
// name. OpenCode reads the same variable for each but minimax-cn, whose
// models it runs on MINIMAX_API_KEY, minimax's.
var envVarNames = map[Provider][]string{
	ProviderGoogle:          {"GOOGLE_API_KEY", "GOOGLE_GENERATIVE_AI_API_KEY", "GEMINI_API_KEY"},
	ProviderAnthropic:       {"ANTHROPIC_API_KEY"},
	ProviderOpenAI:          {"OPENAI_API_KEY"},
	ProviderBaseten:         {"BASETEN_API_KEY"},
	ProviderCerebras:        {"CEREBRAS_API_KEY"},
	ProviderDeepSeek:        {"DEEPSEEK_API_KEY"},
	ProviderFireworks:       {"FIREWORKS_API_KEY"},
	ProviderGroq:            {"GROQ_API_KEY"},
	ProviderHuggingFace:     {"HF_TOKEN"},
	ProviderMiniMax:         {"MINIMAX_API_KEY"},
	ProviderMiniMaxCN:       {"MINIMAX_CN_API_KEY"},
	ProviderMistral:         {"MISTRAL_API_KEY"},
	ProviderMoonshotAI:      {"MOONSHOT_API_KEY"},
	ProviderOpenRouter:      {"OPENROUTER_API_KEY"},
	ProviderTogether:        {"TOGETHER_API_KEY"},
	ProviderVercelAIGateway: {"AI_GATEWAY_API_KEY"},
	ProviderXAI:             {"XAI_API_KEY"},
	ProviderXiaomi:          {"XIAOMI_API_KEY"},
}

// EnvVarNames returns the OS environment variable name(s) provider's own
// resolved credential value must be written to before spawning `opencode
// serve` (internal/sandboxagent/opencodeproc.Spawn's own cmd.Env) -- nil
// for an unrecognized Provider (see IsValidProvider). Every name in the
// returned slice gets the SAME value; see this var's own doc comment
// above for why google returns 3 names rather than 1.
func EnvVarNames(p Provider) []string {
	names, ok := envVarNames[p]
	if !ok {
		return nil
	}
	// Defensive copy -- callers (e.g. spawn-time env-building code) may
	// append to what they get back; envVarNames' own backing arrays must
	// never be mutated out from under every other caller.
	out := make([]string, len(names))
	copy(out, names)
	return out
}

// AllEnvVarNames returns the UNION of every recognized Provider's own
// EnvVarNames, across AllProviders, in AllProviders' own declaration
// order (google's 3 names, then one for each other provider) --
// exported specifically for §27.1's own sandbox_secrets name-validation
// rule (§27.1: "the exact names providercredential.EnvVarNames covers...
// rejected too, so every env-var name has exactly one owning mechanism").
// A caller validating a NEW env-var-shaped name (internal/domain/
// sandboxsecret.ValidateName) calls this ONCE to get the full reserved
// set, rather than hand-maintaining a second, driftable copy of these
// literal strings -- this function is the single source of truth
// envVarNames itself already is, just flattened across every Provider.
func AllEnvVarNames() []string {
	var out []string
	for _, p := range AllProviders {
		out = append(out, EnvVarNames(p)...)
	}
	return out
}

// ProviderOfEnvVar is the provider whose key the environment variable name
// holds; false for a variable of no provider.
func ProviderOfEnvVar(name string) (Provider, bool) {
	for _, p := range AllProviders {
		if slices.Contains(envVarNames[p], name) {
			return p, true
		}
	}
	return "", false
}

// ErrKeyCharacters is ValidateKey's refusal. It never names the key.
var ErrKeyCharacters = errors.New("must not contain a NUL byte or a line break")

// ValidateKey refuses an API key no session could use: a NUL cannot be in
// an environment variable, and a line break, what a key copied with the
// end of its line holds, cannot be in the header a provider reads the key
// from. A key stored before this rule is left out where it is delivered.
func ValidateKey(key string) error {
	if strings.ContainsAny(key, "\x00\r\n") {
		return ErrKeyCharacters
	}
	return nil
}

package agentruntime

import (
	"maps"
	"slices"

	"github.com/narvidev/narvi/internal/domain/providercredential"
)

// Name is an agent runtime's name, as its adapter names it: the value a
// snapshot's provenance and a ready report (contracts' runtimeName).
type Name string

// The agent runtimes this release knows.
const (
	// OpenCode is the runtime every session runs on until the flip.
	OpenCode Name = "opencode"
	// Pi is the runtime that replaces it (technical plan §45.3, D-14).
	Pi Name = "pi"
)

// Capability is one thing a turn may need from its runtime.
type Capability string

// ProviderOpenAICodex is pi-ai's provider for the models a linked ChatGPT
// account serves (technical plan §29, docs/DECISIONS.md): a model provider
// outside Narvi's credential table, which pi runs on the session's openai
// credential when that credential is the ChatGPT link.
const ProviderOpenAICodex providercredential.Provider = "openai-codex"

// The capabilities a runtime may declare (technical plan §45.2).
const (
	// PlanMode: a plan-mode turn cannot use an edit or write tool.
	PlanMode Capability = "plan_mode"
	// SubTasks: a turn can fan out to sub-agents (§7.1).
	SubTasks Capability = "sub_tasks"
	// Compaction: the runtime compacts a conversation that outgrows its
	// context window.
	Compaction Capability = "compaction"
	// Resume: a prompt naming a conversation resumes it.
	Resume Capability = "resume"
	// CostPerStep: every cost of a turn reaches the stream as a
	// step_finish before its execution_complete (§25.15).
	CostPerStep Capability = "cost_per_step"
	// VerdictTool: a review turn posts its verdict through the verdict
	// tool and its raw-comment block (§8.2).
	VerdictTool Capability = "verdict_tool"
	// ReviewSubAgents: a review turn runs its review sub-agents (§26.4,
	// §26.6).
	ReviewSubAgents Capability = "review_sub_agents"
	// SentinelFixRestriction: a sentinel fix edits only test and doc
	// paths (§17.2).
	SentinelFixRestriction Capability = "sentinel_fix_restriction"
	// Skills: the runtime loads the skills a session delivers (§46.2).
	Skills Capability = "skills"
	// DecisionTrace: each model step of a turn records what was in its
	// context and the decision it took (§52.1). It observes and requires
	// nothing of a turn: Needs never asks for it, so a runtime that does
	// not declare it runs every turn, recording no manifest.
	DecisionTrace Capability = "decision_trace"
)

// AllCapabilities is every capability, sorted.
var AllCapabilities = []Capability{
	Compaction, CostPerStep, DecisionTrace, PlanMode, Resume, ReviewSubAgents,
	SentinelFixRestriction, Skills, SubTasks, VerdictTool,
}

// Capabilities is one runtime's declaration: the capabilities it allows,
// sorted, and for each model provider it can run the credential kinds it
// accepts. A provider absent from Providers is one the runtime cannot run;
// the map is a fact about the runtime, never a model allowlist. More facts
// about the runtime say how CheckModel reads a model's provider, the
// credential it runs on, and its catalogue.
type Capabilities struct {
	Allow     []Capability
	Providers map[providercredential.Provider][]providercredential.Kind
	// CredentialOf maps a model provider outside Narvi's credential table
	// that the runtime runs on the credential of a provider in it to that
	// provider (CredentialProvider): pi's openai-codex, a linked ChatGPT
	// account's models, run on the session's openai credential. Providers
	// holds the kinds the runtime accepts for such a provider under the
	// model's own provider, so pi takes openai by key and openai-codex by
	// the ChatGPT link alone.
	CredentialOf map[providercredential.Provider]providercredential.Provider
	// NotDelivered names, for a provider the runtime declares, the
	// credential it runs on when that credential does not reach the
	// runtime yet: CheckModel refuses the provider's models
	// RefusalCredentialNotDelivered, naming it. pi's openai-codex runs on
	// the ChatGPT link, which the sandbox agent does not write into pi's
	// auth file yet; the entry goes when it does.
	NotDelivered map[providercredential.Provider]string
	// OpenProviders: the runtime may run a model of a provider outside
	// Narvi's credential table (providercredential.AllProviders), on a key
	// Narvi does not deliver -- OpenCode, whose environment holds the
	// sandbox secrets too.
	OpenProviders bool
	// ClosedCatalogue: the runtime refuses a model its own catalogue does
	// not list -- pi, whose set_model refuses a model it does not know.
	ClosedCatalogue bool
}

// Allows reports whether c is declared.
func (c Capabilities) Allows(capability Capability) bool {
	_, found := slices.BinarySearch(c.Allow, capability)
	return found
}

// Accepts reports whether the runtime can run provider with a credential
// of kind.
func (c Capabilities) Accepts(provider providercredential.Provider, kind providercredential.Kind) bool {
	return slices.Contains(c.Providers[provider], kind)
}

// apiKeyOnly is every provider of Narvi's credential table, run with an
// API key alone.
func apiKeyOnly() map[providercredential.Provider][]providercredential.Kind {
	return map[providercredential.Provider][]providercredential.Kind{
		providercredential.ProviderAnthropic: {providercredential.KindAPIKey},
		providercredential.ProviderGoogle:    {providercredential.KindAPIKey},
		providercredential.ProviderOpenAI:    {providercredential.KindAPIKey},
	}
}

// declared is the table. OpenCode declares everything but skills, accepts
// the ChatGPT link (§29) for openai, and runs providers outside the table
// on keys from sandbox secrets. pi declares what its adapter
// implements so far, accepts API keys for the three providers, and the
// ChatGPT link for openai-codex alone, the models pi-ai serves a linked
// ChatGPT account, read from the session's openai credential
// (docs/DECISIONS.md): a model id is never rewritten from one to the
// other. The link does not reach pi yet, so openai-codex is declared not
// delivered and its models are refused, naming why. sub_tasks is narvi_task's sub-agents, each within its turn's
// mode; sentinel_fix_restriction is Narvi's extension's path check on a
// sentinel fix's edit and write, its sub-agents' included; skills joins
// once a session loads skills (§46.2), and the review capabilities come
// from the review engine's passes on pi, never from this adapter.
// decision_trace is pi's alone: Narvi's extension and pi's adapter record
// each step's manifest (§52.2), and OpenCode, inside whose process Narvi
// has no code, never declares it. pi's catalogue is closed: it runs only
// the models it lists.
func declared() map[Name]Capabilities {
	openCodeProviders := apiKeyOnly()
	openCodeProviders[providercredential.ProviderOpenAI] = []providercredential.Kind{providercredential.KindAPIKey, providercredential.KindOAuth}
	piProviders := apiKeyOnly()
	piProviders[ProviderOpenAICodex] = []providercredential.Kind{providercredential.KindOAuth}
	return map[Name]Capabilities{
		OpenCode: {
			Allow:         sorted(Compaction, CostPerStep, PlanMode, Resume, ReviewSubAgents, SentinelFixRestriction, SubTasks, VerdictTool),
			Providers:     openCodeProviders,
			OpenProviders: true,
		},
		Pi: {
			Allow:           sorted(Compaction, CostPerStep, DecisionTrace, PlanMode, Resume, SentinelFixRestriction, SubTasks),
			Providers:       piProviders,
			CredentialOf:    map[providercredential.Provider]providercredential.Provider{ProviderOpenAICodex: providercredential.ProviderOpenAI},
			NotDelivered:    map[providercredential.Provider]string{ProviderOpenAICodex: "the ChatGPT link"},
			ClosedCatalogue: true,
		},
	}
}

func sorted(c ...Capability) []Capability {
	slices.Sort(c)
	return slices.Compact(c)
}

// Declared returns name's declaration, a fresh copy, and false for a
// runtime this release does not know.
func Declared(name Name) (Capabilities, bool) {
	c, ok := declared()[name]
	if !ok {
		return Capabilities{}, false
	}
	return c.clone(), true
}

// clone is a copy of c that shares no slice or map with it.
func (c Capabilities) clone() Capabilities {
	out := c
	out.Allow = slices.Clone(c.Allow)
	if c.Providers != nil {
		out.Providers = make(map[providercredential.Provider][]providercredential.Kind, len(c.Providers))
		for p, kinds := range c.Providers {
			out.Providers[p] = slices.Clone(kinds)
		}
	}
	out.CredentialOf = maps.Clone(c.CredentialOf)
	out.NotDelivered = maps.Clone(c.NotDelivered)
	return out
}

// Known reports whether name is a runtime this release knows.
func Known(name Name) bool {
	_, ok := declared()[name]
	return ok
}

// TurnFacts is what Needs reads of a turn and its session.
type TurnFacts struct {
	// PlanMode is the turn's plan-mode toggle.
	PlanMode bool
	// SentinelFix is a sentinel auto-fix child session's turn (§17.2).
	SentinelFix bool
	// Review is a review or composition-review session's turn.
	Review bool
	// Skills is a turn of a session that loads at least one skill.
	Skills bool
}

// baseline is what every turn needs.
var baseline = []Capability{Compaction, CostPerStep, Resume}

// Needs returns what a turn needs from its runtime, sorted: the baseline
// every turn needs, plus plan_mode for a plan-mode turn,
// sentinel_fix_restriction for a sentinel fix, the verdict tool, the
// review sub-agents and sub-tasks for a review, and skills for a session
// that loads one.
func Needs(t TurnFacts) []Capability {
	need := slices.Clone(baseline)
	if t.PlanMode {
		need = append(need, PlanMode)
	}
	if t.SentinelFix {
		need = append(need, SentinelFixRestriction)
	}
	if t.Review {
		need = append(need, VerdictTool, ReviewSubAgents, SubTasks)
	}
	if t.Skills {
		need = append(need, Skills)
	}
	return sorted(need...)
}

// Missing returns what need holds that have does not declare, sorted.
func Missing(need []Capability, have Capabilities) []Capability {
	var missing []Capability
	for _, c := range need {
		if !have.Allows(c) {
			missing = append(missing, c)
		}
	}
	return sorted(missing...)
}

// RefusalMessage is the reason a turn refused for a missing capability
// carries, at dispatch and in the sandbox alike: it names the runtime and
// the first missing capability.
func RefusalMessage(name Name, missing []Capability) string {
	if len(missing) == 0 {
		return ""
	}
	return "this session's runtime `" + string(name) + "` does not declare `" + string(missing[0]) + "`"
}

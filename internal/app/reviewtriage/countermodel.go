package reviewtriage

import (
	"sort"
	"strings"

	"github.com/narvidev/narvi/internal/domain/providercredential"
	"github.com/narvidev/narvi/internal/domain/review"
)

// counterReviewerProviderPreference is the fixed, deterministic order
// ResolveCounterReviewerModel walks the candidates in when picking the
// counter-reviewer sub-task's own opposing-model-family override (§26.4:
// "family opposed to the PR's authoring model... via the engine's own
// per-sub-agent model selection, using §25.1's credential injection +
// §8.8's model catalog"). Exactly the three providers §25.1 wires
// credential injection for (providercredential.AllProviders): a provider
// Narvi delivers no credential for is never a candidate, since nothing
// says the session can run it.
var counterReviewerProviderPreference = []providercredential.Provider{
	providercredential.ProviderAnthropic,
	providercredential.ProviderOpenAI,
	providercredential.ProviderGoogle,
}

// ResolveCounterReviewerModel picks the counter-reviewer sub-task's own
// opposing-model-family override (§26.4) -- the "provider/model" string
// the session's runtime pins that ONE sub-task to (for OpenCode,
// internal/adapters/outbound/opencode.MergeReviewSubAgentsConfig writes it
// into the counter-reviewer custom agent's "model" field) -- among
// candidates, and says what came of it (technical plan §45.2,
// docs/DECISIONS.md decision 19):
//
//   - ("", "") when authoringModel is empty or has no "provider/model"
//     shape (no "/", or a blank provider before it). That is the COMMON
//     case, not a degraded one: opposition is only meaningful for a
//     Narvi-authored PR with a KNOWN authoring model (provenance.
//     NarviAuthored, session.build_model_id); most PRs are human-authored,
//     with nothing to oppose, and nothing is recorded.
//   - (model, review.CounterReviewPinOpposed) when a candidate of a
//     provider other than the authoring model's was pinned. An authoring
//     provider outside the three never excludes any of them, so any
//     candidate opposes it.
//   - ("", review.CounterReviewPinSameFamily) when the authoring model is
//     known but no candidate of another provider is left: the
//     counter-reviewer then runs on the review's own model, which the
//     posted deep review says (§45.2 forbids a silent degradation).
//
// candidates holds only models the session's runtime runs with the
// credentials the session resolves (NewCounterCandidates): a provider the
// runtime does not declare, one with no resolved credential, or one whose
// resolved credential is of a kind the runtime does not accept is absent.
// Pinning a provider the sandbox cannot authenticate to would not fail
// here; it would surface later as an opaque auth failure inside the
// sandbox, far from this decision. No pin, and the counter-reviewer
// inherits the review's own already-running model, is always the safe
// fallback over a blind pin.
//
// "tier from depth (§26.3)": this is only ever called for a review
// session, whose counter-review runs on the deep path only (§26.9), so
// there is one tier to pick from. Within the opposing provider's own
// models, a Reasoning-capable model is preferred -- the closest proxy the
// catalogues expose to "frontier tier" -- falling back to every model of
// that provider when none is marked Reasoning; pickReasoningOrFirst then
// ranks that pool (rankCounterReviewerCandidates), never alphabetically:
// an alphabetically-first model name has no relationship to capability
// (OpenCode's catalogue's "gpt-5.3-codex-spark", a narrow 128k-context
// coding variant, sorts before "gpt-5.4"'s 1.05M-context general model
// purely because '3' precedes '4').
func ResolveCounterReviewerModel(authoringModel string, candidates CounterCandidates) (string, review.CounterReviewPin) {
	authoringProvider, _, ok := strings.Cut(authoringModel, "/")
	authoringProvider = strings.ToLower(strings.TrimSpace(authoringProvider))
	if !ok || authoringProvider == "" {
		return "", ""
	}

	for _, provider := range counterReviewerProviderPreference {
		if string(provider) == authoringProvider {
			continue
		}
		if modelID, ok := pickReasoningOrFirst(candidates[provider]); ok {
			return string(provider) + "/" + modelID, review.CounterReviewPinOpposed
		}
	}
	return "", review.CounterReviewPinSameFamily
}

// pickReasoningOrFirst returns the counter-reviewer's own single best
// candidate model ID from models (a Reasoning-capable model preferred,
// falling back to every model in the list when none is Reasoning-capable
// -- ResolveCounterReviewerModel's own doc comment on why), then, within
// that pool, ranks by rankCounterReviewerCandidates. Always deterministic,
// never dependent on models' own input order. It sorts a copy, so the
// caller's slice is never reordered.
func pickReasoningOrFirst(models []Candidate) (string, bool) {
	if len(models) == 0 {
		return "", false
	}

	pool := make([]Candidate, 0, len(models))
	for _, m := range models {
		if m.Reasoning {
			pool = append(pool, m)
		}
	}
	if len(pool) == 0 {
		pool = append(pool, models...)
	}

	sort.Slice(pool, func(i, j int) bool {
		return rankCounterReviewerCandidates(pool[i], pool[j])
	})
	return pool[0].ID, true
}

// rankCounterReviewerCandidates reports whether a ranks strictly ahead of
// b as a counter-reviewer candidate (pickReasoningOrFirst's own doc
// comment): a larger ContextWindow first -- the catalogues' next-closest
// proxy to "frontier tier" after Reasoning capability itself -- then a
// higher output price as the tie-break (a flagship model is priced at the
// top of its provider's tiers, unlike a cheap mini/lite/flash variant that
// shares its context window). A model its catalogue prices as null (pi's
// lists some) ranks below any priced one: an unknown price says nothing
// about the tier. Model ID ascending is the LAST-resort tie-break, so two
// candidates that share both still resolve to one deterministic winner.
func rankCounterReviewerCandidates(a, b Candidate) bool {
	if a.ContextWindow != b.ContextWindow {
		return a.ContextWindow > b.ContextWindow
	}
	switch {
	case a.OutputPrice != nil && b.OutputPrice == nil:
		return true
	case a.OutputPrice == nil && b.OutputPrice != nil:
		return false
	case a.OutputPrice != nil && *a.OutputPrice != *b.OutputPrice:
		return *a.OutputPrice > *b.OutputPrice
	}
	return a.ID < b.ID
}

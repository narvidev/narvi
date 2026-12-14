package reviewtriage

import (
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
)

// Candidate is one model the counter-reviewer may be pinned to, as its
// runtime's catalogue describes it: what ResolveCounterReviewerModel ranks
// on. OutputPrice is nil when the catalogue prices the model as null (pi's
// generated catalogue does, for some models); such a model ranks below any
// priced one.
type Candidate struct {
	ID            string
	Reasoning     bool
	ContextWindow int
	OutputPrice   *float64
}

// CounterCandidates is, per provider, the models a review session's
// counter-reviewer may be pinned to: its runtime's catalogue, kept only for
// the providers the runtime runs with the credential the session resolves
// (NewCounterCandidates). ResolveCounterReviewerModel's one input besides
// the authoring model.
type CounterCandidates map[providercredential.Provider][]Candidate

// RuntimeCatalogue is name's model catalogue as counter-reviewer
// candidates, per provider: OpenCode's (modelcatalog.Catalog), whose
// prices are never null, or pi's generated one (modelcatalog.PiCatalog),
// where a model priced as null has no OutputPrice. A runtime this release
// does not know has none. Every slice is fresh: the caller may keep or
// change it.
func RuntimeCatalogue(name agentruntime.Name) map[providercredential.Provider][]Candidate {
	out := map[providercredential.Provider][]Candidate{}
	switch name {
	case agentruntime.OpenCode:
		for _, p := range modelcatalog.Catalog() {
			for _, m := range p.Models {
				price := m.Cost.Output
				out[providercredential.Provider(p.ID)] = append(out[providercredential.Provider(p.ID)], Candidate{
					ID: m.ID, Reasoning: m.Reasoning, ContextWindow: m.ContextWindow, OutputPrice: &price,
				})
			}
		}
	case agentruntime.Pi:
		for _, p := range modelcatalog.PiCatalog().Providers {
			for _, m := range p.Models {
				c := Candidate{ID: m.ID, Reasoning: m.Reasoning, ContextWindow: m.ContextWindow}
				if m.Cost != nil {
					price := m.Cost.Output
					c.OutputPrice = &price
				}
				out[providercredential.Provider(p.ID)] = append(out[providercredential.Provider(p.ID)], c)
			}
		}
	}
	return out
}

// NewCounterCandidates keeps, of catalogue (RuntimeCatalogue's shape), the
// providers the session's runtime can pin the counter-reviewer to: those
// it declares (have.Providers) whose credential the session resolves --
// resolved, credentialscope.Scope.Providers' first result, the winner the
// sandbox's credential delivery picks (docs/DECISIONS.md decision 4) -- is
// of a kind it accepts for that provider. A provider with no resolved
// credential is dropped, never guessed at: §25.1's injection is
// configured per session, and a pin the sandbox cannot authenticate to
// fails late and opaquely. On OpenCode this keeps the providers the
// session resolves a credential for, as before the runtime was read, for
// every kind its table accepts: an API key for each provider, OAuth for
// openai alone (the ChatGPT link, agentruntime.Declared). An OAuth winner
// for anthropic or google, which the schema allows (migrations/000062)
// though only the ChatGPT link writes an OAuth credential today, for
// openai, is dropped where the resolver before it pinned it. On pi, a
// provider whose winner is an OAuth credential is dropped, since pi is
// handed API keys only (cmd/sandbox-agent/piruntime.go), even when a key
// exists below the winner.
func NewCounterCandidates(catalogue map[providercredential.Provider][]Candidate, have agentruntime.Capabilities, resolved map[providercredential.Provider]providercredential.Kind) CounterCandidates {
	out := CounterCandidates{}
	for provider, models := range catalogue {
		kind, ok := resolved[provider]
		if !ok || !have.Accepts(provider, kind) {
			continue
		}
		out[provider] = append([]Candidate(nil), models...)
	}
	return out
}

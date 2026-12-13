package agentruntime

import (
	"slices"
	"strings"

	"github.com/narvidev/narvi/internal/domain/providercredential"
)

// ModelRefusalReason names why CheckModel refuses a model.
type ModelRefusalReason string

// The reasons a runtime cannot run a model (technical plan §45.3,
// docs/DECISIONS.md).
const (
	// RefusalNotInCatalogue: the runtime's catalogue is closed and does
	// not list the model.
	RefusalNotInCatalogue ModelRefusalReason = "not_in_catalogue"
	// RefusalProviderNotRun: the runtime does not run the model's
	// provider.
	RefusalProviderNotRun ModelRefusalReason = "provider_not_run"
	// RefusalCredentialKind: the credential the session resolves for the
	// model's provider is of a kind the runtime does not accept for it.
	RefusalCredentialKind ModelRefusalReason = "credential_kind"
)

// ModelFacts is what CheckModel reads of a turn's effective model.
type ModelFacts struct {
	// Model is the "provider/model" the turn runs on: its own, or the
	// runtime's default model the control plane knows (Offer.
	// EffectiveModel). "" when the turn names none and the runtime picks
	// its own.
	Model string
	// Listed is whether the runtime's catalogue lists Model. Read only for
	// a runtime whose catalogue is closed.
	Listed bool
	// ResolvedKind is the kind of the credential the session's resolution
	// picks for Model's provider; "" when none resolves, or when it was not
	// read because the runtime accepts every kind for that provider
	// (KindsMatter).
	ResolvedKind providercredential.Kind
}

// ModelRefusal is why a runtime cannot run a model: the reason, the model,
// its provider as the model names it, and for RefusalCredentialKind the
// kind the session resolves.
type ModelRefusal struct {
	Reason   ModelRefusalReason
	Model    string
	Provider providercredential.Provider
	Kind     providercredential.Kind
}

// CheckModel is the one check of a turn's effective model against the
// runtime that runs it, have its declaration. Its arms, in order:
//
//  1. a turn with no model known here passes: the runtime picks its own;
//  2. a closed catalogue that does not list the model refuses
//     RefusalNotInCatalogue;
//  3. a provider outside Narvi's credential table passes on a runtime
//     with open providers and is refused RefusalProviderNotRun otherwise;
//  4. a provider the runtime does not declare is refused
//     RefusalProviderNotRun;
//  5. a resolved credential of a kind the runtime does not accept for
//     that provider is refused RefusalCredentialKind;
//  6. anything else passes. No resolved credential is not this check's
//     business: a runtime may hold a key Narvi does not deliver.
func CheckModel(have Capabilities, f ModelFacts) (ModelRefusal, bool) {
	if f.Model == "" {
		return ModelRefusal{}, false
	}
	named := namedProvider(f.Model)
	if have.ClosedCatalogue && !f.Listed {
		return ModelRefusal{Reason: RefusalNotInCatalogue, Model: f.Model, Provider: named}, true
	}
	provider, inTable := providercredential.ModelProvider(f.Model)
	if !inTable {
		if have.OpenProviders {
			return ModelRefusal{}, false
		}
		return ModelRefusal{Reason: RefusalProviderNotRun, Model: f.Model, Provider: named}, true
	}
	kinds, declared := have.Providers[provider]
	if !declared {
		return ModelRefusal{Reason: RefusalProviderNotRun, Model: f.Model, Provider: provider}, true
	}
	if f.ResolvedKind != "" && !slices.Contains(kinds, f.ResolvedKind) {
		return ModelRefusal{Reason: RefusalCredentialKind, Model: f.Model, Provider: provider, Kind: f.ResolvedKind}, true
	}
	return ModelRefusal{}, false
}

// KindsMatter reports whether have restricts the credential kinds of
// model's provider, so the caller reads the session's resolution only when
// it can change CheckModel's answer: false for no model, for a provider
// outside Narvi's credential table or one the runtime does not declare
// (CheckModel decides those without a kind), and for a provider the
// runtime accepts every kind for.
func KindsMatter(have Capabilities, model string) bool {
	provider, ok := providercredential.ModelProvider(model)
	if !ok {
		return false
	}
	kinds, declared := have.Providers[provider]
	if !declared {
		return false
	}
	for _, k := range providercredential.AllKinds {
		if !slices.Contains(kinds, k) {
			return true
		}
	}
	return false
}

// Message is the refusal's reason as a refused turn and its session
// warning carry it: the runtime name and the model, then why (Why). have
// is the runtime's declaration, which names the kinds it accepts.
func (r ModelRefusal) Message(name Name, have Capabilities) string {
	why := r.Why(name, have)
	if why == "" {
		return ""
	}
	return "this session's runtime `" + string(name) + "` cannot run the model `" + r.Model + "`: " + why
}

// Why is the refusal's reason alone, with neither the runtime nor the
// model it is about: what a message that names them its own way (a
// workflow step's, saved before any session picks a runtime) follows them
// with.
func (r ModelRefusal) Why(name Name, have Capabilities) string {
	switch r.Reason {
	case RefusalNotInCatalogue:
		return "its catalogue does not list it"
	case RefusalProviderNotRun:
		if r.Provider == "" {
			return "it names no provider"
		}
		return "it does not run provider `" + string(r.Provider) + "`"
	case RefusalCredentialKind:
		accepted := make([]string, 0, len(have.Providers[r.Provider]))
		for _, k := range have.Providers[r.Provider] {
			accepted = append(accepted, "`"+string(k)+"`")
		}
		return "the credential this session resolves for `" + string(r.Provider) + "` is `" + string(r.Kind) +
			"`, and `" + string(name) + "` accepts only " + strings.Join(accepted, " or ") + " for it"
	default:
		return ""
	}
}

// namedProvider is the provider model names before its "/", lower-cased
// as providercredential.ModelProvider reads it, whether or not Narvi's
// table knows it; "" when it names none.
func namedProvider(model string) providercredential.Provider {
	name, _, ok := strings.Cut(strings.TrimSpace(model), "/")
	if !ok {
		return ""
	}
	return providercredential.Provider(strings.ToLower(strings.TrimSpace(name)))
}

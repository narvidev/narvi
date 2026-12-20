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
	// RefusalModelInactive: the runtime's catalogue is closed and does not
	// list the model, which was added in Settings and is not active, or
	// cannot reach the sandbox that would run it (technical plan §45.3).
	RefusalModelInactive ModelRefusalReason = "model_inactive"
	// RefusalCredentialNotDelivered: the runtime declares the model's
	// provider, and the credential it runs that provider on does not
	// reach it yet (Capabilities.NotDelivered).
	RefusalCredentialNotDelivered ModelRefusalReason = "credential_not_delivered"
	// RefusalEffortNotServed: the runtime's catalogue is closed, and the
	// effort the turn names is not one the model serves, nor an OpenCode
	// name for one it serves (ResolveEffort).
	RefusalEffortNotServed ModelRefusalReason = "effort_not_served"
)

// SandboxPredatesAddedModels is AddedFacts.Inactive for a model added in
// Settings that is active, refused because the sandbox the turn would run
// in runs an agent that does not declare models added in Settings to its
// runtime (ready.capabilities.modelsFile): the session's next sandbox can
// run it.
const SandboxPredatesAddedModels = "sandbox_predates_added_models"

// AddedFacts is what CheckModel reads of a model added in Settings, beside
// a closed catalogue that does not list it (technical plan §45.3).
type AddedFacts struct {
	// Active is whether it may serve here: active at this binary's pin
	// (addedmodel.Status), and declared to a sandbox that can run it.
	Active bool
	// Inactive is why it may not when Active is false: addedmodel.Status's
	// reason, or SandboxPredatesAddedModels. An open list.
	Inactive string
}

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
	// picks for the provider Model runs on (CredentialProvider); "" when
	// none resolves, or when it was not read because the runtime accepts
	// every kind for Model's provider (KindsMatter).
	ResolvedKind providercredential.Kind
	// Linked is Model under a provider the runtime runs on another kind of
	// the same credential (Capabilities.CredentialOf), where the runtime's
	// catalogue lists it: openai-codex/<id> for openai/<id> on pi; ""
	// otherwise (modelcatalog.Resolver). Read only by a refusal of the
	// resolved kind, which names it when the runtime accepts that kind for
	// Linked's provider. Model is never rewritten to it.
	Linked string
	// Added is Model as a model added in Settings, read only when the
	// runtime's catalogue is closed and does not list it; nil when it was
	// not read or no such model exists.
	Added *AddedFacts
	// Effort is the effort the turn names; nil when it names none, which
	// is the model's default level and always served.
	Effort *string
	// Levels are the levels the runtime serves for Model, in its
	// catalogue's order (modelcatalog.Resolver: a generated model's
	// variants, an active model added in Settings' kept efforts). Read
	// only for a runtime whose catalogue is closed.
	Levels []string
}

// ModelRefusal is why a runtime cannot run a model: the reason, the model,
// its provider as the model names it, for RefusalCredentialKind the kind
// the session resolves and the model the runtime runs on that kind
// instead, if any (ModelFacts.Linked), for RefusalModelInactive why the
// model added in Settings may not serve (AddedFacts.Inactive), and for
// RefusalEffortNotServed the effort and the levels the model serves.
type ModelRefusal struct {
	Reason   ModelRefusalReason
	Model    string
	Provider providercredential.Provider
	Kind     providercredential.Kind
	Instead  string
	Inactive string
	Effort   *EffortRefusal
}

// CheckModel is the one check of a turn's effective model against the
// runtime that runs it, have its declaration. Its arms, in order:
//
//  1. a turn with no model known here passes: the runtime picks its own;
//  2. a closed catalogue that does not list the model refuses it: a model
//     added in Settings that is not active (Added) RefusalModelInactive,
//     naming why; one that is active goes on to the arms below; any other
//     RefusalNotInCatalogue;
//  3. a provider outside Narvi's credential table goes on to the arms
//     below when the runtime runs it on a table provider's credential
//     (Capabilities.CredentialOf), passes on a runtime with open
//     providers, and is refused RefusalProviderNotRun otherwise;
//  4. a provider the runtime does not declare is refused
//     RefusalProviderNotRun;
//  5. a provider whose credential does not reach the runtime yet
//     (Capabilities.NotDelivered) is refused
//     RefusalCredentialNotDelivered, whatever the session resolves, so
//     the answer never depends on whether the kind was read;
//  6. a resolved credential of a kind the runtime does not accept for the
//     model's provider is refused RefusalCredentialKind, naming Linked
//     when the runtime accepts that kind for Linked's provider;
//  7. on a closed catalogue, an effort the model does not serve
//     (ResolveEffort over Levels) is refused RefusalEffortNotServed; no
//     effort is the model's default level, always served, and an open
//     catalogue's runtime reads its own effort names;
//  8. anything else passes. No resolved credential is not this check's
//     business: a runtime may hold a key Narvi does not deliver.
func CheckModel(have Capabilities, f ModelFacts) (ModelRefusal, bool) {
	if f.Model == "" {
		return ModelRefusal{}, false
	}
	named := namedProvider(f.Model)
	if have.ClosedCatalogue && !f.Listed {
		switch {
		case f.Added == nil:
			return ModelRefusal{Reason: RefusalNotInCatalogue, Model: f.Model, Provider: named}, true
		case !f.Added.Active:
			return ModelRefusal{Reason: RefusalModelInactive, Model: f.Model, Provider: named, Inactive: f.Added.Inactive}, true
		}
	}
	provider, inTable := providercredential.ModelProvider(f.Model)
	if !inTable {
		_, linked := have.CredentialOf[named]
		switch {
		case linked:
			provider = named
		case have.OpenProviders:
			return ModelRefusal{}, false
		default:
			return ModelRefusal{Reason: RefusalProviderNotRun, Model: f.Model, Provider: named}, true
		}
	}
	kinds, declared := have.Providers[provider]
	if !declared {
		return ModelRefusal{Reason: RefusalProviderNotRun, Model: f.Model, Provider: provider}, true
	}
	if _, undelivered := have.NotDelivered[provider]; undelivered {
		return ModelRefusal{Reason: RefusalCredentialNotDelivered, Model: f.Model, Provider: provider}, true
	}
	if f.ResolvedKind != "" && !slices.Contains(kinds, f.ResolvedKind) {
		refusal := ModelRefusal{Reason: RefusalCredentialKind, Model: f.Model, Provider: provider, Kind: f.ResolvedKind}
		if instead := namedProvider(f.Linked); instead != "" && have.CredentialOf[instead] == provider && have.Accepts(instead, f.ResolvedKind) {
			refusal.Instead = f.Linked
		}
		return refusal, true
	}
	if have.ClosedCatalogue && f.Effort != nil {
		if _, effort, refused := ResolveEffort(f.Model, f.Levels, f.Effort, ""); refused {
			return ModelRefusal{Reason: RefusalEffortNotServed, Model: f.Model, Provider: provider, Effort: &effort}, true
		}
	}
	return ModelRefusal{}, false
}

// CredentialProvider is the provider of Narvi's credential table whose
// credential, as the session resolves it, a turn on model runs on, on the
// runtime have declares: the provider model names when the table holds
// it, or the one have.CredentialOf maps it to (openai for pi's
// openai-codex). False for any other model: the session resolves no
// credential for it.
func CredentialProvider(have Capabilities, model string) (providercredential.Provider, bool) {
	if provider, ok := providercredential.ModelProvider(model); ok {
		return provider, true
	}
	provider, ok := have.CredentialOf[namedProvider(model)]
	return provider, ok
}

// KindsMatter reports whether have restricts the credential kinds of
// model's provider, so the caller reads the session's resolution (for
// CredentialProvider's provider) only when it can change CheckModel's
// answer: false for no model, for a provider outside Narvi's credential
// table the runtime does not run on one in it (CredentialOf) or one the
// runtime does not declare (CheckModel decides those without a kind), and
// for a provider the runtime accepts every kind for.
func KindsMatter(have Capabilities, model string) bool {
	provider, ok := providercredential.ModelProvider(model)
	if !ok {
		provider = namedProvider(model)
		if _, linked := have.CredentialOf[provider]; !linked {
			return false
		}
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
	case RefusalModelInactive:
		if r.Inactive == SandboxPredatesAddedModels {
			return "it was added in Settings, and this session's sandbox predates models added in Settings: the session's next sandbox can run it"
		}
		if r.Inactive == "" {
			return "it was added in Settings and is not active"
		}
		return "it was added in Settings and is not active: " + r.Inactive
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
		if credential, linked := have.CredentialOf[r.Provider]; linked {
			return "`" + string(r.Provider) + "` runs on the credential this session resolves for `" + string(credential) + "`, which is `" +
				string(r.Kind) + "`, and `" + string(name) + "` accepts only " + strings.Join(accepted, " or ") + " for `" + string(r.Provider) + "`"
		}
		why := "the credential this session resolves for `" + string(r.Provider) + "` is `" + string(r.Kind) +
			"`, and `" + string(name) + "` accepts only " + strings.Join(accepted, " or ") + " for it"
		if r.Instead != "" {
			why += "; on that credential `" + string(name) + "` runs this model as `" + r.Instead + "`"
		}
		return why
	case RefusalCredentialNotDelivered:
		credential := have.NotDelivered[r.Provider]
		if credential == "" {
			credential = "a credential"
		}
		return "`" + string(r.Provider) + "` runs on " + credential + ", which does not reach `" + string(name) + "` yet"
	case RefusalEffortNotServed:
		if r.Effort == nil {
			return "it does not serve the effort asked for"
		}
		return r.Effort.Why()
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

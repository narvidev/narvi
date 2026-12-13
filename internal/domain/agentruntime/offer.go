package agentruntime

import (
	"errors"
	"fmt"
	"slices"
)

// ErrUnknownRuntime is a runtime name this release does not know.
var ErrUnknownRuntime = errors.New("agentruntime: not a runtime this release knows")

// ErrRuntimeNotOffered is a runtime this release knows that the deployment
// does not offer: pi while no pi default model is configured.
var ErrRuntimeNotOffered = errors.New("agentruntime: a runtime this deployment does not offer")

// Offered is one runtime a deployment offers: its declaration, and the
// default model the control plane knows for it, the one a turn naming no
// model runs on; "" when the runtime picks its own (OpenCode).
type Offered struct {
	Capabilities Capabilities
	DefaultModel string
}

// Offer is the runtimes a deployment offers and its default runtime
// (technical plan §45.3): built once from the configuration
// (platform.Config.RuntimeOffer) and handed to everything that resolves a
// session's runtime or reads its declaration. The zero Offer offers
// nothing.
type Offer struct {
	def     Name
	offered map[Name]Offered
}

// NewOffer builds an Offer of offered, whose default is def. Every offered
// runtime must be one this release knows, and def must be offered.
func NewOffer(def Name, offered map[Name]Offered) (Offer, error) {
	out := Offer{def: def, offered: make(map[Name]Offered, len(offered))}
	for name, o := range offered {
		if !Known(name) {
			return Offer{}, fmt.Errorf("%w: %q", ErrUnknownRuntime, name)
		}
		out.offered[name] = Offered{Capabilities: o.Capabilities.clone(), DefaultModel: o.DefaultModel}
	}
	if _, ok := out.offered[def]; !ok {
		return Offer{}, fmt.Errorf("%w: the default runtime %q", ErrRuntimeNotOffered, def)
	}
	return out, nil
}

// Default is the runtime a session naming none runs on.
func (o Offer) Default() Name { return o.def }

// Resolve is the runtime a request naming requested runs on: the default
// when it names none, requested when the deployment offers it;
// ErrUnknownRuntime for a name this release does not know, and
// ErrRuntimeNotOffered for one the deployment does not offer.
func (o Offer) Resolve(requested Name) (Name, error) {
	if requested == "" {
		requested = o.def
	}
	if !Known(requested) {
		return "", fmt.Errorf("%w: %q", ErrUnknownRuntime, requested)
	}
	if _, ok := o.offered[requested]; !ok {
		return "", fmt.Errorf("%w: %q", ErrRuntimeNotOffered, requested)
	}
	return requested, nil
}

// Offered is every runtime the deployment offers, sorted by name: what a
// check that holds when any offered runtime can serve it (a workflow
// step's model, saved before any session picks a runtime) ranges over.
func (o Offer) Offered() []Name {
	names := make([]Name, 0, len(o.offered))
	for name := range o.offered {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// Lookup returns what the deployment offers of n, a copy, and false when
// it does not offer n.
func (o Offer) Lookup(n Name) (Offered, bool) {
	offered, ok := o.offered[n]
	if !ok {
		return Offered{}, false
	}
	return Offered{Capabilities: offered.Capabilities.clone(), DefaultModel: offered.DefaultModel}, true
}

// EffectiveModel is the model a turn of a session on n runs on, as far as
// the control plane knows: turnModel when the turn names one, otherwise
// n's default model ("" when n picks its own, or is not offered).
func (o Offer) EffectiveModel(n Name, turnModel string) string {
	if turnModel != "" {
		return turnModel
	}
	return o.offered[n].DefaultModel
}

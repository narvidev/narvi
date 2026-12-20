package modelcatalog

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
)

// AddedReader reads, for a Resolver, the models an administrator added in
// Settings (added_models and their probes, technical plan §45.3). The
// dispatch gate reads through its transaction; the entry checks, the
// automation launch check and GET /api/models read through the pool.
type AddedReader interface {
	// AddedModel returns the model added to pi as provider/modelID, with
	// its current revision's probes that were not superseded, oldest
	// first; false when there is none.
	AddedModel(ctx context.Context, provider, modelID string) (addedmodel.Stored, bool, error)
}

// Resolver is the one place a turn's model is read against the runtime
// that runs it (agentruntime.CheckModel's facts): the runtime's catalogue
// and, for pi's closed one when it does not list the model, the model
// added in Settings under that name, judged by addedmodel.Status at this
// binary's pin. A model the generated catalogue lists is never looked up
// among the added ones, so its dispatch reads no added row; an added row
// whose id the generated catalogue lists is never read here, so it is
// never served (it reads superseded).
type Resolver struct {
	// Generated is this binary's generated catalogue (PiFloor): the floor
	// and the band's source Status reads.
	Generated addedmodel.Catalogue
	// Pin is the pi version this binary pins (piruntime.Pin): the pin a
	// model added in Settings is active at.
	Pin string
	// MaxInconclusive is AddedModelProbeMaxInconclusive (Status).
	MaxInconclusive int
}

// piFloorOnce is PiFloor, computed once per process: it changes only with
// the binary.
var piFloorOnce = sync.OnceValue(PiFloor)

// NewResolver returns the Resolver of this binary's generated catalogue at
// pin.
func NewResolver(pin string, maxInconclusive int) Resolver {
	return Resolver{Generated: piFloorOnce(), Pin: pin, MaxInconclusive: maxInconclusive}
}

// Resolution is what a Resolver answers of one model: the facts
// CheckModel reads, and, for a model added in Settings that was read, its
// row and the efforts it serves at the pin.
type Resolution struct {
	Facts agentruntime.ModelFacts
	// Added is the model added in Settings that Facts.Added was read from;
	// nil when none was read.
	Added *addedmodel.Stored
	// Efforts are the efforts Added serves at the pin, in pi's order: its
	// latest probe's kept efforts, the only ones its models-file entry
	// declares. Nil unless Facts.Added is active.
	Efforts []string
}

// Resolve reads model on runtime: Facts.Model is model, Facts.Listed the
// runtime's catalogue's answer (Lists), and, on pi when that answer is no
// and model names a provider, Facts.Added is the model added in Settings
// under that name, read through rows, active or not and why
// (addedmodel.Status at r.Pin); nil when there is none. A read that fails
// is returned, never taken as a verdict. rows is read only then.
//
// Facts.Levels are the levels pi serves for the model, the one source the
// effort check (agentruntime.CheckModel, ResolveEffort) and the model
// router read: a generated model's variants, or the efforts an active
// model added in Settings serves at the pin (Efforts); nil otherwise, and
// on a runtime whose catalogue is open.
//
// Facts.Linked is, on pi, the model under a provider pi runs on the same
// credential as model's (agentruntime.Capabilities.CredentialOf), where
// pi's catalogue lists it: openai-codex/<id> for openai/<id>, the name a
// refusal of a linked ChatGPT account's credential names; "" otherwise.
func (r Resolver) Resolve(ctx context.Context, rows AddedReader, runtime agentruntime.Name, model string) (Resolution, error) {
	out := Resolution{Facts: agentruntime.ModelFacts{Model: model, Listed: Lists(runtime, model)}}
	if model == "" || runtime != agentruntime.Pi {
		return out, nil
	}
	provider, id, ok := strings.Cut(model, "/")
	if ok {
		out.Facts.Linked = linkedListing(runtime, provider, id)
	}
	if out.Facts.Listed {
		if generated, listed := PiModelOf(provider, id); listed {
			out.Facts.Levels = generated.Variants
		}
		return out, nil
	}
	if !ok || provider == "" || id == "" {
		return out, nil
	}
	stored, found, err := rows.AddedModel(ctx, provider, id)
	if err != nil {
		return Resolution{}, fmt.Errorf("modelcatalog: read the model added in Settings as %s: %w", model, err)
	}
	if !found {
		return out, nil
	}
	efforts, active, reason := r.Serving(stored)
	out.Facts.Added = &agentruntime.AddedFacts{Active: active, Inactive: string(reason)}
	out.Added = &stored
	out.Efforts = efforts
	out.Facts.Levels = efforts
	return out, nil
}

// linkedListing is id under a provider runtime runs on provider's
// credential (agentruntime.Capabilities.CredentialOf), where runtime's
// catalogue lists it; "" when none does.
func linkedListing(runtime agentruntime.Name, provider, id string) string {
	have, _ := agentruntime.Declared(runtime)
	for _, linked := range slices.Sorted(maps.Keys(have.CredentialOf)) {
		if string(have.CredentialOf[linked]) != provider {
			continue
		}
		if model := string(linked) + "/" + id; Lists(runtime, model) {
			return model
		}
	}
	return ""
}

// Facts is Resolve's facts alone.
func (r Resolver) Facts(ctx context.Context, rows AddedReader, runtime agentruntime.Name, model string) (agentruntime.ModelFacts, error) {
	res, err := r.Resolve(ctx, rows, runtime, model)
	return res.Facts, err
}

// StatusInput is what addedmodel.Status reads of s at r.Pin.
func (r Resolver) StatusInput(s addedmodel.Stored) addedmodel.StatusInput {
	return addedmodel.StatusInput{Row: s.Row, Generated: r.Generated, Pin: r.Pin, Probes: s.Probes, MaxInconclusive: r.MaxInconclusive}
}

// Serving is addedmodel.Serving of s at r.Pin: the efforts it serves,
// whether it is active, and why not.
func (r Resolver) Serving(s addedmodel.Stored) ([]string, bool, addedmodel.Reason) {
	return addedmodel.Serving(r.StatusInput(s), s.DeclaredEfforts)
}

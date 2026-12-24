package modelrouter

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domain "github.com/narvidev/narvi/internal/domain/modelrouter"
)

// Choice is one model a version of the parameters may name now (§50.2).
type Choice struct {
	// Model is the name a version gives it, "provider/model".
	Model string
	// Name is its display name: the catalogue's, or the one an
	// administrator gave it, its id when they gave none.
	Name string
	// Added is whether it was added in Settings rather than generated.
	Added bool
	// Efforts are the efforts it serves, in pi's order. A model that serves
	// none may be a level's fallback, never its model.
	Efforts []string
	// DefaultEffort is the effort a turn on it runs at when it names none.
	DefaultEffort string
}

// AddedLister reads the models an administrator added in Settings: one by
// its name, or all of them (postgres.AddedModelStore).
type AddedLister interface {
	modelcatalog.AddedReader
	// ListStored returns every added model with its current revision's
	// probes that were not superseded, retired ones included.
	ListStored(ctx context.Context) ([]addedmodel.Stored, error)
}

// Choices returns every model a version may name now, on pi, at the
// resolver's pin, by name: each model of pi's generated catalogue and each
// model added in Settings that domain.MayBeNamed accepts from the facts
// Facts reads, no credential read. Whether a session can pick one also
// depends on its credentials, which are read when it picks (Candidates).
// The added models are read once. A read that fails is returned.
func Choices(ctx context.Context, resolver modelcatalog.Resolver, rows AddedLister) ([]Choice, error) {
	have, ok := agentruntime.Declared(agentruntime.Pi)
	if !ok {
		return nil, errors.New("modelrouter: pi declares no capabilities")
	}
	stored, err := rows.ListStored(ctx)
	if err != nil {
		return nil, fmt.Errorf("modelrouter: list the models added in Settings: %w", err)
	}
	added := make(storedRows, len(stored))
	var out []Choice
	offer := func(c Choice) error {
		f, defaultEffort, err := candidateFacts(ctx, resolver, added, have, c.Model, "")
		if err != nil {
			return err
		}
		if domain.MayBeNamed(c.Model, f) {
			c.Efforts, c.DefaultEffort = f.Efforts, defaultEffort
			out = append(out, c)
		}
		return nil
	}
	for _, s := range stored {
		model := s.Row.Provider + "/" + s.Row.ModelID
		added[model] = s
		// A row whose id the generated catalogue lists is never served: the
		// generated model is, and is offered below.
		if _, generated := modelcatalog.PiModelOf(s.Row.Provider, s.Row.ModelID); generated {
			continue
		}
		if err := offer(Choice{Model: model, Name: cmp.Or(s.Name, s.Row.ModelID), Added: true}); err != nil {
			return nil, err
		}
	}
	for _, p := range modelcatalog.PiCatalog().Providers {
		for _, m := range p.Models {
			if err := offer(Choice{Model: p.ID + "/" + m.ID, Name: m.Name}); err != nil {
				return nil, err
			}
		}
	}
	slices.SortFunc(out, func(a, b Choice) int { return cmp.Compare(a.Model, b.Model) })
	return out, nil
}

// storedRows is a modelcatalog.AddedReader over rows already read, by
// "provider/model".
type storedRows map[string]addedmodel.Stored

func (r storedRows) AddedModel(_ context.Context, provider, modelID string) (addedmodel.Stored, bool, error) {
	s, ok := r[provider+"/"+modelID]
	return s, ok, nil
}

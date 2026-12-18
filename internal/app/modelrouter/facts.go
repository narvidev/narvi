// Package modelrouter is the model router's app layer (technical plan
// §50): what internal/domain/modelrouter needs read from the catalogue and
// the runtime's declaration before a version may be saved.
package modelrouter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domain "github.com/narvidev/narvi/internal/domain/modelrouter"
)

// Facts reads, for each of models ("provider/model"), what
// domain.ValidateParameters needs of it on pi at the resolver's pin, with
// no credential read (§50.2):
//
//   - a model pi's generated catalogue lists is found and active, priced
//     when the catalogue gives it a price, and serves the catalogue's
//     levels for it;
//   - otherwise a model added in Settings under that name, read through
//     rows, is found, priced (an added model always has its prices),
//     active as addedmodel.Status reads it, and serves the efforts its
//     latest probe kept;
//   - otherwise it is found nowhere.
//
// Both levels are read through the resolver (Facts.Levels), the one
// source the dispatch gate's and the entries' effort check reads too.
//
// Refusal is the runtime's check (agentruntime.CheckModel, the arms that
// read no credential) on a model found and active. A read that fails is
// returned, never taken as a verdict.
func Facts(ctx context.Context, resolver modelcatalog.Resolver, rows modelcatalog.AddedReader, models []string) (map[string]domain.CandidateFacts, error) {
	have, ok := agentruntime.Declared(agentruntime.Pi)
	if !ok {
		return nil, errors.New("modelrouter: pi declares no capabilities")
	}
	out := make(map[string]domain.CandidateFacts, len(models))
	for _, model := range models {
		res, err := resolver.Resolve(ctx, rows, agentruntime.Pi, model)
		if err != nil {
			return nil, fmt.Errorf("modelrouter: read %s: %w", model, err)
		}
		var f domain.CandidateFacts
		provider, id, _ := strings.Cut(model, "/")
		if generated, listed := modelcatalog.PiModelOf(provider, id); listed {
			f = domain.CandidateFacts{Found: true, Active: true, Priced: generated.Cost != nil, Efforts: res.Facts.Levels}
		} else if res.Facts.Added != nil {
			f = domain.CandidateFacts{Found: true, Active: res.Facts.Added.Active, Inactive: res.Facts.Added.Inactive, Priced: true, Efforts: res.Facts.Levels}
		}
		if f.Found && f.Active {
			if refusal, refused := agentruntime.CheckModel(have, res.Facts); refused {
				f.Refusal = refusal.Why(agentruntime.Pi, have)
			}
		}
		out[model] = f
	}
	return out, nil
}

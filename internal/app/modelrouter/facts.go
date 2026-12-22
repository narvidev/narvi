// Package modelrouter is the model router's app layer (technical plan
// §50): what internal/domain/modelrouter needs read from the catalogue,
// the runtime's declaration and a session's credentials, and the rating
// call through the control plane's model port.
package modelrouter

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	domain "github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/domain/providercredential"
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
		f, _, err := candidateFacts(ctx, resolver, rows, have, model, "")
		if err != nil {
			return nil, err
		}
		out[model] = f
	}
	return out, nil
}

// CredentialFacts is what the router knows of a session's provider
// credentials when it picks (§50.5): for each provider its resolution
// reaches, the kind of the credential it resolves to, and whether that
// credential is a person's own.
type CredentialFacts struct {
	Kinds    map[providercredential.Provider]providercredential.Kind
	Personal map[providercredential.Provider]bool
}

// PersonalFor reports whether model's provider resolves a person's own
// credential for the session.
func (c CredentialFacts) PersonalFor(model string) bool {
	provider, ok := providercredential.ModelProvider(model)
	return ok && c.Personal[provider]
}

// Candidates reads, for each of models, whether the router may pick it
// for a session now (§50.5, S9): found, active and priced at the
// resolver's pin; passing every arm of the runtime's model check with the
// kind of the credential the session resolves for its provider; a
// credential resolved for that provider at all, or the turn would fail in
// the sandbox; and that credential not a person's own. Efforts and
// DefaultEffort are what the model serves. A read that fails is returned.
func Candidates(ctx context.Context, resolver modelcatalog.Resolver, rows modelcatalog.AddedReader, creds CredentialFacts, models []string) (map[string]domain.Candidate, error) {
	have, ok := agentruntime.Declared(agentruntime.Pi)
	if !ok {
		return nil, errors.New("modelrouter: pi declares no capabilities")
	}
	out := make(map[string]domain.Candidate, len(models))
	for _, model := range models {
		var kind providercredential.Kind
		if provider, ok := providercredential.ModelProvider(model); ok {
			kind = creds.Kinds[provider]
		}
		credentialed := kind != ""
		f, defaultEffort, err := candidateFacts(ctx, resolver, rows, have, model, kind)
		if err != nil {
			return nil, err
		}
		out[model] = domain.Candidate{
			Eligible:      f.Found && f.Active && f.Priced && f.Refusal == "" && credentialed && !creds.PersonalFor(model),
			Efforts:       f.Efforts,
			DefaultEffort: defaultEffort,
		}
	}
	return out, nil
}

// ReplayCandidates reads, for each of models, whether a replay of a
// version over recorded sessions may pick it (§50.6): found, active and
// priced at the resolver's pin, and, as Candidates requires of a session's
// pick, a credential that is not a person's own served for its provider,
// of a kind passing every arm of the runtime's model check. served is the
// kinds each provider's non-personal credentials are stored as, at any
// scope (postgres.ProviderCredentialStore.ServedNonPersonalKinds). A
// replay is a readout, never a session's decision: it reads no session's
// resolution and no person's own credential, and does not depend on who
// asks, so a model some session's repository, environment or the global
// scope could reach is eligible. Efforts and DefaultEffort are what the
// model serves. A read that fails is returned.
func ReplayCandidates(ctx context.Context, resolver modelcatalog.Resolver, rows modelcatalog.AddedReader, served map[providercredential.Provider][]providercredential.Kind, models []string) (map[string]domain.Candidate, error) {
	have, ok := agentruntime.Declared(agentruntime.Pi)
	if !ok {
		return nil, errors.New("modelrouter: pi declares no capabilities")
	}
	out := make(map[string]domain.Candidate, len(models))
	for _, model := range models {
		var kinds []providercredential.Kind
		if provider, ok := providercredential.ModelProvider(model); ok {
			kinds = served[provider]
		}
		f, defaultEffort, err := candidateFacts(ctx, resolver, rows, have, model, "")
		if err != nil {
			return nil, err
		}
		eligible := false
		for _, kind := range kinds {
			withKind, _, err := candidateFacts(ctx, resolver, rows, have, model, kind)
			if err != nil {
				return nil, err
			}
			if withKind.Found && withKind.Active && withKind.Priced && withKind.Refusal == "" {
				eligible = true
				break
			}
		}
		out[model] = domain.Candidate{Eligible: eligible, Efforts: f.Efforts, DefaultEffort: defaultEffort}
	}
	return out, nil
}

// candidateFacts is one model's facts, the runtime's check run with kind
// ("" for no credential read), and the effort a turn on it runs at when it
// names none.
func candidateFacts(ctx context.Context, resolver modelcatalog.Resolver, rows modelcatalog.AddedReader, have agentruntime.Capabilities, model string, kind providercredential.Kind) (domain.CandidateFacts, string, error) {
	res, err := resolver.Resolve(ctx, rows, agentruntime.Pi, model)
	if err != nil {
		return domain.CandidateFacts{}, "", fmt.Errorf("modelrouter: read %s: %w", model, err)
	}
	var f domain.CandidateFacts
	var defaultEffort string
	provider, id, _ := strings.Cut(model, "/")
	if generated, listed := modelcatalog.PiModelOf(provider, id); listed {
		f = domain.CandidateFacts{Found: true, Active: true, Priced: generated.Cost != nil, Efforts: res.Facts.Levels}
		defaultEffort = generated.DefaultLevel
	} else if res.Facts.Added != nil {
		f = domain.CandidateFacts{Found: true, Active: res.Facts.Added.Active, Inactive: res.Facts.Added.Inactive, Priced: true, Efforts: res.Facts.Levels}
		if res.Added != nil {
			defaultEffort = res.Added.Row.DefaultEffort
		}
	}
	if f.Found && f.Active {
		facts := res.Facts
		facts.ResolvedKind = kind
		if refusal, refused := agentruntime.CheckModel(have, facts); refused {
			f.Refusal = refusal.Why(agentruntime.Pi, have)
		}
	}
	return f, defaultEffort, nil
}

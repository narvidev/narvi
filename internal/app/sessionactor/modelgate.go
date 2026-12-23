// This file (modelgate.go) refuses, at the dispatch gate, a turn whose
// model its session's runtime cannot run (technical plan §45.3,
// docs/DECISIONS.md): the one check, agentruntime.CheckModel, on the
// turn's effective model -- its own, or the runtime's default model the
// control plane knows when it names none (Offer.EffectiveModel). The
// runtime's catalogue may not list it (pi's set_model refuses a model it
// does not know), the runtime may not run its provider, or the credential
// the session resolves for the provider it runs on -- the one the
// sandbox's delivery would give it (credentialscope.Scope.Winners), read
// for openai when the model is pi's openai-codex
// (agentruntime.CredentialProvider) -- may be of a kind the runtime does
// not accept (pi takes every provider of Narvi's credential table by API
// key, and openai-codex, a linked ChatGPT account's models, by the ChatGPT
// link alone), or, on a
// closed catalogue, the effort the turn names
// may be one the model does not serve (agentruntime.ResolveEffort over
// the levels the resolver reads; an OpenCode name with an equivalent
// passes, and no effort is the model's default). Such a turn would only
// fail inside the sandbox, after a spawn, with nothing named; it is
// refused before anything is spawned or sent for it instead, through the
// dispatch gate's one refusal (dispatchrefusal.go): failed, never_started,
// its terminal event and a session warning naming the model and the
// runtime (and the effort and the levels the model serves), a review
// attempt's check closed not assessed with runtime_model, a workflow run
// escalated. It never runs on another model, or at another effort, in its
// place.
//
// It runs after the capability arm and before the personal-link arm. The
// credential kind is read only when the runtime restricts the kinds of the
// model's provider (agentruntime.KindsMatter), once per round, in the same
// read the personal-link arm uses (credentialgate.go). OpenCode runs
// providers outside Narvi's table and has an open catalogue, so on it only
// an OAuth credential for a provider it takes by key alone is refused, and
// no such credential exists: a person's provider link, the one OAuth
// credential, is for the one provider OpenCode takes OAuth for.

package sessionactor

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
)

// modelRefusal reports whether target's effective model is one its
// session's runtime cannot run (agentruntime.CheckModel), and the refusal
// naming the model and the runtime. The session's credential resolution
// is read only when its answer can change the check's (KindsMatter), and
// only once the arms that need no credential have passed.
func (a *Actor) modelRefusal(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, target sqlcgen.Turn, reads *credentialReads) (dispatchRefusal, bool, error) {
	runtime := sessionAgentRuntime(sessionRow)
	have := a.runtimeCapabilities(runtime)
	turnModel := ""
	if target.ModelID != nil {
		turnModel = *target.ModelID
	}
	// The resolver reads a model added in Settings only when the
	// runtime's catalogue is closed and does not list the model, in this
	// transaction: a generated model's dispatch reads no added row.
	resolver, err := a.modelResolver()
	if err != nil {
		return dispatchRefusal{}, false, err
	}
	facts, err := resolver.Facts(ctx, a.addedModels(tx), runtime, a.runtimeOffer.EffectiveModel(runtime, turnModel))
	if err != nil {
		return dispatchRefusal{}, false, fmt.Errorf("sessionactor: model gate: %w", err)
	}
	// The turn's effort, checked against the levels the resolver read for
	// its model (the effort arm, closed catalogues only). An effort stored
	// under OpenCode's name is read through its translation; the row is
	// left as stored.
	facts.Effort = target.Effort
	if !facts.Listed && runtime == agentruntime.Pi && sessionRow.AddedModelProbeID.Valid {
		// A probe session's turn on its probed model, while its probe runs
		// (probegate.go): admitted although its model is not active yet,
		// at the effort probeAdmits checked against the declared ones.
		// Every other arm still applies.
		probed, ok, err := a.readProbedModel(ctx, tx, sessionRow)
		if err != nil {
			return dispatchRefusal{}, false, err
		}
		if ok && probeAdmits(probed, target) {
			facts.Listed = true
			facts.Levels = probed.row.DeclaredEfforts
		}
	}
	refusal, refused := agentruntime.CheckModel(have, facts)
	if !refused && agentruntime.KindsMatter(have, facts.Model) {
		resolved, _, err := a.roundResolution(ctx, tx, sessionRow, reads)
		if err != nil {
			return dispatchRefusal{}, false, err
		}
		provider, _ := agentruntime.CredentialProvider(have, facts.Model)
		facts.ResolvedKind = resolved[provider]
		refusal, refused = agentruntime.CheckModel(have, facts)
	}
	if !refused {
		return dispatchRefusal{}, false, nil
	}
	reason := refusal.Message(runtime, have)
	return dispatchRefusal{
		reason:      reason,
		warning:     "This turn was not run: " + reason + ". A turn is never run on another model in its place.",
		notAssessed: reviewcheck.NotAssessedRuntimeModel,
		log:         "sessionactor: turn refused: its session's runtime cannot run its model",
		logAttrs: []any{"runtime", string(runtime), "model", facts.Model, "named_by_turn", turnModel != "",
			"cause", string(refusal.Reason), "refusal", string(reviewcheck.NotAssessedRuntimeModel), "effort", refusedEffort(refusal)},
	}, true, nil
}

// refusedEffort is the effort refusal names, for the log; "" for a
// refusal of the model itself.
func refusedEffort(refusal agentruntime.ModelRefusal) string {
	if refusal.Effort == nil {
		return ""
	}
	return refusal.Effort.Effort
}

// modelResolver is the resolver the dispatch reads a turn's model
// through: this binary's generated catalogue at its pi pin
// (pinnedRuntimeVersion), with the configured bound on inconclusive
// probes.
func (a *Actor) modelResolver() (modelcatalog.Resolver, error) {
	pin, err := a.pinnedRuntimeVersion(agentruntime.Pi)
	if err != nil {
		return modelcatalog.Resolver{}, err
	}
	return modelcatalog.NewResolver(*pin, a.timeouts.AddedModelProbeMaxInconclusive), nil
}

// addedModels is the models added in Settings as the resolver reads them,
// in tx; none for an actor built without their store.
func (a *Actor) addedModels(tx pgx.Tx) modelcatalog.AddedReader {
	if a.stores.addedModel == nil {
		return noAddedModels{}
	}
	return a.stores.addedModel.WithTx(tx)
}

// noAddedModels is a modelcatalog.AddedReader that finds none.
type noAddedModels struct{}

func (noAddedModels) AddedModel(context.Context, string, string) (addedmodel.Stored, bool, error) {
	return addedmodel.Stored{}, false, nil
}

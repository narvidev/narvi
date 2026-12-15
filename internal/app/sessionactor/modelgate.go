// This file (modelgate.go) refuses, at the dispatch gate, a turn whose
// model its session's runtime cannot run (technical plan §45.3,
// docs/DECISIONS.md): the one check, agentruntime.CheckModel, on the
// turn's effective model -- its own, or the runtime's default model the
// control plane knows when it names none (Offer.EffectiveModel). The
// runtime's catalogue may not list it (pi's set_model refuses a model it
// does not know), the runtime may not run its provider, or the credential
// the session resolves for that provider -- the one the sandbox's delivery
// would give it (credentialscope.Scope.Winners) -- may be of a kind the
// runtime does not accept (pi takes API keys only, and never sees an
// OAuth credential). Such a turn would only fail inside the sandbox, after
// a spawn, with nothing named; it is refused before anything is spawned or
// sent for it instead, through the dispatch gate's one refusal
// (dispatchrefusal.go): failed, never_started, its terminal event and a
// session warning naming the model and the runtime, a review attempt's
// check closed not assessed with runtime_model, a workflow run escalated.
// It never runs on another model in its place.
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

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/providercredential"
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
	facts := agentruntime.ModelFacts{Model: a.runtimeOffer.EffectiveModel(runtime, turnModel)}
	facts.Listed = modelcatalog.Lists(runtime, facts.Model)
	if !facts.Listed && runtime == agentruntime.Pi && sessionRow.AddedModelProbeID.Valid {
		// A probe session's turn on its probed model, while its probe runs
		// (probegate.go): the one turn a model the catalogue does not list
		// is admitted for. Every other arm still applies.
		probed, ok, err := a.readProbedModel(ctx, tx, sessionRow)
		if err != nil {
			return dispatchRefusal{}, false, err
		}
		facts.Listed = ok && probeAdmits(probed, target)
	}
	refusal, refused := agentruntime.CheckModel(have, facts)
	if !refused && agentruntime.KindsMatter(have, facts.Model) {
		resolved, _, err := a.roundResolution(ctx, tx, sessionRow, reads)
		if err != nil {
			return dispatchRefusal{}, false, err
		}
		provider, _ := providercredential.ModelProvider(facts.Model)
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
			"cause", string(refusal.Reason), "refusal", string(reviewcheck.NotAssessedRuntimeModel)},
	}, true, nil
}

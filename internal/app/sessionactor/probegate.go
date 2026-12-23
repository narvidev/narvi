package sessionactor

// This file (probegate.go) is the session actor's half of the probe of a
// model added in Settings (technical plan §45.3; internal/app/modelprobe
// creates the probe session, its turns and its verdict). A probe session
// (sessions.added_model_probe_id) runs one turn per declared effort of
// the probed model, each naming the model and its effort; the model is
// not in pi's generated catalogue, and is not active until the probe
// passes. Three things here let those turns run:
//
//   - The dispatch gate's model arm (modelgate.go) admits a probe
//     session's turn on its probed model, at one of the model's declared
//     efforts named explicitly, while its probe runs at the model's
//     current revision (probeAdmits). Every other turn of the session --
//     another model, no effort, an undeclared one, a probe that ended or
//     was superseded -- meets the gate as any turn does, and a model the
//     catalogue does not list is refused.
//   - The prompt of such a turn carries the model's models-file entry
//     alone (Prompt.models, contracts 1.44.0), with every declared effort
//     and its default (probeModels), and only to a gen whose latest ready
//     advertised capabilities.modelsFile (sandboxes.models_file_gen), and
//     modelsFileOpened for an entry an earlier agent would not read
//     (declaresModel): pi knows the model from that entry, and prices its
//     steps from it.
//   - Such a turn to a gen that did not advertise it is not sent
//     (applyModelsFileGate, in the runtime gate's proceed path): refused
//     before it starts when pending, failed forward when re-sent, its
//     reason naming the remedy. The probe reads it as inconclusive and
//     retries.
//
// Beyond probes, this file serves every model added in Settings that is
// active at this binary's pin: a pi turn on one declares that model alone
// (promptModels, servedModels), at an explicit effort, only to a gen that
// advertised the models file, and a turn on one bound for a gen that did
// not is refused, naming why (applyModelsFileGate). The dispatch gate
// (modelgate.go) refuses a turn on one that is not active.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/reviewcheck"
	"github.com/narvidev/narvi/internal/domain/turn"
)

// probedModel is a probe session's probe and the model it probes.
type probedModel struct {
	probe sqlcgen.AddedModelProbe
	row   sqlcgen.AddedModel
}

// name is the model as a turn names it: "<provider>/<model id>".
func (p probedModel) name() string { return p.row.Provider + "/" + p.row.ModelID }

// readProbedModel reads, in tx, the probe sessionRow runs and the model
// it probes; false for a session that runs none.
func (a *Actor) readProbedModel(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session) (probedModel, bool, error) {
	if !sessionRow.AddedModelProbeID.Valid || a.stores.addedModelProbe == nil || a.stores.addedModel == nil {
		return probedModel{}, false, nil
	}
	probe, err := a.stores.addedModelProbe.WithTx(tx).Get(ctx, sessionRow.AddedModelProbeID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return probedModel{}, false, nil
		}
		return probedModel{}, false, fmt.Errorf("sessionactor: read the session's model probe: %w", err)
	}
	row, err := a.stores.addedModel.WithTx(tx).Get(ctx, probe.AddedModelID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return probedModel{}, false, nil
		}
		return probedModel{}, false, fmt.Errorf("sessionactor: read the probed model: %w", err)
	}
	return probedModel{probe: probe, row: row}, true, nil
}

// onProbedModel reports whether target names p's model, at p's probe's
// revision of it.
func (p probedModel) onProbedModel(target sqlcgen.Turn) bool {
	return target.ModelID != nil && *target.ModelID == p.name() && p.row.Revision == p.probe.Revision
}

// probeAdmits reports whether the dispatch gate admits target, a turn of
// p's probe session, on a model the generated catalogue does not list: it
// names p's model at one of its declared efforts, explicitly, while p's
// probe runs at the model's current revision and the model is not
// retired.
func probeAdmits(p probedModel, target sqlcgen.Turn) bool {
	if !p.onProbedModel(target) || addedmodel.ProbeState(p.probe.Status) != addedmodel.ProbeRunning || p.row.RetiredAt.Valid {
		return false
	}
	if target.Effort == nil {
		return false
	}
	for _, e := range p.row.DeclaredEfforts {
		if e == *target.Effort {
			return true
		}
	}
	return false
}

// probeEntry is the models-file entry of p's model for a probe turn: every
// declared effort, its default, its context window and prices.
func probeEntry(p probedModel) (sandboxws.ModelsFileEntry, error) {
	stored, err := postgres.StoredAddedModel(p.row, nil)
	if err != nil {
		return sandboxws.ModelsFileEntry{}, fmt.Errorf("sessionactor: read the probed model: %w", err)
	}
	return addedModelEntry(stored, stored.DeclaredEfforts), nil
}

// addedModelEntry is the models-file entry of s declaring efforts (pi's
// order): its default, its context window and its prices. The one builder
// of an entry: a probe turn's declares every declared effort (probeEntry),
// a turn on an active model the efforts its probe kept (servedModels).
func addedModelEntry(s addedmodel.Stored, efforts []string) sandboxws.ModelsFileEntry {
	entry := sandboxws.ModelsFileEntry{
		Provider:      sandboxws.ModelsFileEntryProvider(s.Row.Provider),
		Id:            s.Row.ModelID,
		Name:          s.Name,
		DefaultLevel:  sandboxws.ModelsFileEntryDefaultLevel(s.Row.DefaultEffort),
		ContextWindow: int(s.ContextWindow),
		Cost: sandboxws.ModelsFileEntryCost{
			Input:      s.Row.Prices.Input.USD(),
			Output:     s.Row.Prices.Output.USD(),
			CacheRead:  s.Row.Prices.CacheRead.USD(),
			CacheWrite: s.Row.Prices.CacheWrite.USD(),
		},
	}
	for _, e := range efforts {
		entry.Efforts = append(entry.Efforts, sandboxws.ModelsFileEntryEffortsElem(e))
	}
	return entry
}

// declaresModel reports whether row's live gen advertised, in its latest
// ready, that its agent declares model ("<provider>/<model id>") to pi
// through a models file: any model of the first three providers named as
// they name theirs once it declares models at all
// (sandboxes.models_file_gen), every other only once it reads the opened
// providers' entries too (models_file_opened_gen). An agent that does not
// would drop the whole prompt, not the entry.
func declaresModel(row sqlcgen.Sandbox, model string) bool {
	advertised := func(gen *int32) bool { return gen != nil && *gen == row.Gen }
	return advertised(row.ModelsFileGen) && (addedmodel.InFirstModelsFile(model) || advertised(row.ModelsFileOpenedGen))
}

// readyAdvertisesModelsFile reports whether a ready event advertises
// capabilities.modelsFile, and capabilities.modelsFileOpened. A ready that
// fails its schema decode counts as advertising neither -- the safe
// direction, in which no probe turn is sent -- as
// readyAdvertisesReviewCheckout does.
func readyAdvertisesModelsFile(raw json.RawMessage) (modelsFile, opened bool) {
	evt, err := decodeReady(raw)
	if err != nil || evt.Capabilities == nil {
		return false, false
	}
	isTrue := func(b *bool) bool { return b != nil && *b }
	return isTrue(evt.Capabilities.ModelsFile), isTrue(evt.Capabilities.ModelsFileOpened)
}

// declaredModels is what a prompt declares to pi of models added in
// Settings (Prompt.models, technical plan §45.3): the entries, and the
// effort a turn on such a model runs at when it names none -- the row's
// default, sent explicitly. Empty for every other prompt, which is then
// byte for byte what it was before.
type declaredModels struct {
	entries []sandboxws.ModelsFileEntry
	effort  *string
}

// promptModels is what a prompt of target to sandboxRow's gen declares:
// a probe session's turn on its probed model, the probed model's entry
// (probeModels); a pi turn on a model added in Settings that is active at
// this binary's pin, that model's entry alone, at the efforts its probe
// kept, and the row's default effort when the turn names none
// (servedModels). Only to a gen that advertised the models file.
//
// Only the turn's own model is declared, never every active one: pi's
// process identity includes the declared set (a changed set restarts pi
// on the same session, keeping its history), so declaring every active
// model would restart every pi session at its next turn whenever any
// model anywhere were activated, edited or retired, and would make a
// turn on a generated model read the added rows; one model per turn
// restarts pi only when a session moves onto or off an added model, and
// a turn on a generated model reads nothing. A re-sent prompt (a new gen,
// or a receipt re-send) is rebuilt here from the rows as they stand: the
// same entry when nothing changed, a new one (pi restarts before the
// turn) when the model's probe kept other efforts since, none when it is
// no longer active (pi then refuses the model, model_refused).
func (a *Actor) promptModels(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn) (declaredModels, error) {
	probe, err := a.probeModels(ctx, tx, sessionRow, sandboxRow, target)
	if err != nil || probe != nil {
		return declaredModels{entries: probe}, err
	}
	return a.servedModels(ctx, tx, sessionRow, sandboxRow, target)
}

// servedModels is promptModels' declaration of a pi turn's model added in
// Settings and active at this binary's pin; empty for a turn naming no
// model, one pi's generated catalogue lists (read nowhere), a model not
// added or not active, or a gen that did not advertise the models file.
func (a *Actor) servedModels(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn) (declaredModels, error) {
	if target.ModelID == nil || sessionAgentRuntime(sessionRow) != agentruntime.Pi || !declaresModel(sandboxRow, *target.ModelID) {
		return declaredModels{}, nil
	}
	resolver, err := a.modelResolver()
	if err != nil {
		return declaredModels{}, err
	}
	res, err := resolver.Resolve(ctx, a.addedModels(tx), agentruntime.Pi, *target.ModelID)
	if err != nil {
		return declaredModels{}, fmt.Errorf("sessionactor: declare the turn's model: %w", err)
	}
	if res.Added == nil || res.Facts.Added == nil || !res.Facts.Added.Active {
		return declaredModels{}, nil
	}
	effort := res.Added.Row.DefaultEffort
	return declaredModels{entries: []sandboxws.ModelsFileEntry{addedModelEntry(*res.Added, res.Efforts)}, effort: &effort}, nil
}

// probeModels is the models a prompt of target to sandboxRow's gen
// carries: the probed model's entry alone, at every declared effort, for
// a probe session's turn the probe admits (probeAdmits: on its probed
// model, at a declared effort named explicitly, while the probe runs at
// the model's current revision), to a gen that advertised the models
// file; nil for every other prompt. A turn on the probed model the probe
// does not admit -- once the probe passed, say -- is served, if at all,
// as any turn on an active model is (servedModels): at the efforts the
// probe kept, never at every declared one.
func (a *Actor) probeModels(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn) ([]sandboxws.ModelsFileEntry, error) {
	if !sessionRow.AddedModelProbeID.Valid || target.ModelID == nil || !declaresModel(sandboxRow, *target.ModelID) {
		return nil, nil
	}
	p, ok, err := a.readProbedModel(ctx, tx, sessionRow)
	if err != nil || !ok || !probeAdmits(p, target) {
		return nil, err
	}
	entry, err := probeEntry(p)
	if err != nil {
		return nil, err
	}
	return []sandboxws.ModelsFileEntry{entry}, nil
}

// applyModelsFileGate decides, once the runtime gate let target proceed
// to sandboxRow's gen, whether a turn on a model pi's generated catalogue
// does not list may be sent there: only to a gen that declares it
// (declaresModel), since that model reaches pi only so. Otherwise the
// turn is refused before it starts when pending, and failed forward when
// re-sent, its reason naming why. A probe session's turn on its probed
// model is refused naming the probe's remedy (the sandbox image); any
// other turn on a model added in Settings through the model check's
// inactive arm (agentruntime.RefusalModelInactive): its reason, when the
// model is not active, or agentruntime.SandboxPredatesAddedModels. Every
// other turn proceeds: a turn naming no model, or one the catalogue
// lists, with no read.
func (a *Actor) applyModelsFileGate(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, turns []sqlcgen.Turn, target sqlcgen.Turn, now time.Time) (reviewCheckoutResult, error) {
	proceed := reviewCheckoutResult{decision: reviewCheckoutNotNeeded}
	if target.ModelID == nil || declaresModel(sandboxRow, *target.ModelID) || sessionAgentRuntime(sessionRow) != agentruntime.Pi ||
		modelcatalog.Lists(agentruntime.Pi, *target.ModelID) {
		return proceed, nil
	}
	refusal, refused, err := a.modelsFileRefusal(ctx, tx, sessionRow, target)
	if err != nil || !refused {
		return proceed, err
	}
	if turn.State(target.Status) != turn.StatePending {
		a.logger.Warn("sessionactor: a turn re-sent to a new gen is failed: its agent cannot declare its model",
			"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "model", *target.ModelID)
		return reviewCheckoutResult{
			decision: reviewCheckoutFailForward,
			plan: &dispatchPlan{turnID: target.ID, sessionRow: sessionRow, checkoutFailure: &dispatchFailure{
				reason: refusal.reason, warning: refusal.warning, notAssessed: refusal.notAssessed, refused: true,
			}},
		}, nil
	}
	if err := a.refusePendingTurn(ctx, tx, sessionRow, turns, target, refusal, int(sandboxRow.Gen), now); err != nil {
		return reviewCheckoutResult{}, err
	}
	a.logger.Warn("sessionactor: a turn is refused: its sandbox's agent cannot declare its model",
		"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "model", *target.ModelID)
	return reviewCheckoutResult{decision: reviewCheckoutEnded}, nil
}

// modelsFileRefusal is applyModelsFileGate's refusal of target, a pi turn
// on a model the generated catalogue does not list, to a gen that did not
// advertise the models file; false for a model that is neither the
// session's probed model nor one added in Settings, which the dispatch
// gate is the one to refuse.
func (a *Actor) modelsFileRefusal(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, target sqlcgen.Turn) (reviewCheckoutRefusalText, bool, error) {
	if sessionRow.AddedModelProbeID.Valid {
		p, ok, err := a.readProbedModel(ctx, tx, sessionRow)
		if err != nil {
			return reviewCheckoutRefusalText{}, false, err
		}
		if ok && p.onProbedModel(target) {
			return reviewCheckoutRefusalText{
				reason:      "this probe session's sandbox runs an agent that cannot declare the model `" + p.name() + "` to pi",
				warning:     "This turn was not run: this probe session's sandbox runs an agent that cannot declare the model `" + p.name() + "` to pi. Rebuild the sandbox image so it carries a current agent; the probe runs again.",
				notAssessed: reviewcheck.NotAssessedRuntimeModel,
			}, true, nil
		}
	}
	resolver, err := a.modelResolver()
	if err != nil {
		return reviewCheckoutRefusalText{}, false, err
	}
	facts, err := resolver.Facts(ctx, a.addedModels(tx), agentruntime.Pi, *target.ModelID)
	if err != nil {
		return reviewCheckoutRefusalText{}, false, fmt.Errorf("sessionactor: models file gate: %w", err)
	}
	if facts.Added == nil {
		return reviewCheckoutRefusalText{}, false, nil
	}
	if facts.Added.Active {
		facts.Added = &agentruntime.AddedFacts{Inactive: agentruntime.SandboxPredatesAddedModels}
	}
	have := a.runtimeCapabilities(agentruntime.Pi)
	refusal, refused := agentruntime.CheckModel(have, facts)
	if !refused {
		return reviewCheckoutRefusalText{}, false, nil
	}
	reason := refusal.Message(agentruntime.Pi, have)
	return reviewCheckoutRefusalText{
		reason:      reason,
		warning:     "This turn was not run: " + reason + ". A turn is never run on another model in its place.",
		notAssessed: reviewcheck.NotAssessedRuntimeModel,
	}, true, nil
}

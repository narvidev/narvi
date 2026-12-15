package sessionactor

// This file (probegate.go) is the session actor's half of the probe of a
// model added in Settings (technical plan §45.3; internal/app/modelprobe
// creates the probe session, its turns and its verdict). A probe session
// (sessions.added_model_probe_id) runs one turn per declared effort of
// the probed model, each naming the model and its effort; the model is
// not in pi's generated catalogue, and is not active until the probe
// passes. Three things here let those turns, and nothing else, run:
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
//     advertised capabilities.modelsFile (sandboxes.models_file_gen): pi
//     knows the model from that entry, and prices its steps from it.
//   - Such a turn to a gen that did not advertise it is not sent
//     (applyModelsFileGate, in the runtime gate's proceed path): refused
//     before it starts when pending, failed forward when re-sent, its
//     reason naming the remedy. The probe reads it as inconclusive and
//     retries.
//
// No other session reads an added model here: serving an active one
// elsewhere, and refusing an inactive one by name, land after this
// release.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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
	entry := sandboxws.ModelsFileEntry{
		Provider:      sandboxws.ModelsFileEntryProvider(p.row.Provider),
		Id:            p.row.ModelID,
		DefaultLevel:  sandboxws.ModelsFileEntryDefaultLevel(p.row.DefaultEffort),
		ContextWindow: int(p.row.ContextWindow),
	}
	if p.row.Name != nil {
		entry.Name = *p.row.Name
	}
	for _, e := range p.row.DeclaredEfforts {
		entry.Efforts = append(entry.Efforts, sandboxws.ModelsFileEntryEffortsElem(e))
	}
	for _, price := range []struct {
		n   pgtype.Numeric
		out *float64
	}{
		{p.row.PriceInput, &entry.Cost.Input},
		{p.row.PriceOutput, &entry.Cost.Output},
		{p.row.PriceCacheRead, &entry.Cost.CacheRead},
		{p.row.PriceCacheWrite, &entry.Cost.CacheWrite},
	} {
		v, err := postgres.NumericMicros(price.n)
		if err != nil {
			return sandboxws.ModelsFileEntry{}, fmt.Errorf("sessionactor: read the probed model's price: %w", err)
		}
		*price.out = v.USD()
	}
	return entry, nil
}

// modelsFileCapable reports whether row's live gen advertised, in its
// latest ready, that its agent declares models to pi through a models
// file (sandboxes.models_file_gen).
func modelsFileCapable(row sqlcgen.Sandbox) bool {
	return row.ModelsFileGen != nil && *row.ModelsFileGen == row.Gen
}

// readyAdvertisesModelsFile reports whether a ready event advertises
// capabilities.modelsFile. A ready that fails its schema decode counts as
// not advertising it -- the safe direction, in which no probe turn is
// sent -- as readyAdvertisesReviewCheckout does.
func readyAdvertisesModelsFile(raw json.RawMessage) bool {
	evt, err := decodeReady(raw)
	if err != nil {
		return false
	}
	return evt.Capabilities != nil && evt.Capabilities.ModelsFile != nil && *evt.Capabilities.ModelsFile
}

// probeModels is the models a prompt of target to sandboxRow's gen
// carries: the probed model's entry alone, for a probe session's turn on
// its probed model at the probe's revision, to a gen that advertised the
// models file; nil for every other prompt, which is then byte for byte
// what it was before.
func (a *Actor) probeModels(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, target sqlcgen.Turn) ([]sandboxws.ModelsFileEntry, error) {
	if !sessionRow.AddedModelProbeID.Valid || !modelsFileCapable(sandboxRow) {
		return nil, nil
	}
	p, ok, err := a.readProbedModel(ctx, tx, sessionRow)
	if err != nil || !ok || !p.onProbedModel(target) {
		return nil, err
	}
	entry, err := probeEntry(p)
	if err != nil {
		return nil, err
	}
	return []sandboxws.ModelsFileEntry{entry}, nil
}

// applyModelsFileGate decides, once the runtime gate let target proceed
// to sandboxRow's gen, whether a probe turn on its probed model -- one the
// generated catalogue does not list -- may be sent there: only to a gen
// that advertised the models file. Otherwise the turn is refused before it
// starts when pending, and failed forward when re-sent, its reason naming
// the remedy. Every other turn proceeds, with no read.
func (a *Actor) applyModelsFileGate(ctx context.Context, tx pgx.Tx, sessionRow sqlcgen.Session, sandboxRow sqlcgen.Sandbox, turns []sqlcgen.Turn, target sqlcgen.Turn, now time.Time) (reviewCheckoutResult, error) {
	proceed := reviewCheckoutResult{decision: reviewCheckoutNotNeeded}
	if !sessionRow.AddedModelProbeID.Valid || target.ModelID == nil || modelsFileCapable(sandboxRow) ||
		modelcatalog.Lists(agentruntime.Pi, *target.ModelID) {
		return proceed, nil
	}
	p, ok, err := a.readProbedModel(ctx, tx, sessionRow)
	if err != nil {
		return reviewCheckoutResult{}, err
	}
	if !ok || !p.onProbedModel(target) {
		return proceed, nil
	}
	refusal := reviewCheckoutRefusalText{
		reason: "this probe session's sandbox runs an agent that does not declare models added in Settings, so it cannot run the model `" + p.name() + "`",
		warning: "This turn was not run: this probe session's sandbox runs an agent that does not declare models added in Settings, " +
			"so it cannot run the model `" + p.name() + "`. Rebuild the sandbox image so it carries a current agent; the probe runs again.",
		notAssessed: reviewcheck.NotAssessedRuntimeModel,
	}
	if turn.State(target.Status) != turn.StatePending {
		a.logger.Warn("sessionactor: a probe turn re-sent to a new gen is failed: its agent does not declare models added in Settings",
			"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "model", p.name())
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
	a.logger.Warn("sessionactor: a probe turn is refused: its sandbox's agent does not declare models added in Settings",
		"turn_id", target.ID.String(), "gen", sandboxRow.Gen, "model", p.name())
	return reviewCheckoutResult{decision: reviewCheckoutEnded}, nil
}

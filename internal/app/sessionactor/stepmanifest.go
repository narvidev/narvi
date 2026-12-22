// This file (stepmanifest.go) consumes technical plan §52.3's step
// manifest: the step_manifest event a pi turn's adapter sends after each
// model step's step_finish, saying what was in the step's request, unit by
// unit, and the decision the step took, with no text.
//
// handleSandboxEvent calls recordStepManifest inside its transact, after
// the gen fence, and returns without storing the event: a manifest is
// written to turn_step_manifests alone, never to the session's events, and
// never relayed to a page -- its record is the table, as an interrupted
// execution_complete's is its turn (interruption.go).
//
// The record is the turn's, on §25.15's key and attribution
// (RecordTurnStepManifest, queries/turnstepmanifests.sql): the turn
// processing when the event lands, idempotent on (session, stepId), so a
// replay writes nothing twice -- D-19's "the turn is the record", no second
// registry. Every digest of content the event carries is keyed with the
// deployment's trace key before it reaches the statement, or dropped when
// there is none (decisiontrace.Key): no digest is stored as sent.
//
// A manifest that does not decode or does not validate is dropped and
// logged, recording nothing, never failing the transact: a malformed
// manifest is the agent's defect, and the turn it describes goes on. A
// manifest whose request layout alone does not decode is recorded without
// it (decodeStepManifest).
//
// On a turn that stores its steps' requests (technical plan §52.4), the
// manifest also carries the step's request layout (requestParts): once
// the manifest is recorded, recordStepManifest hands it back, and the
// caller records it through the request store after its transact has
// committed (requeststore.go). A replayed manifest hands it back again: the
// first write may have failed after the manifest was committed. The layout
// is never part of the manifest's own row, nor its validation: one that
// does not decode, or that the store refuses, leaves the manifest recorded
// and the step's request not stored.

package sessionactor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// stepManifestEventType is the sandbox event recordStepManifest consumes.
const stepManifestEventType = "step_manifest"

// recordStepManifest records one step's manifest on the session's
// processing turn, keyed, once per stepId. When the turn the manifest is
// recorded on stores its requests (technical plan §52.4, requeststore.go),
// it returns what the request store records of the step, for the caller to
// write once its transact has committed; nil otherwise. A replayed
// manifest returns it too, for the turn that holds it, whatever turn is
// processing now.
func (a *Actor) recordStepManifest(ctx context.Context, tx pgx.Tx, raw json.RawMessage) (*requestStep, error) {
	evt, layoutErr, err := decodeStepManifest(raw)
	if err != nil {
		a.logger.Warn("sessionactor: step_manifest failed schema decode; recording nothing", "error", err)
		return nil, nil
	}
	if layoutErr != nil {
		a.logger.Warn("sessionactor: step_manifest's request layout failed schema decode; recording the manifest without it",
			"step_id", evt.StepId, "error", layoutErr)
	}
	m := manifestFromWire(evt)
	if err := m.Validate(); err != nil {
		a.logger.Warn("sessionactor: step_manifest refused; recording nothing", "step_id", evt.StepId, "error", err)
		return nil, nil
	}
	keyed, keyID := decisiontrace.Key(m, a.traceKeyer)
	turns := a.stores.turn.WithTx(tx)
	recorded, err := turns.RecordStepManifest(ctx, a.sessionID, keyed, keyID)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: record a step's manifest: %w", err)
	}
	if recorded == 0 {
		a.logger.Debug("sessionactor: step_manifest not recorded; already recorded or no turn processing",
			"step_id", evt.StepId)
	}
	if a.requestStore == nil {
		return nil, nil
	}
	turnID, storing, err := turns.StepManifestTurn(ctx, a.sessionID, evt.StepId)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // no turn was processing: nothing recorded, now or before
	}
	if err != nil {
		return nil, fmt.Errorf("sessionactor: read the turn a step's manifest is recorded on: %w", err)
	}
	return readRequestStep(turnID, storing, evt), nil
}

// decodeStepManifest decodes raw, a step_manifest. One that decodes only
// without its requestParts (technical plan §52.4) is returned without them,
// with layoutErr saying why: a layout the agent got wrong costs the step's
// stored request, never its manifest.
func decodeStepManifest(raw json.RawMessage) (evt sandboxws.StepManifest, layoutErr, err error) {
	if err = json.Unmarshal(raw, &evt); err == nil {
		return evt, nil, nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields["requestParts"] == nil {
		return evt, nil, err
	}
	delete(fields, "requestParts")
	rest, marshalErr := json.Marshal(fields)
	if marshalErr != nil {
		return evt, nil, err
	}
	var bare sandboxws.StepManifest
	if json.Unmarshal(rest, &bare) != nil {
		return evt, nil, err
	}
	return bare, err, nil
}

// manifestFromWire is the event's manifest as the domain reads it. Absent
// optional fields read as their zero value: no lane is the main lane, and
// an absent flag is false.
func manifestFromWire(evt sandboxws.StepManifest) decisiontrace.Manifest {
	m := decisiontrace.Manifest{
		StepID:      evt.StepId,
		Lane:        deref(evt.SubTaskId),
		Index:       evt.Index,
		Capture:     decisiontrace.Capture(evt.Capture),
		Segmented:   evt.Segmented,
		Rebased:     evt.Rebased,
		Left:        evt.Left,
		ServerTools: derefBool(evt.ServerTools),
		Response: decisiontrace.Response{
			Model:            deref(evt.ResponseModel),
			Effort:           deref(evt.Effort),
			StopReason:       deref(evt.StopReason),
			InputTransformed: derefBool(evt.InputTransformed),
		},
		PayloadSHA256: deref(evt.PayloadSha256),
	}
	if evt.PayloadBytes != nil {
		m.PayloadBytes = int64(*evt.PayloadBytes)
	}
	m.Entered = make([]decisiontrace.Unit, len(evt.Entered))
	for i, u := range evt.Entered {
		m.Entered[i] = decisiontrace.Unit{
			Ordinal:   u.Ordinal,
			Kind:      decisiontrace.UnitKind(u.Kind),
			Origin:    deref(u.Origin),
			Repo:      deref(u.Repo),
			Version:   deref(u.Version),
			Partial:   derefBool(u.Partial),
			Heuristic: derefBool(u.Heuristic),
		}
	}
	m.Decision.Actions = make([]decisiontrace.Action, len(evt.Decision))
	for i, act := range evt.Decision {
		m.Decision.Actions[i] = decisiontrace.Action{
			Class:     decisiontrace.Class(act.Class),
			Path:      deref(act.Path),
			Program:   deref(act.Program),
			Tool:      deref(act.Tool),
			Heuristic: derefBool(act.Heuristic),
			Digest:    deref(act.Digest),
		}
	}
	return m
}

func deref[T ~*string](p T) string {
	if p == nil {
		return ""
	}
	return *p
}

func derefBool(p *bool) bool {
	return p != nil && *p
}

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
// manifest is the agent's defect, and the turn it describes goes on.
//
// On a turn that stores its steps' requests (technical plan §52.4), the
// manifest also carries the step's request layout (requestParts): once
// the manifest is recorded, recordStepManifest hands it back, and the
// caller records it through the request store after its transact has
// committed (requeststore.go). The layout is never part of the manifest's
// own row, nor its validation: a layout the store refuses leaves the
// manifest recorded and the step's request not stored.

package sessionactor

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// stepManifestEventType is the sandbox event recordStepManifest consumes.
const stepManifestEventType = "step_manifest"

// recordStepManifest records one step's manifest on the session's
// processing turn, keyed, once per stepId. When it recorded the manifest
// on a turn that stores its requests (technical plan §52.4,
// requeststore.go), it returns what the request store records of the
// step, for the caller to write once its transact has committed; nil
// otherwise, a replayed manifest's included.
func (a *Actor) recordStepManifest(ctx context.Context, tx pgx.Tx, raw json.RawMessage) (*requestStep, error) {
	var evt sandboxws.StepManifest
	if err := json.Unmarshal(raw, &evt); err != nil {
		a.logger.Warn("sessionactor: step_manifest failed schema decode; recording nothing", "error", err)
		return nil, nil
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
		return nil, nil
	}
	if a.requestStore == nil {
		return nil, nil
	}
	// The turn the manifest was just recorded on: the one processing,
	// read in the same transaction under the session's lock.
	turn, err := turns.GetProcessingTurnForSession(ctx, a.sessionID)
	if err != nil {
		return nil, fmt.Errorf("sessionactor: read the turn a step's manifest was recorded on: %w", err)
	}
	return readRequestStep(turn, evt), nil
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

package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// ListTurnSteps backs GET /api/sessions/{sessionID}/turns/{turnID}/steps
// (technical plan §52.3): the manifest of each model step of the turn --
// what was in its request, unit by unit, and the decision it took -- as the
// control plane stored it, keyed, with no text.
//
// Its gate is GetSession's own, sessionReadGate, run through
// readableSession over the session alone, behind the route group's sign-in:
// whoever may read the session may read its steps. A malformed turn id is
// 400; a turn that is not the session's is 404, as an unknown one is, so the
// route never says whether another session's turn exists.
//
// Presence is served as stored, each step's delta, with complete saying
// whether the step's listing can be folded back (decisiontrace.Fold over
// its lane). Bounded by platform.MaxTurnStepsListed: it reads one step more
// than it serves, to learn whether any was left out, and drops the last.
// trace says whether the session's runtime records manifests at all
// (traceState): a turn on OpenCode reads not_declared, and is never
// refused for it (technical plan §52.1).
func ListTurnSteps(sessions *postgres.SessionStore, turns *postgres.TurnStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ctx, ok := readableSession(w, r, sessions)
		if !ok {
			return
		}
		turnID, ok := parseUUIDParam(w, r, "turnID", "malformed turn id")
		if !ok {
			return
		}
		turn, err := turns.Get(ctx, turnID)
		switch {
		case errors.Is(err, pgx.ErrNoRows) || err == nil && turn.SessionID != session.ID:
			writeError(w, http.StatusNotFound, "turn not found")
			return
		case err != nil:
			platform.Logger(ctx).Error("httpapi: get turn for its steps failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		rows, err := turns.ListStepManifests(ctx, session.ID, turnID, platform.MaxTurnStepsListed+1)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: list turn steps failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		resp, err := turnStepsToDTO(rows, platform.MaxTurnStepsListed)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: a stored step manifest did not decode", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		resp.Trace = traceState(session.AgentRuntime)
		writeJSON(w, http.StatusOK, resp)
	}
}

// The values of ListTurnStepsResponse.trace.
const (
	traceDeclared    = "declared"
	traceNotDeclared = "not_declared"
)

// traceState is whether runtime, a session's, records a manifest for each
// model step: it declares agentruntime.DecisionTrace. A runtime this
// release does not know declares nothing.
func traceState(runtime string) string {
	if c, ok := agentruntime.Declared(agentruntime.Name(runtime)); ok && c.Allows(agentruntime.DecisionTrace) {
		return traceDeclared
	}
	return traceNotDeclared
}

// turnStepsToDTO serves at most limit of rows, which hold a turn's steps in
// lane and step order: past limit it drops the last and says so.
func turnStepsToDTO(rows []sqlcgen.ListTurnStepManifestsRow, limit int) (restdtos.ListTurnStepsResponse, error) {
	truncated := len(rows) > limit
	if truncated {
		rows = rows[:limit]
	}
	type decoded struct {
		entered  []decisiontrace.Unit
		decision []decisiontrace.Action
	}
	parts := make([]decoded, len(rows))
	lanes := map[string][]decisiontrace.Delta{}
	for i, row := range rows {
		if err := json.Unmarshal(row.Entered, &parts[i].entered); err != nil {
			return restdtos.ListTurnStepsResponse{}, fmt.Errorf("step %s units: %w", row.StepID, err)
		}
		if err := json.Unmarshal(row.Decision, &parts[i].decision); err != nil {
			return restdtos.ListTurnStepsResponse{}, fmt.Errorf("step %s decision: %w", row.StepID, err)
		}
		left := make([]int, len(row.LeftOrdinals))
		for j, o := range row.LeftOrdinals {
			left[j] = int(o)
		}
		lanes[row.Lane] = append(lanes[row.Lane], decisiontrace.Delta{
			Index: int(row.StepIndex), Rebased: row.Rebased, Entered: parts[i].entered, Left: left,
		})
	}
	// Fold returns one listing per delta, in index order, as rows already
	// are within a lane.
	complete := map[string][]bool{}
	for lane, deltas := range lanes {
		for _, f := range decisiontrace.Fold(deltas) {
			complete[lane] = append(complete[lane], f.Complete)
		}
	}
	seen := map[string]int{}
	steps := make([]restdtos.TurnStep, len(rows))
	for i, row := range rows {
		n := seen[row.Lane]
		seen[row.Lane]++
		left := make([]int, len(row.LeftOrdinals))
		for j, o := range row.LeftOrdinals {
			left[j] = int(o)
		}
		var lane *string
		if row.Lane != "" {
			l := row.Lane
			lane = &l
		}
		var payloadBytes *int
		if row.PayloadBytes != nil {
			b := int(*row.PayloadBytes)
			payloadBytes = &b
		}
		steps[i] = restdtos.TurnStep{
			StepId:           row.StepID,
			Lane:             lane,
			Index:            int(row.StepIndex),
			Capture:          row.Capture,
			Segmented:        row.Segmented,
			Rebased:          row.Rebased,
			Complete:         complete[row.Lane][n],
			Entered:          unitsToDTO(parts[i].entered),
			Left:             left,
			Decision:         actionsToDTO(parts[i].decision),
			Keyed:            row.KeyID != nil,
			KeyId:            row.KeyID,
			ResponseModel:    row.ResponseModel,
			Effort:           row.Effort,
			StopReason:       row.StopReason,
			InputTransformed: row.InputTransformed,
			ServerTools:      row.ServerTools,
			PayloadSha256:    row.PayloadSha256,
			PayloadBytes:     payloadBytes,
			RecordedAt:       row.CreatedAt.Time,
		}
	}
	return restdtos.ListTurnStepsResponse{Steps: steps, Truncated: truncated}, nil
}

func unitsToDTO(units []decisiontrace.Unit) []restdtos.TurnStepUnit {
	out := make([]restdtos.TurnStepUnit, len(units))
	for i, u := range units {
		out[i] = restdtos.TurnStepUnit{
			Ordinal:   u.Ordinal,
			Kind:      string(u.Kind),
			Origin:    nonEmpty(u.Origin),
			Repo:      nonEmpty(u.Repo),
			Version:   nonEmpty(u.Version),
			Partial:   trueOnly(u.Partial),
			Heuristic: trueOnly(u.Heuristic),
		}
	}
	return out
}

func actionsToDTO(actions []decisiontrace.Action) []restdtos.TurnStepAction {
	out := make([]restdtos.TurnStepAction, len(actions))
	for i, a := range actions {
		out[i] = restdtos.TurnStepAction{
			Class:     string(a.Class),
			Path:      nonEmpty(a.Path),
			Program:   nonEmpty(a.Program),
			Tool:      nonEmpty(a.Tool),
			Heuristic: trueOnly(a.Heuristic),
			Hmac:      nonEmpty(a.Digest),
		}
	}
	return out
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func trueOnly(b bool) *bool {
	if !b {
		return nil
	}
	return &b
}

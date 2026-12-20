package httpapi

import (
	"net/http"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// ListSessionTurns backs GET /api/sessions/{sessionID}/turns (technical
// plan §45.3, docs/DECISIONS.md): each turn's model, effort, plan
// mode and the runtime it was dispatched to, as the turn recorded them at
// dispatch. The web timeline's per-turn runtime line reads it.
//
// Its gate is GetSession's own, sessionReadGate, run through
// readableSession over the session alone, behind the same route group's
// sign-in (auth.Middleware, 401): a malformed id is 400 and an unknown
// session 404, and nothing else is refused -- whoever may read the session
// may read its turns.
//
// A runtime recorded as NULL stays null on the wire: a turn dispatched
// before migration 000190, or by a control plane that predates it, is "not
// recorded", never reconstructed (decision 11). A turn that ended without
// being dispatched -- refused at dispatch, whose refusal writes only its
// status and completion time (sessionactor's refuseAtDispatch), or
// cancelled or abandoned while pending -- keeps every dispatch column NULL:
// no dispatchedAt, no dispatchedMessageId, no runtime.
//
// Bounded by platform.MaxTurnsListed: it reads one turn more than it
// serves, to learn whether any was left out, and drops the oldest.
func ListSessionTurns(sessions *postgres.SessionStore, turns *postgres.TurnStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session, ctx, ok := readableSession(w, r, sessions)
		if !ok {
			return
		}
		rows, err := turns.ListForSessionRead(ctx, session.ID, platform.MaxTurnsListed+1)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: list session turns failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, sessionTurnsToDTO(rows, platform.MaxTurnsListed))
	}
}

// sessionTurnsToDTO serves at most limit of rows, which hold the newest
// turns oldest first: past limit it drops the oldest and says so.
func sessionTurnsToDTO(rows []sqlcgen.ListSessionTurnsRow, limit int) restdtos.ListSessionTurnsResponse {
	truncated := len(rows) > limit
	if truncated {
		rows = rows[len(rows)-limit:]
	}
	out := make([]restdtos.SessionTurn, len(rows))
	for i, row := range rows {
		out[i] = restdtos.SessionTurn{
			Id:                  row.ID.String(),
			Status:              restdtos.SessionTurnStatus(row.Status),
			CreatedAt:           row.CreatedAt.Time,
			DispatchedAt:        timestamptzPtr(row.DispatchedAt),
			DispatchedMessageId: row.DispatchedMessageID,
			ModelId:             row.ModelID,
			Effort:              row.Effort,
			PlanMode:            row.PlanMode,
			RuntimeName:         row.RuntimeName,
			RuntimeVersion:      row.RuntimeVersion,
			Router:              turnRouterDTO(row),
		}
	}
	return restdtos.ListSessionTurnsResponse{Turns: out, Truncated: truncated}
}

// turnRouterDTO is a turn's model router record (technical plan §50.6),
// nil when it recorded none: its mode is unset until the turn's first
// dispatch, and while the trigger is off.
func turnRouterDTO(row sqlcgen.ListSessionTurnsRow) *restdtos.SessionTurnRouter {
	if row.RouterMode == nil || row.RouterReason == nil {
		return nil
	}
	applied := row.RouterApplied != nil && *row.RouterApplied
	return &restdtos.SessionTurnRouter{
		Mode:              restdtos.TurnRouterRecordMode(*row.RouterMode),
		Applied:           applied,
		Reason:            restdtos.TurnRouterRecordReason(*row.RouterReason),
		PickModel:         row.RouterPickModel,
		PickEffort:        row.RouterPickEffort,
		ParametersVersion: row.RouterParametersVersion,
		RanModel:          row.RouterRanModel,
	}
}

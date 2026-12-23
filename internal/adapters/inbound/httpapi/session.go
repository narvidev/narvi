package httpapi

import (
	"encoding/json"
	"log/slog"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
)

// sessionToDTO converts a stored sqlcgen.Session row into its REST wire
// shape (restdtos.Session, contracts/rest/v1/dtos.schema.json). Explicit
// conversions are needed for the enum fields -- sqlcgen.SessionStatus/
// SessionSpawnSource and their restdtos counterparts are two DISTINCT
// named string types generated from two independent schemas (a Postgres
// enum vs a JSON Schema enum) that happen to share the same underlying
// type and allowed values, per this schema's own "Enums here MUST match
// the Postgres enums ... exactly" requirement -- and for failureReason/
// createdBy's own nullability representations (pgtype's own
// nullable-value convention vs restdtos' plain-pointer/wrapper-struct
// convention).
//
// sandboxStatus is always nil here -- see Session.sandboxStatus's own
// schema doc comment: GetSession (single-session view) deliberately never
// populates it, only ListSessions (sessionsToListDTO below) does. Every
// call site of THIS function is GetSession/CreateSession, never the list
// endpoint, so that omission is enforced by construction, not by a caller
// remembering to leave a field unset.
func sessionToDTO(s sqlcgen.Session) restdtos.Session {
	return sessionRowToDTO(s, nil)
}

// sessionRowToDTO is sessionToDTO's own shared core, parameterized on the
// sandbox status a caller already has in hand (nil when none, e.g. every
// sessionToDTO call site above) -- sessionsToListDTO (list.go) is the
// other, sandbox-status-bearing caller.
func sessionRowToDTO(s sqlcgen.Session, sandboxStatus *sqlcgen.SandboxStatus) restdtos.Session {
	var createdBy *string
	if s.CreatedBy.Valid {
		str := s.CreatedBy.String()
		createdBy = &str
	}

	var failureReason *restdtos.SessionFailureReason
	if s.FailureReason != nil {
		failureReason = &restdtos.SessionFailureReason{Value: string(*s.FailureReason)}
	}

	var sandboxStatusDTO *restdtos.SessionSandboxStatus
	if sandboxStatus != nil {
		sandboxStatusDTO = &restdtos.SessionSandboxStatus{Value: string(*sandboxStatus)}
	}

	return restdtos.Session{
		Id:            s.ID.String(),
		Title:         s.Title,
		Status:        restdtos.SessionStatus(s.Status),
		FailureReason: failureReason,
		Archived:      s.Archived,
		SpawnSource:   restdtos.SessionSpawnSource(s.SpawnSource),
		CreatedBy:     createdBy,
		CreatedAt:     s.CreatedAt.Time,
		UpdatedAt:     s.UpdatedAt.Time,
		Repos:         decodeSessionRepos(s.Repos),
		SandboxStatus: sandboxStatusDTO,
		// BuildModelId/BuildEffort (the plan-mode UI, §12.2 item 3): sessions.
		// build_model_id/build_effort were write-only via CreateSessionRequest
		// before this -- see restdtos.Session.buildModelId's own schema doc
		// comment for why this is a plain, direct passthrough exactly like
		// createdBy/repos above (a read-only addition to a DTO that predates
		// it, sourced from a column that already existed).
		BuildModelId: restdtos.SessionBuildModelId(s.BuildModelID),
		BuildEffort:  restdtos.SessionBuildEffort(s.BuildEffort),
		// Runtime (technical plan §45.3): sessions.agent_runtime, NOT NULL
		// since migrations/000192, so every session served names one.
		Runtime: s.AgentRuntime,
	}
}

// sessionReadDTO is GET /api/sessions/{sessionID}'s body (technical plan
// §13.3, §6.3): restdtos.Session with its creator, whose key is always
// present there, null when no person is named. The generated
// restdtos.Session.Creator is omitempty, which every other response that
// carries a Session needs (the key absent: the list, the create and its
// replay, through sessionToDTO and sessionRowToDTO, which never set it), so
// this read shadows it with a field of its own that is not: encoding/json
// keeps the shallower of two fields of one name. Written, never decoded
// (the embedded struct's UnmarshalJSON would ignore Creator).
type sessionReadDTO struct {
	restdtos.Session
	Creator *restdtos.SessionCreator `json:"creator"`
	// Routing is the model router's decision (technical plan §50.6),
	// always present on this read: null when the router never considered
	// the session.
	Routing *restdtos.SessionRouting `json:"routing"`
}

// sessionReadToDTO converts GetSessionWithCreator's row into
// sessionReadDTO: the session as sessionToDTO converts it, and its creator.
func sessionReadToDTO(row sqlcgen.GetSessionWithCreatorRow) sessionReadDTO {
	return sessionReadDTO{
		Session: sessionToDTO(row.Session),
		Creator: sessionCreatorDTO(row.Session.CreatedBy, row.CreatorDisplayName),
		Routing: sessionRoutingDTO(row),
	}
}

// sessionRoutingDTO is the model router's decision for the session read in
// GetSessionWithCreator's one statement (technical plan §50.6): nil (null
// on the wire) when the router never considered it.
func sessionRoutingDTO(row sqlcgen.GetSessionWithCreatorRow) *restdtos.SessionRouting {
	if row.RoutingMode == nil {
		return nil
	}
	out := &restdtos.SessionRouting{
		Mode:              restdtos.SessionRoutingDecisionMode(*row.RoutingMode),
		PickModel:         row.RoutingPickModel,
		PickEffort:        row.RoutingPickEffort,
		ParametersVersion: row.RoutingParametersVersion,
		Late:              row.RoutingLate != nil && *row.RoutingLate,
	}
	if row.RoutingReason != nil {
		out.Reason = &restdtos.SessionRoutingDecisionReason{Value: *row.RoutingReason}
	}
	if row.RoutingLevel != nil {
		out.Level = &restdtos.SessionRoutingDecisionLevel{Value: *row.RoutingLevel}
	}
	if row.RoutingPickSource != nil {
		out.Source = &restdtos.SessionRoutingDecisionSource{Value: *row.RoutingPickSource}
	}
	if len(row.RoutingCalibrated) > 0 {
		var c restdtos.SessionRoutingCalibrated
		if json.Unmarshal(row.RoutingCalibrated, &c) == nil {
			out.Calibrated = &c
		}
	}
	out.Rated = routingRated(row.RoutingRaw)
	if row.RoutingLabel != nil {
		out.Label = &restdtos.SessionRoutingDecisionLabel{Value: *row.RoutingLabel}
	}
	return out
}

// routingRated reports whether raw, a session's stored stated
// distribution, is one the router can read (modelrouter.Stated): only
// such a session can be labelled (technical plan §50.6).
func routingRated(raw []byte) bool {
	dist, ok := decodeRawDistribution(raw)
	if !ok {
		return false
	}
	_, stated := modelrouter.Stated(dist)
	return stated
}

// decodeRawDistribution decodes a stored stated distribution, false when
// none is stored or it does not decode as one number per key.
func decodeRawDistribution(raw []byte) (map[modelrouter.Level]float64, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	var dist map[modelrouter.Level]float64
	if err := json.Unmarshal(raw, &dist); err != nil || dist == nil {
		return nil, false
	}
	return dist, true
}

// sessionCreatorDTO names a session's creator by user id and display name,
// and by nothing else of their account: nil (null on the wire) when
// created_by is NULL, a session no person started or one whose creator was
// deleted. A disabled creator is still named: they did start the session
// (docs/DECISIONS.md). A non-NULL created_by with no display name cannot
// come out of GetSessionWithCreator's one statement, the foreign key
// holding the users row; it reads as no creator rather than a fabricated
// name.
func sessionCreatorDTO(createdBy pgtype.UUID, displayName *string) *restdtos.SessionCreator {
	if !createdBy.Valid || displayName == nil {
		return nil
	}
	return &restdtos.SessionCreator{UserId: createdBy.String(), DisplayName: *displayName}
}

// decodeSessionRepos unmarshals sessions.repos' own raw jsonb bytes
// (sqlcgen.Session.Repos, migrations/000018_session_repos.up.sql --
// "position 0 = primary; repos are always a list") into the wire shape.
// Every session row this codebase can produce today has a well-formed,
// non-null repos value (CreateSession's own COALESCE default is
// '[]'::jsonb, never SQL NULL, and CreateSession's own httpapi validation
// requires a non-empty repos on every NEW session) -- a decode failure
// here is therefore a genuine "this codebase wrote invalid jsonb into its
// own column" defect, not an expected input-validation case, so it
// degrades to an empty list (never a 500) with a logged warning rather
// than either panicking or silently pretending the failure never
// happened.
func decodeSessionRepos(raw []byte) []restdtos.AutomationReposElem {
	repos := []restdtos.AutomationReposElem{}
	if len(raw) == 0 {
		return repos
	}
	if err := json.Unmarshal(raw, &repos); err != nil {
		// No request-scoped ctx is threaded this deep (sessionToDTO/
		// sessionRowToDTO take none either) -- this is a defensive
		// fallback for a row this codebase should never actually write
		// (see this function's own top comment), not a request-scoped
		// error worth platform.Logger's correlation-id enrichment.
		slog.Default().Error("httpapi: session.repos is not valid JSON (corrupt row?)", "error", err)
		return []restdtos.AutomationReposElem{}
	}
	return repos
}

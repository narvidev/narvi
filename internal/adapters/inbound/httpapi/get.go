package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// GetSession backs GET /api/sessions/{sessionID} (§6.3): 400 on a
// malformed path segment (parseSessionID), 404 if a well-formed id has no
// matching row, else 200 with restdtos.Session.
func GetSession(sessions *postgres.SessionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		row, _, ok := readableSession(w, r, sessions)
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, sessionToDTO(row))
	}
}

// readableSession is GET /api/sessions/{sessionID}'s gate, behind the route
// group's sign-in, and the gate of every read that shares it
// (ListSessionTurns): 400 on a malformed path segment, 404 when the id
// names no session, 500 on a failed read, each written to w with ok false.
// Otherwise it returns the session and the request's context carrying its
// id. Whoever may read a session passes it.
func readableSession(w http.ResponseWriter, r *http.Request, sessions *postgres.SessionStore) (sqlcgen.Session, context.Context, bool) {
	sessionID, ok := parseSessionID(w, r)
	if !ok {
		return sqlcgen.Session{}, nil, false
	}
	ctx := platform.WithSessionID(r.Context(), sessionID.String())
	row, err := sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "session not found")
			return sqlcgen.Session{}, nil, false
		}
		platform.Logger(ctx).Error("httpapi: get session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return sqlcgen.Session{}, nil, false
	}
	return row, ctx, true
}

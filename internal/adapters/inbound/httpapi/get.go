package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/platform"
)

// GetSession backs GET /api/sessions/{sessionID} (§6.3): 400 on a
// malformed path segment (parseSessionID), 404 if a well-formed id has no
// matching row, else 200 with restdtos.Session and its creator
// (sessionReadDTO, §13.3). Its gate is readableSession's, run over a read
// of its own: the session and its creator's display name in one statement
// (SessionStore.GetWithCreator), where every other route sharing the gate
// reads the session alone.
func GetSession(sessions *postgres.SessionStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		row, _, ok := sessionReadGate(w, r, sessions.GetWithCreator)
		if !ok {
			return
		}
		writeJSON(w, http.StatusOK, sessionReadToDTO(row))
	}
}

// readableSession is sessionReadGate over the session alone, for the reads
// that share GET /api/sessions/{sessionID}'s gate without its creator
// (ListSessionTurns), behind the route group's sign-in: 400 on a malformed
// path segment, 404 when the id names no session, 500 on a failed read,
// each written to w with ok false. Otherwise it returns the session and the
// request's context carrying its id. Whoever may read a session passes it.
func readableSession(w http.ResponseWriter, r *http.Request, sessions *postgres.SessionStore) (sqlcgen.Session, context.Context, bool) {
	return sessionReadGate(w, r, sessions.Get)
}

// sessionReadGate is readableSession's gate over the read a route makes of
// the session: GetSession reads its creator with it, every other route the
// session alone. One function, so the gate's answers (400, 404, 500 and
// who passes) cannot differ between the routes that share it.
func sessionReadGate[T any](w http.ResponseWriter, r *http.Request, read func(context.Context, pgtype.UUID) (T, error)) (T, context.Context, bool) {
	var none T
	sessionID, ok := parseSessionID(w, r)
	if !ok {
		return none, nil, false
	}
	ctx := platform.WithSessionID(r.Context(), sessionID.String())
	row, err := read(ctx, sessionID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "session not found")
			return none, nil, false
		}
		platform.Logger(ctx).Error("httpapi: get session failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return none, nil, false
	}
	return row, ctx, true
}

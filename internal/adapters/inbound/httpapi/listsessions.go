package httpapi

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/sessionactor"
	"github.com/narvidev/narvi/internal/platform"
)

// listSessionsDefaultLimit / listSessionsMaxLimit bound ?limit= on
// ListSessions below -- mirrors ListEvents' own default/max convention
// one file over (events.go), though this endpoint has no existing sibling
// to match exactly since no session-list route existed before this Step
// (§12.2 item 1). No cursor pagination in this first cut -- see
// ListSessionsResponse's own schema doc comment (contracts/rest/v1/
// dtos.schema.json) for why: the sidebar this backs is not expected to
// need deep pagination yet, matching ArtifactsResponse/ListPlansResponse's
// own identical "expected to stay small, deepen later if that stops being
// true" precedent.
const (
	listSessionsDefaultLimit = 50
	listSessionsMaxLimit     = 200
)

// ListSessions backs GET /api/sessions?filter=mine|all&limit= (§6.3/§12.2
// item 1's own sidebar addition). filter defaults to "mine" --
// §12.2 item 1's own "'My sessions' = created or joined" definition,
// implemented by SessionStore.List's own mine_only join (see
// ListSessions' generated sqlc doc comment, sessions.sql.go, for the
// exact created_by-OR-participant logic). filter=all returns every
// unarchived session system-wide -- there is no per-session RBAC/
// visibility concept in this codebase today (httpapi/doc.go's own "every
// route ... 401 before reaching any handler, nothing narrower"), so this
// is a plain client-requested view, not a privilege escalation; any
// value other than "mine"/"all" is rejected with 400 rather than silently
// falling back to one or the other.
//
// Each row carries its session's activity, Session.activity (technical plan
// §43.20, §12.2 item 1): what GET /api/sessions/{sessionID}/status answers
// for that session, read at the list's own snapshot. The page and the
// activity facts of its sessions are read in ONE read-only transaction at
// repeatable read, as GetSessionResult reads its snapshot: BEGIN, the page
// (SessionStore.List), the facts of the page's ids in one statement
// (SessionStore.ActivityFactsFor: the status route's own SQL text, over a
// list of ids), COMMIT -- four statements whatever the page's size, never
// one per row -- so a row's status, sandboxStatus and activity come from
// one snapshot. Each row's values come from readActivity, the status
// route's own derivation, copied into restdtos.SessionListActivity
// (listActivityDTO). Nothing is stored, and who may list which sessions is
// unchanged. pool is the database the transaction runs on; sessions is
// bound to it per request (WithTx).
func ListSessions(pool *pgxpool.Pool, sessions *postgres.SessionStore, timeouts platform.Timeouts) http.HandlerFunc {
	bounds := statusBoundsFrom(timeouts)
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		userID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		mineOnly := true
		if raw := r.URL.Query().Get("filter"); raw != "" {
			switch raw {
			case "mine":
				mineOnly = true
			case "all":
				mineOnly = false
			default:
				writeError(w, http.StatusBadRequest, "filter must be \"mine\" or \"all\"")
				return
			}
		}

		limit := listSessionsDefaultLimit
		if raw := r.URL.Query().Get("limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed <= 0 {
				writeError(w, http.StatusBadRequest, "malformed limit")
				return
			}
			limit = parsed
			if limit > listSessionsMaxLimit {
				limit = listSessionsMaxLimit
			}
		}

		var page []sqlcgen.ListSessionsRow
		var facts []sqlcgen.GetSessionActivityFactsRow
		err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			st := sessions.WithTx(tx)
			var err error
			page, err = st.List(ctx, sqlcgen.ListSessionsParams{
				MineOnly: mineOnly,
				UserID:   userID,
				RowLimit: int32(limit),
			})
			if err != nil {
				return err
			}
			ids := make([]pgtype.UUID, len(page))
			for i, row := range page {
				ids[i] = row.Session.ID
			}
			facts, err = st.ActivityFactsFor(ctx, ids, sessionactor.ReviewAutoRetriggerBudget)
			return err
		})
		if err != nil {
			logger.Error("httpapi: list sessions failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		writeJSON(w, http.StatusOK, restdtos.ListSessionsResponse{Sessions: listSessionsDTO(logger, page, facts, bounds)})
	}
}

// listSessionsDTO renders a page and its sessions' activity facts, read in
// one snapshot, as the list's rows: each session as sessionRowToDTO renders
// it, with its activity (listActivityDTO over readActivity). A session the
// page holds is always among the facts: both statements read one
// repeatable-read snapshot, so a session deleted between them is still
// there for the second, and the facts statement filters on nothing but the
// ids. Were one missing anyway, or its facts unreadable -- this build's
// defect either way -- its row is served without the key, as a binary that
// predates the field serves every row, and the defect is logged; the rest
// of the page stands.
func listSessionsDTO(logger *slog.Logger, page []sqlcgen.ListSessionsRow, facts []sqlcgen.GetSessionActivityFactsRow, bounds statusBounds) []restdtos.Session {
	byID := make(map[pgtype.UUID]sqlcgen.GetSessionActivityFactsRow, len(facts))
	for _, row := range facts {
		byID[row.SessionID] = row
	}
	wire := make([]restdtos.Session, len(page))
	for i, row := range page {
		wire[i] = sessionRowToDTO(row.Session, row.SandboxStatus)
		f, ok := byID[row.Session.ID]
		if !ok {
			logger.Error("httpapi: a listed session has no activity facts in the list's snapshot", "session_id", row.Session.ID.String())
			continue
		}
		reading, err := readActivity(f, bounds)
		if err != nil {
			logger.Error("httpapi: a listed session's activity facts are unreadable", "session_id", row.Session.ID.String(), "error", err)
			continue
		}
		wire[i].Activity = listActivityDTO(reading)
	}
	return wire
}

// listActivityDTO is Session.activity on the list: the status chip's
// inputs from readActivity's reading, the values the status route renders
// from the same reading (sessionActivityToDTO: activity, awaitingDTO's
// kind, lastRunDTO's outcome and reason), copied into the list's own
// generated types. No rule is applied here.
func listActivityDTO(reading activityReading) *restdtos.SessionListActivity {
	out := &restdtos.SessionListActivity{Activity: restdtos.SessionListActivityActivity(reading.activity)}
	if reading.gate != nil {
		out.Awaiting = &restdtos.SessionListActivityAwaiting{Kind: restdtos.SessionListActivityAwaitingKind(reading.gate.kind)}
	}
	if run := reading.lastRun; run != nil {
		out.LastRun = &restdtos.SessionListActivityLastRun{Outcome: restdtos.SessionListActivityLastRunOutcome(run.outcome)}
		if run.failureReason != nil {
			out.LastRun.FailureReason = &restdtos.SessionListActivityLastRunFailureReason{Value: *run.failureReason}
		}
	}
	return out
}

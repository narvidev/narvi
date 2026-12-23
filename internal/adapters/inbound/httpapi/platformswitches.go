// This file (platformswitches.go) implements the operator action behind
// technical plan §40.2's amendment: an administrator turns a platform
// switch off at runtime, with a reason, and clears it, with no restart.
//
//   - GET  /api/platform-switches                  (every switch, every signed-in role)
//   - POST /api/platform-switches/{switch}/off     (turn it off, with a reason; admin only)
//   - POST /api/platform-switches/{switch}/clear   (clear its off; admin only)
//
// A runtime off is a row of platform_switch_off (migrations/000183). Every
// gate reads it on every request or delivery through
// internal/app/platformswitch.Reader; this file only writes it. There is
// no "on": a clear deletes the row and returns the switch to the
// environment's value, never beyond it, so a switch the environment has off
// stays off whatever an administrator does here.
//
// Reading is open to every role (authz.ActionViewSessions), so anyone can
// see why a surface is quiet; writing is authz.ActionManagePlatformSwitches,
// admin only (§13.3), from an interactive session: the routes sit behind
// the cookie-only auth.Middleware, and each write also refuses a request
// carrying an MCP grant, so an agent-held credential is refused even if it
// ever reaches that gate. Each change and its audit_log row
// (platform_switch.turned_off, platform_switch.cleared, resource
// platform/<switch>) commit together, as the freeze's do
// (autonomyfreeze.go): an audit insert that fails changes nothing. A
// second off answers 409 and keeps the first; clearing a switch that is
// not off answers 409 too. Neither write reads the switches through a
// gate.

package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/platformswitch"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit_log names of a switch's two changes (§40.2's amendment). The
// resource is platform/<switch>, beside the freeze's platform/autonomy.
const (
	auditActionPlatformSwitchTurnedOff = "platform_switch.turned_off"
	auditActionPlatformSwitchCleared   = "platform_switch.cleared"
)

// maxPlatformSwitchReasonChars is the longest reason an off keeps, in
// characters after trimming: platform_switch_off_reason's own bound,
// enforced here first so a caller gets a 400 that says so.
const maxPlatformSwitchReasonChars = 500

// PlatformSwitchesDeps is what the three routes read and write.
type PlatformSwitchesDeps struct {
	Pool     *pgxpool.Pool
	Settings *postgres.PlatformSettingsStore
	AuditLog *postgres.AuditLogStore
	// Configured is each switch's environment value on this replica
	// (platformswitch.Configured): what a clear returns to, and what the
	// GET reports as configured.
	Configured map[platformswitch.Switch]bool
}

// GetPlatformSwitches backs GET /api/platform-switches: 403 unless the
// caller passes authz.ActionViewSessions (every signed-in role); 200 with
// restdtos.PlatformSwitches otherwise, every switch in display order.
func GetPlatformSwitches(deps PlatformSwitchesDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !authorize(w, r, authz.ActionViewSessions, authz.Resource{}) {
			return
		}
		offs, err := deps.Settings.GetPlatformSwitchOffs(ctx)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: get platform switches failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, platformSwitchesDTO(offs, deps.Configured))
	}
}

// platformSwitchWrite is the refusals both writes share, in order: 403
// unless the caller passes authz.ActionManagePlatformSwitches (admin
// only); 403 when the request carries an MCP grant -- an agent-held
// credential never changes a switch; 404 for a switch this server does not
// know; 409 for one an administrator may not change at runtime
// (platformswitch.Writable). It returns the switch and the acting user, or
// false once it has answered.
func platformSwitchWrite(w http.ResponseWriter, r *http.Request) (platformswitch.Switch, bool) {
	if !authorize(w, r, authz.ActionManagePlatformSwitches, authz.Resource{}) {
		return "", false
	}
	if _, ok := platform.MCPGrantFromContext(r.Context()); ok {
		writeError(w, http.StatusForbidden, "a platform switch is changed only from an interactive session")
		return "", false
	}
	s, ok := platformswitch.Parse(chi.URLParam(r, "switch"))
	if !ok {
		writeError(w, http.StatusNotFound, "unknown platform switch")
		return "", false
	}
	if !platformswitch.Writable(s) {
		writeError(w, http.StatusConflict, "this platform switch cannot be changed at runtime yet")
		return "", false
	}
	return s, true
}

// PostTurnPlatformSwitchOff backs POST /api/platform-switches/{switch}/off:
// platformSwitchWrite's refusals; 400 for a reason blank, longer than 500
// characters after trimming, or holding a NUL byte
// (restdtos.TurnPlatformSwitchOffRequest); 409 when the switch is already
// off (the first off is kept); otherwise the off and its
// platform_switch.turned_off audit row commit together, and 200 answers
// every switch. Every gate reads it on its next request, on every replica.
// A switch the environment already has off may be turned off too: it only
// narrows.
func PostTurnPlatformSwitchOff(deps PlatformSwitchesDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		s, ok := platformSwitchWrite(w, r)
		if !ok {
			return
		}
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		// Decoded into a local shape, as PostFreezeAutonomy does: a missing,
		// empty or blank reason is the same "reason is required".
		r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		var body struct {
			Reason *string `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}
		reason := ""
		if body.Reason != nil {
			reason = strings.TrimSpace(*body.Reason)
		}
		if reason == "" {
			writeError(w, http.StatusBadRequest, "reason is required")
			return
		}
		if utf8.RuneCountInString(reason) > maxPlatformSwitchReasonChars {
			writeError(w, http.StatusBadRequest, "reason must be at most 500 characters")
			return
		}
		if containsNULByte(reason) {
			writeError(w, http.StatusBadRequest, "reason must not contain a NUL byte")
			return
		}

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: turn platform switch off: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		txSettings := deps.Settings.WithTx(tx)
		if _, err := txSettings.TurnSwitchOff(ctx, string(s), actorUserID, reason); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusConflict, "this platform switch is already off")
				return
			}
			logger.Error("httpapi: turn platform switch off: write failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		implies := make([]string, 0)
		for _, t := range platformswitch.Implies(s) {
			implies = append(implies, string(t))
		}
		if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actorUserID, auditActionPlatformSwitchTurnedOff, auditResourceTypePlatform, string(s), map[string]any{
			"switch":     string(s),
			"reason":     reason,
			"configured": deps.Configured[s],
			"implies":    implies,
		}); err != nil {
			logger.Error("httpapi: turn platform switch off: record audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		offs, err := txSettings.GetPlatformSwitchOffs(ctx)
		if err != nil {
			logger.Error("httpapi: turn platform switch off: read back failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: turn platform switch off: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		logger.Info("httpapi: platform switch turned off", "switch", string(s), "actor_user_id", actorUserID.String())
		writeJSON(w, http.StatusOK, platformSwitchesDTO(offs, deps.Configured))
	}
}

// PostClearPlatformSwitch backs POST /api/platform-switches/{switch}/clear
// (no body): platformSwitchWrite's refusals; 409 when the switch is not
// off; otherwise its off is cleared and a platform_switch.cleared audit row
// naming what was cleared -- when, by whom, why, for how long, and the
// environment's value it returns to -- commits with it, and 200 answers
// every switch. The switch returns to the environment's value, never
// beyond it.
func PostClearPlatformSwitch(deps PlatformSwitchesDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		s, ok := platformSwitchWrite(w, r)
		if !ok {
			return
		}
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: clear platform switch: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		txSettings := deps.Settings.WithTx(tx)
		cleared, err := txSettings.ClearSwitch(ctx, string(s))
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusConflict, "this platform switch is not off")
				return
			}
			logger.Error("httpapi: clear platform switch: write failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actorUserID, auditActionPlatformSwitchCleared, auditResourceTypePlatform, string(s),
			clearedSwitchAuditDetail(s, cleared, deps.Configured[s])); err != nil {
			logger.Error("httpapi: clear platform switch: record audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		offs, err := txSettings.GetPlatformSwitchOffs(ctx)
		if err != nil {
			logger.Error("httpapi: clear platform switch: read back failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: clear platform switch: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		logger.Info("httpapi: platform switch cleared", "switch", string(s), "actor_user_id", actorUserID.String())
		writeJSON(w, http.StatusOK, platformSwitchesDTO(offs, deps.Configured))
	}
}

// clearedSwitchAuditDetail is the platform_switch.cleared audit row's
// detail: the off that was cleared -- when it was set, by whom (null when
// that is not on record), why -- how long it held, in whole seconds on the
// database's clock (ClearPlatformSwitch's off_seconds), and the
// environment's value the switch returns to.
func clearedSwitchAuditDetail(s platformswitch.Switch, cleared sqlcgen.ClearPlatformSwitchRow, configured bool) map[string]any {
	detail := map[string]any{
		"switch":        string(s),
		"turned_off_at": nil,
		"turned_off_by": nil,
		"reason":        cleared.Reason,
		"off_seconds":   cleared.OffSeconds,
		"configured":    configured,
	}
	if cleared.TurnedOffAt.Valid {
		detail["turned_off_at"] = cleared.TurnedOffAt.Time
	}
	if cleared.TurnedOffBy.Valid {
		detail["turned_off_by"] = cleared.TurnedOffBy.String()
	}
	return detail
}

// platformSwitchesDTO maps the runtime offs in force and each switch's
// environment value onto restdtos.PlatformSwitches: every switch, in
// display order, effective only when configured and neither turned off nor
// implied off -- the same fold every gate acts on, here over a read that
// succeeded.
func platformSwitchesDTO(rows []sqlcgen.GetPlatformSwitchOffsRow, configured map[platformswitch.Switch]bool) restdtos.PlatformSwitches {
	byName := make(map[platformswitch.Switch]sqlcgen.GetPlatformSwitchOffsRow, len(rows))
	names := make([]string, 0, len(rows))
	for _, row := range rows {
		if s, ok := platformswitch.Parse(row.Switch); ok {
			byName[s] = row
		}
		names = append(names, row.Switch)
	}
	offs := platformswitch.OffsOf(names)

	all := platformswitch.All()
	out := restdtos.PlatformSwitches{Switches: make([]restdtos.PlatformSwitch, 0, len(all))}
	for _, s := range all {
		dto := restdtos.PlatformSwitch{
			Name:       restdtos.PlatformSwitchName(s),
			Configured: configured[s],
			TurnedOff:  offs[s],
			Effective:  platformswitch.Effective(s, configured[s], offs, true),
		}
		if by, ok := platformswitch.ImpliedOffBy(s, offs); ok {
			dto.ImpliedOffBy = &restdtos.PlatformSwitchImpliedOffBy{Value: string(by)}
		}
		if row, ok := byName[s]; ok {
			if row.TurnedOffAt.Valid {
				at := row.TurnedOffAt.Time
				dto.TurnedOffAt = &at
			}
			if row.TurnedOffBy.Valid {
				id := row.TurnedOffBy.String()
				dto.TurnedOffByUserId = &id
				dto.TurnedOffByDisplayName = row.TurnedOffByDisplayName
			}
			reason := row.Reason
			dto.Reason = &reason
		}
		out.Switches = append(out.Switches, dto)
	}
	return out
}

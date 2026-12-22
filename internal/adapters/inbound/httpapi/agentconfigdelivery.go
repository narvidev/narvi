// This file (agentconfigdelivery.go) is the agent configuration documents'
// delivery to the sandbox agent (technical plan §27.2, docs/DECISIONS.md
// "The configuration documents on pi: the delivery"): POST
// /sessions/{sessionID}/agent-config, a sandbox-to-control-plane route
// outside /api and outside auth.Middleware, authenticated as every other
// delivery route is (opencodeconfigdelivery.go, whose handshake this one
// repeats step for step):
//
//  1. sessionID does not parse as a UUID -> 404.
//  2. Authorization: Bearer <token> missing or malformed -> 401, before
//     the sandbox row is read.
//  3. No sandbox row for sessionID -> 404.
//  4. sandbox.IsDeadSandboxStatus -> 410.
//  5. X-Sandbox-Gen missing, malformed or not the sandbox's gen -> 403.
//  6. The token fails verifySandboxBearerToken -> 401.
//  7. A pull request's review session (a github_pr_sessions claim names
//     it) -> 200 with neither document, the table never read: a review
//     session loads no MCP server and no extra instruction (§27.2).
//     A claim read that fails is a 500, never "no claim", which would
//     deliver.
//  8. Otherwise -> 200 with the global document and the session's
//     environment's, each present or absent; the sandbox agent merges
//     them (agentconfig.Merge) and resolves a secret reference against the
//     sandbox secrets it already holds, so no secret's value travels here.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/sandbox"
	"github.com/narvidev/narvi/internal/platform"
)

// agentConfigDeliveryResponse is the route's answer: the global document
// and the session's environment's, each left out when there is none.
type agentConfigDeliveryResponse struct {
	Global      json.RawMessage `json:"global,omitempty"`
	Environment json.RawMessage `json:"environment,omitempty"`
}

// PRClaimReader reads the pull request claim naming a session, as
// postgres.GitHubPRSessionStore does: pgx.ErrNoRows when none names it.
type PRClaimReader interface {
	GetBySessionID(ctx context.Context, sessionID pgtype.UUID) (sqlcgen.GithubPrSession, error)
}

// AgentConfigDelivery backs POST /sessions/{sessionID}/agent-config (this
// file's top comment).
func AgentConfigDelivery(
	sessions *postgres.SessionStore,
	sandboxes *postgres.SandboxStore,
	prSessions PRClaimReader,
	configs *postgres.AgentConfigStore,
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()

		var sessionID pgtype.UUID
		if err := sessionID.Scan(chi.URLParam(r, "sessionID")); err != nil {
			writeError(w, http.StatusNotFound, "session not found")
			return
		}
		ctx = platform.WithSessionID(ctx, sessionID.String())
		logger := platform.Logger(ctx)

		token, ok := bearerTokenFromHeader(r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "missing or malformed authorization header")
			return
		}

		sandboxRow, err := sandboxes.Get(ctx, sessionID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "session not found")
				return
			}
			logger.Error("httpapi: agent-config: get sandbox failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if sandbox.IsDeadSandboxStatus(sandbox.State(sandboxRow.Status)) {
			writeError(w, http.StatusGone, "session stopped")
			return
		}
		presentedGen, genErr := strconv.Atoi(r.Header.Get("X-Sandbox-Gen"))
		if genErr != nil || presentedGen != int(sandboxRow.Gen) {
			logger.Warn("httpapi: agent-config: rejecting: gen mismatch",
				"presented_gen_header", r.Header.Get("X-Sandbox-Gen"), "sandbox_gen", sandboxRow.Gen)
			writeError(w, http.StatusForbidden, "no usable agent config for this session")
			return
		}
		if !verifySandboxBearerToken(token, sandboxRow.TokenHash) {
			writeError(w, http.StatusUnauthorized, "invalid sandbox token")
			return
		}

		// A review session gets neither document (this file's top
		// comment, outcome 7).
		switch _, err := prSessions.GetBySessionID(ctx, sessionID); {
		case err == nil:
			logger.Info("httpapi: agent-config: delivering none: a review session loads no MCP server and no extra instruction")
			writeJSON(w, http.StatusOK, agentConfigDeliveryResponse{})
			return
		case errors.Is(err, pgx.ErrNoRows):
		default:
			logger.Error("httpapi: agent-config: read the session's pull request claim failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		sessionRow, err := sessions.Get(ctx, sessionID)
		if err != nil {
			logger.Error("httpapi: agent-config: get session failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		var environmentID *string
		if sessionRow.EnvironmentID.Valid {
			id := sessionRow.EnvironmentID.String()
			environmentID = &id
		}
		rows, err := configs.ListForDelivery(ctx, environmentID)
		if err != nil {
			logger.Error("httpapi: agent-config: list documents failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		var resp agentConfigDeliveryResponse
		for _, row := range rows {
			switch row.Scope {
			case string(restdtos.AgentConfigScopeGlobal):
				resp.Global = json.RawMessage(row.Document)
			case string(restdtos.AgentConfigScopeEnvironment):
				resp.Environment = json.RawMessage(row.Document)
			}
		}
		writeJSON(w, http.StatusOK, resp)
	}
}

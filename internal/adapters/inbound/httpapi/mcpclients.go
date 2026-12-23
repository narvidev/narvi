package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/mcpclient"
	"github.com/narvidev/narvi/internal/platform"
)

// mcpClientIDPrefix marks a pre-registered MCP client's public client_id
// (technical plan §43.15). A client_id is an identifier, never a secret.
const mcpClientIDPrefix = "narvi_mcp_c_"

// mcpClientToDTO renders one mcp_oauth_clients row.
func mcpClientToDTO(c sqlcgen.McpOauthClient) restdtos.MCPClient {
	dto := restdtos.MCPClient{
		Id:           c.ID.String(),
		ClientId:     c.ClientID,
		ClientName:   c.ClientName,
		Kind:         restdtos.MCPClientKind(c.Kind),
		RedirectUris: nonNilStrings(c.RedirectUris),
		ClientUri:    restdtos.MCPClientClientUri(c.ClientUri),
		CreatedAt:    c.CreatedAt.Time,
	}
	if c.DisabledAt.Valid {
		disabled := c.DisabledAt.Time
		dto.DisabledAt = &disabled
	}
	return dto
}

// ListMCPClients backs GET /api/mcp-clients (technical plan §43.15): every
// registered MCP client, oldest first. Admin only
// (authz.ActionManageIntegrations): which apps may ask this deployment's
// users for access is an integration decision.
func ListMCPClients(clients *postgres.MCPOAuthClientStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r, authz.ActionManageIntegrations, authz.Resource{}) {
			return
		}
		rows, err := clients.List(r.Context())
		if err != nil {
			platform.Logger(r.Context()).Error("httpapi: list mcp clients failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		out := make([]restdtos.MCPClient, 0, len(rows))
		for _, row := range rows {
			out = append(out, mcpClientToDTO(row))
		}
		writeJSON(w, http.StatusOK, restdtos.ListMCPClientsResponse{Clients: out})
	}
}

// CreateMCPClient backs POST /api/mcp-clients (technical plan §43.15):
// pre-register an MCP client. The server generates the public client_id;
// every redirect URI must pass internal/domain/mcpclient's rule -- the
// SAME rule the authorization endpoint matches against, so no URI is ever
// stored that consent could not use -- and the name must be displayable
// as-is on the consent page. Admin only (authz.ActionManageIntegrations).
// Audited as mcp_client.created in the same transaction.
func CreateMCPClient(pool *pgxpool.Pool, clients *postgres.MCPOAuthClientStore, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r, authz.ActionManageIntegrations, authz.Resource{}) {
			return
		}
		ctx := r.Context()
		logger := platform.Logger(ctx)
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		var req restdtos.CreateMCPClientRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}
		name, err := mcpclient.ValidateClientName(req.ClientName)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if len(req.RedirectUris) == 0 || len(req.RedirectUris) > mcpclient.MaxRedirectURIs {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("between 1 and %d redirect URIs are required", mcpclient.MaxRedirectURIs))
			return
		}
		seen := make(map[string]bool, len(req.RedirectUris))
		redirects := make([]string, 0, len(req.RedirectUris))
		for _, uri := range req.RedirectUris {
			if err := mcpclient.ValidateRedirectURI(uri); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			if !seen[uri] {
				seen[uri] = true
				redirects = append(redirects, uri)
			}
		}
		var clientURI *string
		if req.ClientUri != nil && *req.ClientUri != "" {
			if err := mcpclient.ValidateClientURI(*req.ClientUri); err != nil {
				writeError(w, http.StatusBadRequest, err.Error())
				return
			}
			clientURI = req.ClientUri
		}

		suffix, err := platform.GenerateToken()
		if err != nil {
			logger.Error("httpapi: create mcp client: generate client id failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: create mcp client: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		row, err := clients.WithTx(tx).Create(ctx, sqlcgen.CreateMCPOAuthClientParams{
			ClientID:     mcpClientIDPrefix + suffix,
			Kind:         sqlcgen.McpOauthClientKindPreregistered,
			ClientName:   name,
			ClientUri:    clientURI,
			RedirectUris: redirects,
			CreatedBy:    actorUserID,
		})
		if err != nil {
			logger.Error("httpapi: create mcp client: insert failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := recordAuditLog(ctx, auditLog.WithTx(tx), actorUserID, "mcp_client.created", "mcp_client", row.ID.String(), map[string]any{
			"client_id":     row.ClientID,
			"client_name":   row.ClientName,
			"redirect_uris": redirects,
		}); err != nil {
			logger.Error("httpapi: create mcp client: record audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: create mcp client: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusCreated, mcpClientToDTO(row))
	}
}

// DeleteMCPClient backs DELETE /api/mcp-clients/{clientID} (technical plan
// §43.15, clientID = the client's internal id): removes the client and, by
// cascade, every authorization, pending request, code, access token and
// refresh token issued to it -- each affected user's client is refused on
// its very next /mcp call. Admin only (authz.ActionManageIntegrations). Audited in the
// same transaction: mcp_client.deleted, plus one mcp_authorization.revoked
// (reason "client_deleted") per authorization the deletion took with it,
// attributed to the administrator who deleted the client.
func DeleteMCPClient(pool *pgxpool.Pool, clients *postgres.MCPOAuthClientStore, grants *postgres.MCPOAuthGrantStore, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r, authz.ActionManageIntegrations, authz.Resource{}) {
			return
		}
		ctx := r.Context()
		logger := platform.Logger(ctx)
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}
		clientID, ok := parseUUIDParam(w, r, "clientID", "malformed client id")
		if !ok {
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: delete mcp client: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		// Lock the client row first, FOR UPDATE, and hold it until this
		// transaction ends: parent before child, the one lock order every
		// transaction on these tables follows (the top of
		// postgres/mcpoauthgrant_store.go, technical plan §43.16). Every
		// consent decision and code exchange takes this row FOR KEY SHARE
		// before touching anything under it, so one that got there first
		// has committed (its grant or token is in the list below and the
		// cascade) or rolled back by the time this returns, and one that
		// arrives later waits until the client is gone and then issues
		// nothing (a bare grant insert fails its foreign key). Without the
		// lock, a grant committed between the list and the cascade would be
		// deleted with no revocation audit row.
		if _, err := clients.WithTx(tx).Lock(ctx, clientID); errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "client not found")
			return
		} else if err != nil {
			logger.Error("httpapi: delete mcp client: lock client failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		affected, err := grants.WithTx(tx).ListGrantsForClient(ctx, clientID)
		if err != nil {
			logger.Error("httpapi: delete mcp client: list grants failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		deleted, err := clients.WithTx(tx).Delete(ctx, clientID)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "client not found")
			return
		}
		if err != nil {
			logger.Error("httpapi: delete mcp client: delete failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		audit := auditLog.WithTx(tx)
		if err := recordAuditLog(ctx, audit, actorUserID, "mcp_client.deleted", "mcp_client", deleted.ID.String(), map[string]any{
			"client_id":              deleted.ClientID,
			"client_name":            deleted.ClientName,
			"revoked_authorizations": len(affected),
		}); err != nil {
			logger.Error("httpapi: delete mcp client: record audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		for _, g := range affected {
			if err := recordAuditLog(ctx, audit, actorUserID, "mcp_authorization.revoked", "mcp_authorization", g.ID.String(), map[string]any{
				"reason":         "client_deleted",
				"target_user_id": g.UserID.String(),
				"client_id":      deleted.ClientID,
				"client_name":    deleted.ClientName,
			}); err != nil {
				logger.Error("httpapi: delete mcp client: record revocation audit failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: delete mcp client: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

// DisableMCPClient backs POST /api/mcp-clients/{clientID}/disable
// (technical plan §43.15, clientID = the client's internal id): the
// operator's cut-off of one client of any kind, short of deleting it. From
// its next request the client is refused wherever a client acts -- the
// authorization endpoint and both consent routes show an error page and
// never redirect, the token endpoint answers invalid_client by code and by
// refresh, and every /mcp call with one of its tokens is 401 -- while it
// may still give its tokens back (POST /oauth/revoke). Nothing is deleted:
// every authorization stays listed, and each user can still revoke theirs.
// The row is the durable block a deletion is not: the unused-client sweep
// never deletes a disabled client, and a disabled metadata-document
// client's document is never fetched again, so the app cannot come back
// under the same URL. It blocks that URL only: whoever controls the
// document's host can publish it under another URL, which registers as a
// new client while metadata documents are on. A dynamically registered app
// can still register afresh, under a new client_id, while dynamic
// registration is on. There is no block by host. Admin
// only (authz.ActionManageIntegrations); 404 for no such client, 409 for
// one already disabled. Audited as mcp_client.disabled in the same
// transaction. Answers the client as it now stands.
func DisableMCPClient(pool *pgxpool.Pool, clients *postgres.MCPOAuthClientStore, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return setMCPClientDisabled(pool, clients, auditLog, true)
}

// EnableMCPClient backs POST /api/mcp-clients/{clientID}/enable (technical
// plan §43.15): undoes DisableMCPClient. The client carries on with
// whatever it still holds -- what lapsed meanwhile stays lapsed -- with no
// new consent. Admin only (authz.ActionManageIntegrations); 404 for no such
// client, 409 for one not disabled. Audited as mcp_client.enabled in the
// same transaction.
func EnableMCPClient(pool *pgxpool.Pool, clients *postgres.MCPOAuthClientStore, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return setMCPClientDisabled(pool, clients, auditLog, false)
}

// setMCPClientDisabled is DisableMCPClient (disable) and EnableMCPClient
// (!disable): one statement changes the row (queries/mcp_oauth_clients.sql:
// one row lock, the client's), then its audit row, in one transaction --
// whose foreign-key check takes the acting administrator's users row FOR
// KEY SHARE, the client still held (the lock order at the top of
// postgres/mcpoauthgrant_store.go).
func setMCPClientDisabled(pool *pgxpool.Pool, clients *postgres.MCPOAuthClientStore, auditLog *postgres.AuditLogStore, disable bool) http.HandlerFunc {
	verb, action, unchanged := "enable", "mcp_client.enabled", "client is not disabled"
	if disable {
		verb, action, unchanged = "disable", "mcp_client.disabled", "client is already disabled"
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r, authz.ActionManageIntegrations, authz.Resource{}) {
			return
		}
		ctx := r.Context()
		logger := platform.Logger(ctx)
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}
		clientID, ok := parseUUIDParam(w, r, "clientID", "malformed client id")
		if !ok {
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: "+verb+" mcp client: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		store := clients.WithTx(tx)
		var row sqlcgen.McpOauthClient
		if disable {
			row, err = store.Disable(ctx, clientID)
		} else {
			row, err = store.Enable(ctx, clientID)
		}
		if errors.Is(err, pgx.ErrNoRows) {
			// No row changed: no such client, or one already in the state
			// asked for.
			if _, gerr := store.GetByID(ctx, clientID); errors.Is(gerr, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "client not found")
			} else if gerr != nil {
				logger.Error("httpapi: "+verb+" mcp client: get client failed", "error", gerr)
				writeError(w, http.StatusInternalServerError, "internal error")
			} else {
				writeError(w, http.StatusConflict, unchanged)
			}
			return
		}
		if err != nil {
			logger.Error("httpapi: "+verb+" mcp client: update failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := recordAuditLog(ctx, auditLog.WithTx(tx), actorUserID, action, "mcp_client", row.ID.String(), map[string]any{
			"client_id":   row.ClientID,
			"client_name": row.ClientName,
			"kind":        string(row.Kind),
		}); err != nil {
			logger.Error("httpapi: "+verb+" mcp client: record audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: "+verb+" mcp client: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, mcpClientToDTO(row))
	}
}

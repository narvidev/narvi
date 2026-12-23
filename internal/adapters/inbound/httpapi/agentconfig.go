// This file (agentconfig.go) is the agent configuration documents'
// management surface (technical plan §27.2, docs/DECISIONS.md "The
// configuration documents on pi"): the MCP servers a session's agent may
// call and extra instructions appended to its own, whatever runtime runs
// it, one document at the global scope and at most one per environment
// (agent_configs, migrations/000215_agent_configs.up.sql).
//
//   - GET/PUT/DELETE /api/agent-config                              (authz.ActionManageGlobalSecrets, admin only)
//   - GET/PUT/DELETE /api/environments/{environmentID}/agent-config (authz.ActionManageEnvSecrets, maintainers and admins)
//
// The scopes and actions are those of the OpenCode configuration routes
// (opencodeconfig.go), which this document replaces for pi. PUT creates or
// replaces the scope's document; GET and DELETE answer 404 when there is
// none. A document is checked against its closed shape
// (internal/domain/agentconfig.Parse) and stored as its canonical
// encoding; a refusal is a 400 naming where the document is wrong. GET
// returns it in full: nothing in it is secret.
//
// A write is an administrator's or a maintainer's act from an interactive
// session: the routes sit behind the cookie-only auth.Middleware, and each
// write also refuses a request carrying an MCP grant, so an agent-held
// credential never changes what every agent runs, even if it ever reaches
// that gate. Each write and its audit_log row (agent_config.set,
// agent_config.deleted, resource agent_config/<id>) commit together: an
// audit insert that fails changes nothing.

package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/domain/agentconfig"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit_log names of an agent configuration's writes.
const (
	auditResourceTypeAgentConfig  = "agent_config"
	auditActionAgentConfigSet     = "agent_config.set"
	auditActionAgentConfigDeleted = "agent_config.deleted"
)

// agentConfigInteractiveOnlyMessage is the 403 a write carrying an MCP
// grant answers.
const agentConfigInteractiveOnlyMessage = "an agent configuration is changed only from an interactive session"

// AgentConfigDeps is what the agent configuration routes read and write.
type AgentConfigDeps struct {
	Pool     *pgxpool.Pool
	Configs  *postgres.AgentConfigStore
	AuditLog *postgres.AuditLogStore
}

// agentConfigScope names one document: an environment's, or the global one
// when environmentID is nil.
type agentConfigScope struct {
	environmentID *string
}

func (s agentConfigScope) name() string {
	if s.environmentID == nil {
		return string(restdtos.AgentConfigScopeGlobal)
	}
	return string(restdtos.AgentConfigScopeEnvironment)
}

func (s agentConfigScope) notFound() string {
	if s.environmentID == nil {
		return "no global agent config configured"
	}
	return "no agent config configured for this environment"
}

// agentConfigScopeOf authorizes a request for its route's scope and reads
// that scope, or answers and returns false.
type agentConfigScopeOf func(w http.ResponseWriter, r *http.Request) (agentConfigScope, bool)

func globalAgentConfigScope(w http.ResponseWriter, r *http.Request) (agentConfigScope, bool) {
	if !authorize(w, r, authz.ActionManageGlobalSecrets, authz.Resource{}) {
		return agentConfigScope{}, false
	}
	return agentConfigScope{}, true
}

func environmentAgentConfigScope(w http.ResponseWriter, r *http.Request) (agentConfigScope, bool) {
	if !authorize(w, r, authz.ActionManageEnvSecrets, authz.Resource{}) {
		return agentConfigScope{}, false
	}
	environmentID, ok := environmentIDFromRoute(w, r)
	if !ok {
		return agentConfigScope{}, false
	}
	return agentConfigScope{environmentID: &environmentID}, true
}

// GetGlobalAgentConfig backs GET /api/agent-config.
func GetGlobalAgentConfig(deps AgentConfigDeps) http.HandlerFunc {
	return getAgentConfig(deps, globalAgentConfigScope)
}

// PutGlobalAgentConfig backs PUT /api/agent-config.
func PutGlobalAgentConfig(deps AgentConfigDeps) http.HandlerFunc {
	return putAgentConfig(deps, globalAgentConfigScope)
}

// DeleteGlobalAgentConfig backs DELETE /api/agent-config.
func DeleteGlobalAgentConfig(deps AgentConfigDeps) http.HandlerFunc {
	return deleteAgentConfig(deps, globalAgentConfigScope)
}

// GetEnvironmentAgentConfig backs GET /api/environments/{environmentID}/agent-config.
func GetEnvironmentAgentConfig(deps AgentConfigDeps) http.HandlerFunc {
	return getAgentConfig(deps, environmentAgentConfigScope)
}

// PutEnvironmentAgentConfig backs PUT /api/environments/{environmentID}/agent-config.
func PutEnvironmentAgentConfig(deps AgentConfigDeps) http.HandlerFunc {
	return putAgentConfig(deps, environmentAgentConfigScope)
}

// DeleteEnvironmentAgentConfig backs DELETE /api/environments/{environmentID}/agent-config.
func DeleteEnvironmentAgentConfig(deps AgentConfigDeps) http.HandlerFunc {
	return deleteAgentConfig(deps, environmentAgentConfigScope)
}

func getAgentConfig(deps AgentConfigDeps, scopeOf agentConfigScopeOf) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, ok := scopeOf(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		logger := platform.Logger(ctx)

		row, err := deps.Configs.Get(ctx, scope.environmentID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, scope.notFound())
				return
			}
			logger.Error("httpapi: get agent config failed", "error", err, "scope", scope.name())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		doc, err := agentconfig.ParseStored(row.Document)
		if err != nil {
			logger.Error("httpapi: get agent config: the stored document does not parse", "error", err, "agent_config_id", row.ID.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, agentConfigToDTO(row, doc))
	}
}

func putAgentConfig(deps AgentConfigDeps, scopeOf agentConfigScopeOf) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, scope, ok := agentConfigWrite(w, r, scopeOf)
		if !ok {
			return
		}
		raw, ok := readAgentConfigDocument(w, r)
		if !ok {
			return
		}
		doc, err := agentconfig.Parse(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "document: "+err.Error())
			return
		}
		ctx := r.Context()
		logger := platform.Logger(ctx)
		encoded, err := doc.Encode()
		if err != nil {
			logger.Error("httpapi: put agent config: encode failed", "error", err, "scope", scope.name())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: put agent config: begin tx failed", "error", err, "scope", scope.name())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		row, err := deps.Configs.WithTx(tx).Upsert(ctx, scope.environmentID, encoded)
		if err != nil {
			logger.Error("httpapi: put agent config: write failed", "error", err, "scope", scope.name())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actor, auditActionAgentConfigSet, auditResourceTypeAgentConfig, row.ID.String(), agentConfigAuditDetail(scope, doc)); err != nil {
			logger.Error("httpapi: put agent config: record audit log failed", "error", err, "agent_config_id", row.ID.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: put agent config: commit failed", "error", err, "agent_config_id", row.ID.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		logger.Info("httpapi: agent config set", "agent_config_id", row.ID.String(), "scope", scope.name(), "actor_user_id", actor.String(),
			"mcp_servers", len(doc.MCPServers), "instructions", len(doc.Instructions))
		writeJSON(w, http.StatusOK, agentConfigToDTO(row, doc))
	}
}

func deleteAgentConfig(deps AgentConfigDeps, scopeOf agentConfigScopeOf) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, scope, ok := agentConfigWrite(w, r, scopeOf)
		if !ok {
			return
		}
		ctx := r.Context()
		logger := platform.Logger(ctx)

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: delete agent config: begin tx failed", "error", err, "scope", scope.name())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		row, err := deps.Configs.WithTx(tx).Delete(ctx, scope.environmentID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, scope.notFound())
				return
			}
			logger.Error("httpapi: delete agent config: write failed", "error", err, "scope", scope.name())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		// What was removed, as far as the stored document still reads; a
		// document that does not is deleted all the same.
		doc, err := agentconfig.ParseStored(row.Document)
		if err != nil {
			logger.Warn("httpapi: delete agent config: the stored document does not parse", "error", err, "agent_config_id", row.ID.String())
			doc = agentconfig.Document{}
		}
		if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actor, auditActionAgentConfigDeleted, auditResourceTypeAgentConfig, row.ID.String(), agentConfigAuditDetail(scope, doc)); err != nil {
			logger.Error("httpapi: delete agent config: record audit log failed", "error", err, "agent_config_id", row.ID.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: delete agent config: commit failed", "error", err, "agent_config_id", row.ID.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		logger.Info("httpapi: agent config deleted", "agent_config_id", row.ID.String(), "scope", scope.name(), "actor_user_id", actor.String())
		w.WriteHeader(http.StatusNoContent)
	}
}

// agentConfigWrite is the refusals both writes share, in order: the
// scope's own (403 for a role that may not manage it, 400 for a malformed
// environment id); 403 when the request carries an MCP grant; and the
// acting user. It returns the actor and the scope, or false once it has
// answered.
func agentConfigWrite(w http.ResponseWriter, r *http.Request, scopeOf agentConfigScopeOf) (actor pgtype.UUID, scope agentConfigScope, ok bool) {
	scope, ok = scopeOf(w, r)
	if !ok {
		return actor, scope, false
	}
	if _, grant := platform.MCPGrantFromContext(r.Context()); grant {
		writeError(w, http.StatusForbidden, agentConfigInteractiveOnlyMessage)
		return actor, scope, false
	}
	actor, ok = authenticatedUserID(w, r)
	return actor, scope, ok
}

// readAgentConfigDocument reads a PutAgentConfigRequest body, at most
// maxRequestBodyBytes, as an object holding document and nothing else, and
// returns the document's raw bytes for agentconfig.Parse, which reads them
// key by key. 400 and false when the body is not that.
func readAgentConfigDocument(w http.ResponseWriter, r *http.Request) (json.RawMessage, bool) {
	r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return nil, false
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(body, &envelope); err != nil || envelope == nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return nil, false
	}
	for key := range envelope {
		if key != "document" {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("unknown key %q: the body holds document only", key))
			return nil, false
		}
	}
	raw, ok := envelope["document"]
	if !ok {
		writeError(w, http.StatusBadRequest, "document is required")
		return nil, false
	}
	return raw, true
}

// agentConfigToDTO is row's REST shape, its document doc as read from it.
func agentConfigToDTO(row sqlcgen.AgentConfig, doc agentconfig.Document) restdtos.AgentConfig {
	return restdtos.AgentConfig{
		Scope:       restdtos.AgentConfigScope(row.Scope),
		ScopeTarget: restdtos.AgentConfigScopeTarget(row.ScopeTargetID),
		Document:    agentConfigDocumentToDTO(doc),
		CreatedAt:   row.CreatedAt.Time,
		UpdatedAt:   row.UpdatedAt.Time,
	}
}

func agentConfigDocumentToDTO(doc agentconfig.Document) restdtos.AgentConfigDocument {
	out := restdtos.AgentConfigDocument{Instructions: doc.Instructions}
	if len(doc.MCPServers) > 0 {
		out.McpServers = make(restdtos.AgentConfigDocumentMcpServers, len(doc.MCPServers))
		for name, server := range doc.MCPServers {
			s := restdtos.AgentConfigMCPServer{
				Args:          server.Args,
				Env:           restdtos.AgentConfigMCPServerEnv(server.Env),
				SecretEnv:     restdtos.AgentConfigMCPServerSecretEnv(secretRefsToDTO(server.SecretEnv)),
				Headers:       restdtos.AgentConfigMCPServerHeaders(server.Headers),
				SecretHeaders: restdtos.AgentConfigMCPServerSecretHeaders(secretRefsToDTO(server.SecretHeaders)),
			}
			if server.Command != "" {
				s.Command = &server.Command
			}
			if server.URL != "" {
				s.Url = &server.URL
			}
			out.McpServers[name] = s
		}
	}
	return out
}

// secretRefsToDTO is refs' REST shape: each secret's name and its prefix,
// left out when empty; nil for none.
func secretRefsToDTO(refs map[string]agentconfig.SecretRef) map[string]restdtos.AgentConfigSecretReference {
	if len(refs) == 0 {
		return nil
	}
	out := make(map[string]restdtos.AgentConfigSecretReference, len(refs))
	for name, ref := range refs {
		r := restdtos.AgentConfigSecretReference{Secret: ref.Secret}
		if ref.Prefix != "" {
			prefix := ref.Prefix
			r.Prefix = &prefix
		}
		out[name] = r
	}
	return out
}

// agentConfigAuditDetail is a write's audit detail: the scope, and the
// document's server names and instruction count, never a value (an env or
// header value may be a credential).
func agentConfigAuditDetail(scope agentConfigScope, doc agentconfig.Document) map[string]any {
	detail := map[string]any{
		"scope":        scope.name(),
		"mcpServers":   doc.ServerNames(),
		"instructions": len(doc.Instructions),
	}
	if scope.environmentID != nil {
		detail["environmentId"] = *scope.environmentID
	}
	return detail
}

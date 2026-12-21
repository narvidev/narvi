// This file (clusterbindings.go) implements §27.4's own ("cloud
// identity: sandbox-side consumption + kubeconfig injection", §27.4)
// CP-side MANAGEMENT surface over cluster_bindings (migrations/
// 000094_cluster_bindings.up.sql):
//
//   - GET/PUT/DELETE /api/environments/{environmentID}/cluster-binding (authz.ActionManageClusterBindings, maintainer+)
//
// Unlike cloudidentitybindings.go (a list-of-many-rows CRUD over up to 4
// kinds per scope target), this is a SINGLETON resource per Environment
// (§27.4: "one cluster per Environment in v1") with NO global scope at
// all -- mirrors opencodeconfig.go's own GET/PUT/DELETE-over-a-single-row
// shape exactly, narrowed further to one route group (no global-scoped
// sibling), since §27.4 names no global fallback for a deployment target.
// PUT is create-or-replace (upsert) -- there is no separate POST/
// id-based-PUT pair, since a caller never needs to learn or pass an id
// for a resource unique per Environment.
//
// # No secret material here -- unlike provider_credentials/sandbox_secrets
//
// A binding's own name/serverUrl/caBundle/params are identifiers, never
// secrets (§27.4's own "params JSONB" shape, mirroring
// cloud_identity_bindings.params exactly), so GET returns every field in
// full, never masked -- see CloudIdentityBinding's own identical
// precedent. The ONE genuinely secret-shaped thing this feature ever
// touches -- an uploaded static kubeconfig's own file content -- is never
// stored here at all: authKind='static' only ever stores a REFERENCE
// (params.secretName) to a §27.1 sandbox_secrets row, written/read
// through THAT table's own encrypted-at-rest write path, not this one.
//
// # Validation at save: internal/domain/clusterbinding.Validate + ValidateParams
//
// putClusterBinding calls both BEFORE ever reaching storage -- Validate
// confirms name/authKind/serverUrl/caBundle's own structural shape (400
// on a violation), ValidateParams confirms params carries the ONE
// required key each auth rung actually needs (cloud/clientId/secretName --
// 400 on a missing/malformed one). Both are mirrored, redundantly, by
// migrations/000094_cluster_bindings.up.sql's own CHECK constraint for
// the serverUrl/caBundle half (defense in depth, exactly like
// cloudidentitybindings.go's own ValidateBinding/CHECK pairing) -- params'
// own per-rung required key has no equivalent DB-level check (JSONB
// content is opaque to a CHECK constraint the way a fixed column never
// is), so ValidateParams is the ONLY gate for that half.

package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/clusterbinding"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit_log names of a cluster binding's writes (technical plan §51.2):
// resource cluster_binding/<id>, the detail naming the environment, the
// binding's name, its auth kind and its server URL, the identifiers GET
// already returns in full (§27.4). Its params and CA bundle are not read
// into the row.
const (
	auditResourceTypeClusterBinding = "cluster_binding"
	auditActionClusterBindingSet    = "cluster_binding.set"
	auditActionClusterBindingDelete = "cluster_binding.deleted"
)

// clusterBindingAuditDetail is a cluster binding write's audit detail.
func clusterBindingAuditDetail(row sqlcgen.ClusterBinding) map[string]any {
	detail := scopeTargetDetail(map[string]any{"name": row.Name, "auth_kind": string(row.AuthKind)}, "environment", &row.EnvironmentID)
	if row.ServerUrl != nil {
		detail["server_url"] = *row.ServerUrl
	}
	return detail
}

// clusterBindingToDTO converts a stored sqlcgen.ClusterBinding row into
// its REST wire shape.
func clusterBindingToDTO(row sqlcgen.ClusterBinding) restdtos.ClusterBinding {
	params := row.Params
	if params == nil {
		params = emptyJSONObject
	}
	return restdtos.ClusterBinding{
		EnvironmentId: row.EnvironmentID,
		Name:          row.Name,
		ServerUrl:     restdtos.ClusterBindingServerUrl(row.ServerUrl),
		CaBundle:      restdtos.ClusterBindingCaBundle(row.CaBundle),
		AuthKind:      restdtos.ClusterBindingAuthKind(row.AuthKind),
		Params:        json.RawMessage(params),
		CreatedAt:     row.CreatedAt.Time,
		UpdatedAt:     row.UpdatedAt.Time,
	}
}

// GetEnvironmentClusterBinding backs GET /api/environments/
// {environmentID}/cluster-binding -- 404 when nothing is configured yet
// for this Environment (§27.4's own "at most one... per environment",
// never "exactly one").
func GetEnvironmentClusterBinding(store *postgres.ClusterBindingStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r, authz.ActionManageClusterBindings, authz.Resource{}) {
			return
		}
		environmentID, ok := environmentIDFromRoute(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		logger := platform.Logger(ctx)

		row, err := store.Get(ctx, environmentID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "no cluster binding configured for this environment")
				return
			}
			logger.Error("httpapi: get cluster binding failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, clusterBindingToDTO(row))
	}
}

// PutEnvironmentClusterBinding backs PUT /api/environments/
// {environmentID}/cluster-binding -- create-or-replace.
func PutEnvironmentClusterBinding(pool *pgxpool.Pool, store *postgres.ClusterBindingStore, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r, authz.ActionManageClusterBindings, authz.Resource{}) {
			return
		}
		environmentID, ok := environmentIDFromRoute(w, r)
		if !ok {
			return
		}
		actor, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		var req restdtos.PutClusterBindingRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, "malformed request body")
			return
		}

		authKind := clusterbinding.AuthKind(req.AuthKind)
		var serverURL, caBundle string
		if req.ServerUrl != nil {
			serverURL = *req.ServerUrl
		}
		if req.CaBundle != nil {
			caBundle = *req.CaBundle
		}
		if err := clusterbinding.Validate(req.Name, authKind, serverURL, caBundle); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		params := emptyJSONObject
		if req.Params != nil {
			params = *req.Params
		}
		if err := validateJSONObject(params); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		if err := clusterbinding.ValidateParams(authKind, params); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		ctx := r.Context()
		logger := platform.Logger(ctx)

		// serverUrl/caBundle are stored NULL for authKind='static' (never
		// the empty string) -- Validate above already confirmed that rung
		// tolerates either being blank/absent; nil-ing them out here keeps
		// a static binding's own stored row from carrying stale/misleading
		// values a later cloud/oidc PUT never actually replaces via
		// ON CONFLICT (a fresh upsert always overwrites both columns
		// wholesale, so this is about what a STATIC row itself stores, not
		// about a partial update).
		var storedServerURL, storedCABundle *string
		if authKind != clusterbinding.AuthKindStatic {
			storedServerURL = req.ServerUrl
			storedCABundle = req.CaBundle
		}

		tx, ok := beginAuditedWrite(w, r, pool, "upsert cluster binding")
		if !ok {
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		row, err := store.WithTx(tx).Upsert(ctx, environmentID, req.Name, sqlcgen.ClusterBindingAuthKind(authKind), storedServerURL, storedCABundle, params)
		if err != nil {
			logger.Error("httpapi: upsert cluster binding failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if !commitAuditedWrite(w, r, tx, auditLog, actor, auditActionClusterBindingSet, auditResourceTypeClusterBinding, row.ID.String(), clusterBindingAuditDetail(row)) {
			return
		}
		writeJSON(w, http.StatusOK, clusterBindingToDTO(row))
	}
}

// DeleteEnvironmentClusterBinding backs DELETE /api/environments/
// {environmentID}/cluster-binding.
func DeleteEnvironmentClusterBinding(pool *pgxpool.Pool, store *postgres.ClusterBindingStore, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r, authz.ActionManageClusterBindings, authz.Resource{}) {
			return
		}
		environmentID, ok := environmentIDFromRoute(w, r)
		if !ok {
			return
		}
		actor, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		logger := platform.Logger(ctx)

		tx, ok := beginAuditedWrite(w, r, pool, "delete cluster binding")
		if !ok {
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		txStore := store.WithTx(tx)

		existing, err := txStore.Get(ctx, environmentID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "no cluster binding configured for this environment")
				return
			}
			logger.Error("httpapi: get cluster binding for delete failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		affected, err := txStore.Delete(ctx, environmentID)
		if err != nil {
			logger.Error("httpapi: delete cluster binding failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if affected == 0 {
			writeError(w, http.StatusNotFound, "no cluster binding configured for this environment")
			return
		}
		if !commitAuditedWrite(w, r, tx, auditLog, actor, auditActionClusterBindingDelete, auditResourceTypeClusterBinding, existing.ID.String(), clusterBindingAuditDetail(existing)) {
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

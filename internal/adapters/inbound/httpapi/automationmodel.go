// This file (automationmodel.go) is an automation's model (technical plan
// §45.3): the model every run of an automation names on its first turn,
// stored as automations.model_id, NULL for the runtime's default model.
//
//   - POST /api/automations may name it (CreateAutomationRequest.modelId);
//     naming none stores NULL.
//   - PUT /api/automations/{automationID}/model sets it, from the
//     automation's next launch: a session already created keeps the model
//     its turns recorded. Gated by authz.ActionManageAutomations, like
//     every other automation write -- whoever may manage the automation
//     may name its model -- and audited as automation_model.set in the
//     write's own transaction, as the runtime is.
//
// Every write checks the model on the automation's runtime through
// CheckModel's intrinsic arms, read through the session store's model
// resolver (automationModelRefusal): a model the runtime's catalogue does
// not list and no model added in Settings answers, one added in Settings
// that is not active at this binary's pin, or one of a provider the
// runtime does not run is a 422 naming why, writing nothing. The runtime
// route checks the stored model on the new runtime the same way
// (automationruntime.go). A model that turns inactive after it was set
// holds the automation's launches instead (app/automation's
// modelhold.go): no run, no strike, its creator and administrators told
// once per spell.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit_log name of an automation's model write (technical plan
// §45.3). Its resource is auditResourceTypeAutomation.
const auditActionAutomationModelSet = "automation_model.set"

// automationModelAuditDetail is the automation_model.set row's detail: the
// model the write replaced and the one it wrote, nil for the runtime's
// default.
func automationModelAuditDetail(previous, written *string) map[string]any {
	return map[string]any{"previous_model_id": previous, "model_id": written}
}

// lookupModelHold is the open model hold of the automation id, nil when
// its launches are not held: Automation.heldModelId and heldReason.
func lookupModelHold(ctx context.Context, automations *postgres.AutomationStore, id pgtype.UUID) (*sqlcgen.AutomationModelHold, error) {
	holds, err := automations.OpenModelHolds(ctx, []pgtype.UUID{id})
	if err != nil {
		return nil, err
	}
	hold, ok := holds[id.String()]
	if !ok {
		return nil, nil
	}
	return &hold, nil
}

// decodeAutomationModel reads PUT /api/automations/{automationID}/model's
// body, restdtos.SetAutomationModelRequest: modelId is required, a model
// or null (its generated decoder checks the key is there). An empty model
// is refused too: null is the one spelling of the runtime's default.
// Writes a 400 and returns ok=false otherwise.
func decodeAutomationModel(w http.ResponseWriter, r *http.Request) (*string, bool) {
	r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req restdtos.SetAutomationModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body: modelId is required, a model such as anthropic/claude-sonnet-4-5, or null for the runtime's default")
		return nil, false
	}
	model := (*string)(req.ModelId)
	if model != nil && *model == "" {
		writeError(w, http.StatusBadRequest, "modelId must not be empty: name a model, or null for the runtime's default")
		return nil, false
	}
	return model, true
}

// PutAutomationModel backs PUT /api/automations/{automationID}/model
// (technical plan §45.3), in this order: 403 unless the caller passes
// authz.ActionManageAutomations; 400 for a malformed automation id or
// body; 404 when the automation does not exist; 422 when the automation's
// runtime cannot run the model -- or, for null, its own default model --
// read through sessions' model resolver in the write's transaction
// (automationModelRefusal). Otherwise the model and its
// automation_model.set audit row, naming the previous model and the new
// one, commit together, and 200 answers the automation. The write locks
// the row first and reads the model it replaces, so of two writes at once
// the second audits the first one's model as its previous value. A run
// names the new model from the next invocation's fan-out; a session
// already created keeps its own.
func PutAutomationModel(pool *pgxpool.Pool, automations *postgres.AutomationStore, sessions *postgres.SessionStore, runs *postgres.AutomationRunStore, auditLog *postgres.AuditLogStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)

		if !authorize(w, r, authz.ActionManageAutomations, authz.Resource{}) {
			return
		}
		id, ok := parseAutomationID(w, r)
		if !ok {
			return
		}
		actorUserID, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}
		model, ok := decodeAutomationModel(w, r)
		if !ok {
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: set automation model: begin tx failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		txAutomations := automations.WithTx(tx)
		existing, err := txAutomations.LockForUpdate(ctx, id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "automation not found")
				return
			}
			logger.Error("httpapi: set automation model: lock failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		msg, err := automationModelRefusal(ctx, automations.RuntimeOffer(), sessions.WithTx(tx).ModelFacts, agentruntime.Name(existing.AgentRuntime), derefString(model), changingModel)
		if err != nil {
			logger.Error("httpapi: set automation model: read the model failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if msg != "" {
			writeError(w, http.StatusUnprocessableEntity, msg)
			return
		}
		updated, err := txAutomations.UpdateModel(ctx, id, model)
		if err != nil {
			logger.Error("httpapi: set automation model: write failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := auditlog.Record(ctx, auditLog.WithTx(tx), actorUserID, auditActionAutomationModelSet, auditResourceTypeAutomation, id.String(),
			automationModelAuditDetail(existing.ModelID, updated.ModelID)); err != nil {
			logger.Error("httpapi: set automation model: record audit log failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		health, err := lookupRunHealth(ctx, runs.WithTx(tx), id)
		if err != nil {
			logger.Error("httpapi: set automation model: lookup run health failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		hold, err := lookupModelHold(ctx, txAutomations, id)
		if err != nil {
			logger.Error("httpapi: set automation model: lookup model hold failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: set automation model: commit failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		logger.Info("httpapi: automation model set", "automation_id", id.String(), "actor_user_id", actorUserID.String(),
			"previous_model_id", derefString(existing.ModelID), "model_id", derefString(updated.ModelID))
		writeJSON(w, http.StatusOK, automationToDTO(updated, health, hold))
	}
}

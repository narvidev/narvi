// This file (automationruntime.go) is an automation's runtime (technical
// plan §45.3 and §3.5, docs/DECISIONS.md decisions 13 to 16): the agent
// runtime every run of an automation launches its session on, resolved
// once and stored (automations.agent_runtime), never resolved again at
// launch.
//
//   - POST /api/automations may name it (CreateAutomationRequest.runtime);
//     naming none stores the deployment's default as it is then.
//   - PUT /api/automations/{automationID}/runtime sets it, from the
//     automation's next launch: a session already created keeps the
//     runtime it recorded, which nothing changes. Gated by
//     authz.ActionManageAutomations, like every other automation write,
//     and audited as automation_runtime.set in the write's own
//     transaction.
//   - GET /api/agent-runtimes tells a form which runtimes its caller may
//     name, and the default.
//
// Naming a runtime other than the deployment's default is an
// administrator's act on top of the route's own permission
// (authz.ActionChooseAgentRuntime, the owner's answer to decision 15),
// checked by the one rule every route that takes a runtime runs,
// authorizeRuntimeChoice (runtimechoice.go): a 403 naming the runtime,
// before anything else about it is read, writing nothing. Then the runtime
// is resolved through the deployment's offer (the automation store's, the
// session store's) and checked for what every run needs of it: a runtime
// this release does not know, one the deployment does not offer, or one
// that does not declare the baseline every turn needs is a 422, writing
// nothing; and so is one that cannot run the automation's model -- its
// own (automations.model_id, automationmodel.go), or the runtime's
// default model when it names none -- through CheckModel's intrinsic
// arms, read through the session store's model resolver, so a model added
// in Settings that is not active is refused too. On the runtime route that
// last check reads the automation's stored model, so it runs once the
// automation is found and locked: an absent automation answers 404 before
// it. The credential arm is the launch check's
// (app/automation's launchcheck.go), which reads the credentials each
// run's target repository resolves when the run launches; no role is
// checked there -- an automation an administrator pinned launches whoever
// created it.

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/domain/agentruntime"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit_log name of an automation's runtime write (technical plan
// §45.3, decision 14). Its resource is auditResourceTypeAutomation.
const auditActionAutomationRuntimeSet = "automation_runtime.set"

// requestedAutomationRuntime is the runtime req names, "" when it names
// none.
func requestedAutomationRuntime(req restdtos.CreateAutomationRequest) agentruntime.Name {
	if req.Runtime == nil {
		return ""
	}
	return agentruntime.Name(*req.Runtime)
}

// resolveAutomationRuntime resolves requested ("" for the deployment's
// default) through offer and checks it declares the baseline every turn
// of a run needs. It returns the resolved runtime, or the 422's message
// naming the runtime.
func resolveAutomationRuntime(offer agentruntime.Offer, requested agentruntime.Name) (agentruntime.Name, string) {
	name, err := offer.Resolve(requested)
	if err != nil {
		return "", "runtime: " + runtimeResolveMessage(requested, err)
	}
	have := runtimeCapabilitiesIn(offer, name)
	if missing := agentruntime.Missing(agentruntime.Needs(agentruntime.TurnFacts{}), have); len(missing) > 0 {
		return "", "runtime: " + agentruntime.RefusalMessage(name, missing)
	}
	return name, ""
}

// automationModelChange names which of an automation's two settings a
// write changes, so automationModelRefusal's message names the field the
// caller sent: the runtime (POST /api/automations and the runtime route)
// or the model (the model route, and a create naming one).
type automationModelChange int

const (
	changingRuntime automationModelChange = iota
	changingModel
)

// automationModelRefusal is CheckModel's verdict, through its intrinsic
// arms with no credential read, on the model every run of an automation on
// runtime naming model ("" for the runtime's default) runs on, read
// through facts -- the session store's model resolver, so a model added in
// Settings that is not active at this binary's pin is refused, naming why.
// It returns the 422's message, "" when every run can run it; a read that
// fails is returned. changing picks the field the message names.
func automationModelRefusal(ctx context.Context, offer agentruntime.Offer, facts modelFactsFunc, runtime agentruntime.Name, model string, changing automationModelChange) (string, error) {
	have := runtimeCapabilitiesIn(offer, runtime)
	effective := offer.EffectiveModel(runtime, model)
	f, err := facts(ctx, runtime, effective)
	if err != nil {
		return "", err
	}
	refusal, refused := agentruntime.CheckModel(have, f)
	if !refused {
		return "", nil
	}
	why := refusal.Why(runtime, have)
	switch {
	case model == "":
		return fmt.Sprintf("runtime: `%s` cannot run its default model `%s`, which every run of an automation naming no model uses: %s", runtime, effective, why), nil
	case changing == changingRuntime:
		return fmt.Sprintf("runtime: `%s` cannot run the automation's model `%s`: %s", runtime, model, why), nil
	default:
		return fmt.Sprintf("modelId: the automation's runtime `%s` cannot run the model `%s`: %s", runtime, model, why), nil
	}
}

// checkAutomationRuntime is POST /api/automations' check of what every
// run of the new automation needs: requested ("" for the deployment's
// default) resolved through offer and declaring the baseline
// (resolveAutomationRuntime), then the model its runs name -- model, ""
// for the runtime's default -- through automationModelRefusal. It returns
// the resolved runtime, or the 422's message; a read that fails is
// returned.
func checkAutomationRuntime(ctx context.Context, offer agentruntime.Offer, facts modelFactsFunc, requested agentruntime.Name, model string) (agentruntime.Name, string, error) {
	name, msg := resolveAutomationRuntime(offer, requested)
	if msg != "" {
		return "", msg, nil
	}
	changing := changingRuntime
	if model != "" {
		changing = changingModel
	}
	msg, err := automationModelRefusal(ctx, offer, facts, name, model, changing)
	if err != nil || msg != "" {
		return "", msg, err
	}
	return name, "", nil
}

// automationRuntimeAuditDetail is the automation_runtime.set row's detail:
// the runtime the write replaced and the one it wrote.
func automationRuntimeAuditDetail(previous, written string) map[string]any {
	return map[string]any{"previous_runtime": previous, "runtime": written}
}

// decodeAutomationRuntime reads PUT /api/automations/{automationID}/
// runtime's body, restdtos.UpdateAutomationRuntimeRequest: runtime is
// required and matches the contract's pattern (its generated decoder
// checks both). Writes a 400 and returns ok=false otherwise.
func decodeAutomationRuntime(w http.ResponseWriter, r *http.Request) (agentruntime.Name, bool) {
	r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	var req restdtos.UpdateAutomationRuntimeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body: runtime is required, a runtime name such as opencode or pi")
		return "", false
	}
	return agentruntime.Name(req.Runtime), true
}

// PutAutomationRuntime backs PUT /api/automations/{automationID}/runtime
// (technical plan §45.3, decision 14), in this order: 403 unless the
// caller passes authz.ActionManageAutomations; 400 for a malformed
// automation id or body; 403 naming the runtime when it is not the
// deployment's default and the caller is not an administrator
// (authorizeRuntimeChoice); 422 when the runtime is unknown, not offered,
// or lacks the baseline every run needs (resolveAutomationRuntime); 404
// when the automation does not exist; 422 when the runtime cannot run the
// automation's model -- its own, or the runtime's default when it names
// none -- read through sessions' model resolver in the write's
// transaction (automationModelRefusal). Otherwise the runtime and its
// automation_runtime.set audit row, naming the previous runtime and the new
// one, commit together, and 200 answers the automation. The write locks the
// row first and reads the runtime it replaces, so of two writes at once the
// second audits the first one's runtime as its previous value. A run
// launches on the new runtime from the next invocation's fan-out; a
// session already created keeps its own.
func PutAutomationRuntime(pool *pgxpool.Pool, automations *postgres.AutomationStore, sessions *postgres.SessionStore, runs *postgres.AutomationRunStore, auditLog *postgres.AuditLogStore) http.HandlerFunc {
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
		requested, ok := decodeAutomationRuntime(w, r)
		if !ok {
			return
		}
		offer := automations.RuntimeOffer()
		if !authorizeRuntimeChoice(w, r, offer, requested, runtimeChoiceRemedyNameDefault) {
			return
		}
		runtime, msg := resolveAutomationRuntime(offer, requested)
		if msg != "" {
			writeError(w, http.StatusUnprocessableEntity, msg)
			return
		}

		tx, err := pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: set automation runtime: begin tx failed", "error", err, "automation_id", id.String())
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
			logger.Error("httpapi: set automation runtime: lock failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		// The automation's model on the new runtime (technical plan
		// §45.3): its own, or the runtime's default when it names none.
		msg, err = automationModelRefusal(ctx, offer, sessions.WithTx(tx).ModelFacts, runtime, derefString(existing.ModelID), changingRuntime)
		if err != nil {
			logger.Error("httpapi: set automation runtime: read the automation's model failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if msg != "" {
			writeError(w, http.StatusUnprocessableEntity, msg)
			return
		}
		updated, err := txAutomations.UpdateAgentRuntime(ctx, id, runtime)
		if err != nil {
			if isRuntimeResolveError(err) {
				writeError(w, http.StatusUnprocessableEntity, "runtime: "+runtimeResolveMessage(runtime, err))
				return
			}
			logger.Error("httpapi: set automation runtime: write failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := auditlog.Record(ctx, auditLog.WithTx(tx), actorUserID, auditActionAutomationRuntimeSet, auditResourceTypeAutomation, id.String(),
			automationRuntimeAuditDetail(existing.AgentRuntime, updated.AgentRuntime)); err != nil {
			logger.Error("httpapi: set automation runtime: record audit log failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		health, err := lookupRunHealth(ctx, runs.WithTx(tx), id)
		if err != nil {
			logger.Error("httpapi: set automation runtime: lookup run health failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		hold, err := lookupModelHold(ctx, txAutomations, id)
		if err != nil {
			logger.Error("httpapi: set automation runtime: lookup model hold failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: set automation runtime: commit failed", "error", err, "automation_id", id.String())
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		logger.Info("httpapi: automation runtime set", "automation_id", id.String(), "actor_user_id", actorUserID.String(),
			"previous_runtime", existing.AgentRuntime, "runtime", updated.AgentRuntime)
		writeJSON(w, http.StatusOK, automationToDTO(updated, health, hold))
	}
}

// GetAgentRuntimes backs GET /api/agent-runtimes (technical plan §45.3,
// decision 16): 200 with restdtos.AgentRuntimesResponse for every
// signed-in caller -- the deployment's default runtime, and the runtimes
// the caller may name: every runtime offer offers for an administrator
// (authz.ActionChooseAgentRuntime), the default alone for anyone else, who
// may name nothing else. The new-automation form reads it to offer the
// choice to an administrator and show the default, read-only, to everyone
// else.
func GetAgentRuntimes(offer agentruntime.Offer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		authUser, ok := platform.UserFromContext(ctx)
		if !ok {
			platform.Logger(ctx).Error("httpapi: no authenticated user in context (route not mounted behind auth.Middleware?)")
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		def := offer.Default()
		runtimes := []string{string(def)}
		err := authz.Authorize(authz.Actor{UserID: authUser.ID, Role: authz.Role(authUser.Role)}, authz.ActionChooseAgentRuntime, authz.Resource{})
		switch {
		case err == nil:
			offered := offer.Offered()
			runtimes = make([]string, len(offered))
			for i, name := range offered {
				runtimes[i] = string(name)
			}
		case errors.Is(err, authz.ErrForbidden):
		default:
			platform.Logger(ctx).Error("httpapi: authz.Authorize failed", "error", err, "action", string(authz.ActionChooseAgentRuntime))
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, restdtos.AgentRuntimesResponse{DefaultRuntime: string(def), Runtimes: runtimes})
	}
}

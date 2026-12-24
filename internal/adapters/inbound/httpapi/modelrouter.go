// This file (modelrouter.go) implements the routes of the model router's
// trigger and parameter versions (technical plan §50.1, §50.2); its
// readout and calibration labels (§50.6) are modelrouterreadout.go's:
//
//   - GET  /api/model-router                                  (every role that reads the analytics)
//   - GET  /api/model-router/choices                          (what a version may name; every role that reads the analytics)
//   - PUT  /api/model-router/mode                             (set the trigger, with a reason; admin)
//   - POST /api/model-router/parameters                       (save a version; admin)
//   - POST /api/model-router/parameters/{versionID}/activate  (make a version the active one; admin)
//
// The trigger is a column set of the one platform_settings row and the
// versions are rows of model_router_parameters (migrations/000211), which
// nothing updates or deletes: a change is a new version, named by the hash
// of its content (internal/domain/modelrouter.Version). The session actor
// reads both in each deciding transaction (internal/app/sessionactor's
// modelrouter.go, technical plan §50.3 to §50.5): in shadow it records its
// picks, and in enforcing it runs a routed session's turns on them.
//
// Reading is authz.ActionViewAnalytics, as GET /api/models is: models and
// prices are not secret. Every write is authz.ActionManageModelRouter,
// admin only, from an interactive session: the routes sit behind the
// cookie-only auth.Middleware, and each write also refuses a request
// carrying an MCP grant, as a platform switch's write does
// (platformSwitchWrite). Each write and its audit_log row
// (model_router.mode_changed, model_router.parameters_created,
// model_router.parameters_activated; resource platform/model_router)
// commit together. A version is checked against the catalogue and the
// runtime's declaration when it is saved and again when it is activated
// (modelrouter.ValidateParameters over internal/app/modelrouter.Facts).

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/app/modelcatalog"
	appmodelrouter "github.com/narvidev/narvi/internal/app/modelrouter"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/domain/modelrouter"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit_log names of the model router's writes, resource
// platform/model_router.
const (
	auditResourceIDModelRouter                 = "model_router"
	auditActionModelRouterModeChanged          = "model_router.mode_changed"
	auditActionModelRouterParametersCreated    = "model_router.parameters_created"
	auditActionModelRouterParametersActivated  = "model_router.parameters_activated"
	modelRouterInteractiveOnlyMessage          = "the model router is changed only from an interactive session"
	maxModelRouterReasonChars                  = 500
	modelRouterCannotActivateMessagePrefix     = "this version can no longer be activated: "
	modelRouterVersionAlreadyActiveMessage     = "this version is already the active one"
	modelRouterContentAlreadySavedMessageStart = "these parameters are already saved as version "
)

// ModelRouterDeps is what the model router's routes read and write: the
// four of this file, and the readout and the label of
// modelrouterreadout.go.
type ModelRouterDeps struct {
	Pool     *pgxpool.Pool
	Settings *postgres.PlatformSettingsStore
	AuditLog *postgres.AuditLogStore
	// Routing is what the router recorded of each session
	// (session_routing): the readout reads it, the label writes its label.
	Routing *postgres.SessionRoutingStore
	// Sessions reads a session the label names, and the session's routing
	// decision the label answers.
	Sessions *postgres.SessionStore
	// PiDefaultModel is the model a turn naming none runs on pi without the
	// router (agentruntime.Offer.EffectiveModel): a replay's default, ""
	// when pi has none.
	PiDefaultModel string
	// ProviderCredentials reads, for a replay, the providers a credential
	// that is not a person's own is served for (ServedNonPersonalKinds),
	// never a credential's value.
	ProviderCredentials *postgres.ProviderCredentialStore
	// ReadoutWindow is the readout's window
	// (platform.Timeouts.ModelRouterReadoutWindow): it counts nothing
	// considered further back.
	ReadoutWindow time.Duration
	// Added is the models added in Settings, read to judge a version's
	// models, one by its name, and to offer the ones it may name.
	Added appmodelrouter.AddedLister
	// Resolver judges a model at this binary's pin (the session store's,
	// postgres.SessionStore.ModelResolver).
	Resolver modelcatalog.Resolver
	// RaterProviders are the providers the control plane's model port runs
	// (internal/adapters/outbound/llm): a rater's model must name one.
	RaterProviders []string
}

// GetModelRouter backs GET /api/model-router: 403 unless the caller passes
// authz.ActionViewAnalytics; 200 with restdtos.ModelRouter otherwise.
func GetModelRouter(deps ModelRouterDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !authorize(w, r, authz.ActionViewAnalytics, authz.Resource{}) {
			return
		}
		out, err := readModelRouter(ctx, deps.Settings)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: get the model router failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// GetModelRouterChoices backs GET /api/model-router/choices: 403 unless the
// caller passes authz.ActionViewAnalytics, as the router itself is read;
// 200 with restdtos.ModelRouterChoices otherwise: the models a version of
// the parameters may name now, by the judgement saving one makes
// (appmodelrouter.Choices), the providers its rater may run on, and the
// default instruction. It reads no credential and writes nothing.
func GetModelRouterChoices(deps ModelRouterDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !authorize(w, r, authz.ActionViewAnalytics, authz.Resource{}) {
			return
		}
		choices, err := appmodelrouter.Choices(ctx, deps.Resolver, deps.Added)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: list the models a model router version may name failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		out := restdtos.ModelRouterChoices{
			Models:             make([]restdtos.ModelRouterChoice, 0, len(choices)),
			RaterProviders:     nonNilStrings(deps.RaterProviders),
			DefaultInstruction: modelrouter.DefaultInstruction,
		}
		for _, c := range choices {
			out.Models = append(out.Models, restdtos.ModelRouterChoice{
				Model:           c.Model,
				Name:            c.Name,
				AddedInSettings: c.Added,
				Efforts:         nonNilStrings(c.Efforts),
				DefaultEffort:   nonEmpty(c.DefaultEffort),
			})
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// modelRouterWrite is the refusals every write shares, in order: 403
// unless the caller passes authz.ActionManageModelRouter (admin only); 403
// when the request carries an MCP grant, since an agent-held credential
// never changes the router. It returns the acting user, or false once it
// has answered.
func modelRouterWrite(w http.ResponseWriter, r *http.Request) (pgtype.UUID, bool) {
	if !authorize(w, r, authz.ActionManageModelRouter, authz.Resource{}) {
		return pgtype.UUID{}, false
	}
	if _, ok := platform.MCPGrantFromContext(r.Context()); ok {
		writeError(w, http.StatusForbidden, modelRouterInteractiveOnlyMessage)
		return pgtype.UUID{}, false
	}
	return authenticatedUserID(w, r)
}

// readModelRouterBody reads the request body, at most
// maxRequestBodyBytes, then checks it against the contract's generated
// type (contract, whose decoder refuses a missing required key or a value
// outside its enum) and decodes it strictly into into, refusing a key the
// contract does not name. 400 and false when either refuses.
func readModelRouterBody(w http.ResponseWriter, r *http.Request, contract, into any) bool {
	r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body")
		return false
	}
	if err := json.Unmarshal(raw, contract); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body: "+err.Error())
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body: "+err.Error())
		return false
	}
	return true
}

// PutModelRouterMode backs PUT /api/model-router/mode
// (restdtos.SetModelRouterModeRequest): modelRouterWrite's refusals; 400
// for a malformed body, an unknown mode, or a reason blank, longer than
// 500 characters after trimming, or holding a NUL; 409 for the mode the
// trigger already has. Otherwise the mode, who set it, when and why, and its
// model_router.mode_changed audit row naming the mode before and after
// commit together, and 200 answers restdtos.ModelRouter.
func PutModelRouterMode(deps ModelRouterDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)
		actor, ok := modelRouterWrite(w, r)
		if !ok {
			return
		}
		var contract restdtos.SetModelRouterModeRequest
		var body struct {
			Mode   string `json:"mode"`
			Reason string `json:"reason"`
		}
		if !readModelRouterBody(w, r, &contract, &body) {
			return
		}
		mode, known := modelrouter.ParseMode(body.Mode)
		if !known {
			writeError(w, http.StatusBadRequest, "mode must be off, shadow or enforcing")
			return
		}
		reason := strings.TrimSpace(body.Reason)
		switch {
		case reason == "":
			writeError(w, http.StatusBadRequest, "reason is required")
			return
		case utf8.RuneCountInString(reason) > maxModelRouterReasonChars:
			writeError(w, http.StatusBadRequest, "reason must be at most 500 characters")
			return
		case containsNULByte(reason):
			writeError(w, http.StatusBadRequest, "reason must not contain a NUL byte")
			return
		}
		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: set the model router's mode: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		settings := deps.Settings.WithTx(tx)
		current, err := settings.LockModelRouter(ctx)
		if err != nil {
			logger.Error("httpapi: set the model router's mode: lock failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if current.ModelRouterMode == string(mode) {
			writeError(w, http.StatusConflict, fmt.Sprintf("the model router is already %s", mode))
			return
		}
		if err := settings.SetModelRouterMode(ctx, string(mode), actor, reason); err != nil {
			logger.Error("httpapi: set the model router's mode: write failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actor, auditActionModelRouterModeChanged, auditResourceTypePlatform, auditResourceIDModelRouter, map[string]any{
			"from":   current.ModelRouterMode,
			"to":     string(mode),
			"reason": reason,
		}); err != nil {
			logger.Error("httpapi: set the model router's mode: record audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		out, err := readModelRouter(ctx, settings)
		if err != nil {
			logger.Error("httpapi: set the model router's mode: read back failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: set the model router's mode: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		logger.Info("httpapi: model router mode changed", "from", current.ModelRouterMode, "to", string(mode), "actor_user_id", actor.String())
		writeJSON(w, http.StatusOK, out)
	}
}

// createModelRouterVersionBody is POST /api/model-router/parameters's
// body, decoded strictly into the domain's own shape: the request's keys
// are the domain's JSON names.
type createModelRouterVersionBody struct {
	Parameters modelrouter.Parameters `json:"parameters"`
	Note       *string                `json:"note"`
}

// CreateModelRouterVersion backs POST /api/model-router/parameters
// (restdtos.CreateModelRouterVersionRequest): modelRouterWrite's refusals;
// 400 for a malformed body or a key the contract does not name; 422
// naming the first field the checks refuse (the note included); 409
// naming the version that already holds the same content. Otherwise the
// version and its model_router.parameters_created audit row commit
// together, and 201 answers restdtos.ModelRouterVersion. A saved version
// is not active until it is activated.
func CreateModelRouterVersion(deps ModelRouterDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)
		actor, ok := modelRouterWrite(w, r)
		if !ok {
			return
		}
		var contract restdtos.CreateModelRouterVersionRequest
		var body createModelRouterVersionBody
		if !readModelRouterBody(w, r, &contract, &body) {
			return
		}
		note, refusal := modelRouterNote(body.Note)
		if refusal != "" {
			writeError(w, http.StatusUnprocessableEntity, refusal)
			return
		}
		if status, message, err := checkModelRouterParameters(ctx, deps, body.Parameters); err != nil {
			logger.Error("httpapi: save a model router version: read the catalogue failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		} else if status != 0 {
			writeError(w, status, message)
			return
		}
		content, err := modelrouter.Canonical(body.Parameters)
		if err != nil {
			logger.Error("httpapi: save a model router version: canonical form failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		version, sha, err := modelrouter.Version(body.Parameters)
		if err != nil {
			logger.Error("httpapi: save a model router version: version failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: save a model router version: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		settings := deps.Settings.WithTx(tx)
		row, err := settings.InsertModelRouterParameters(ctx, sqlcgen.InsertModelRouterParametersParams{
			Version: version, ContentSha256: sha, Content: content, Note: note, CreatedBy: actor,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusConflict, modelRouterContentAlreadySavedMessageStart+version)
			return
		}
		if err != nil {
			logger.Error("httpapi: save a model router version: insert failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actor, auditActionModelRouterParametersCreated, auditResourceTypePlatform, auditResourceIDModelRouter, map[string]any{
			"versionId": row.ID.String(),
			"version":   row.Version,
			"note":      note,
		}); err != nil {
			logger.Error("httpapi: save a model router version: record audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		saved, err := settings.ModelRouterParameters(ctx, row.ID)
		if err != nil {
			logger.Error("httpapi: save a model router version: read back failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: save a model router version: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		out, err := modelRouterVersionDTO(saved.ID, saved.Version, saved.Content, saved.Note, saved.CreatedBy, saved.CreatedAt, saved.CreatedByDisplayName, false)
		if err != nil {
			logger.Error("httpapi: save a model router version: render failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		logger.Info("httpapi: model router version saved", "version", version, "actor_user_id", actor.String())
		writeJSON(w, http.StatusCreated, out)
	}
}

// ActivateModelRouterVersion backs POST
// /api/model-router/parameters/{versionID}/activate (no body):
// modelRouterWrite's refusals; 400 for a malformed id; 404 for a version
// that does not exist; 422 when the version's checks no longer pass (a
// model it names went inactive, for one), naming the field; 409 when it
// is already the active one. Otherwise it becomes the active version, and
// its model_router.parameters_activated audit row, naming the version
// before and after, commits with it; 200 answers restdtos.ModelRouter.
func ActivateModelRouterVersion(deps ModelRouterDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)
		actor, ok := modelRouterWrite(w, r)
		if !ok {
			return
		}
		var id pgtype.UUID
		if err := id.Scan(chi.URLParam(r, "versionID")); err != nil {
			writeError(w, http.StatusBadRequest, "malformed version id")
			return
		}
		target, err := deps.Settings.ModelRouterParameters(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			writeError(w, http.StatusNotFound, "no such model router version")
			return
		}
		if err != nil {
			logger.Error("httpapi: activate a model router version: read failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		var params modelrouter.Parameters
		if err := json.Unmarshal(target.Content, &params); err != nil {
			logger.Error("httpapi: activate a model router version: decode failed", "error", err, "version", target.Version)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if status, message, err := checkModelRouterParameters(ctx, deps, params); err != nil {
			logger.Error("httpapi: activate a model router version: read the catalogue failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		} else if status != 0 {
			writeError(w, status, modelRouterCannotActivateMessagePrefix+message)
			return
		}

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: activate a model router version: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		settings := deps.Settings.WithTx(tx)
		current, err := settings.LockModelRouter(ctx)
		if err != nil {
			logger.Error("httpapi: activate a model router version: lock failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if current.ModelRouterParametersID.Valid && current.ModelRouterParametersID == target.ID {
			writeError(w, http.StatusConflict, modelRouterVersionAlreadyActiveMessage)
			return
		}
		detail := map[string]any{"versionId": target.ID.String(), "version": target.Version, "previousVersionId": nil, "previousVersion": nil}
		if current.ModelRouterParametersID.Valid {
			previous, err := settings.ModelRouterParameters(ctx, current.ModelRouterParametersID)
			if err != nil {
				logger.Error("httpapi: activate a model router version: read the active version failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			detail["previousVersionId"] = previous.ID.String()
			detail["previousVersion"] = previous.Version
		}
		if err := settings.SetModelRouterParameters(ctx, target.ID); err != nil {
			logger.Error("httpapi: activate a model router version: write failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actor, auditActionModelRouterParametersActivated, auditResourceTypePlatform, auditResourceIDModelRouter, detail); err != nil {
			logger.Error("httpapi: activate a model router version: record audit log failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		out, err := readModelRouter(ctx, settings)
		if err != nil {
			logger.Error("httpapi: activate a model router version: read back failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if err := tx.Commit(ctx); err != nil {
			logger.Error("httpapi: activate a model router version: commit failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		logger.Info("httpapi: model router version activated", "version", target.Version, "actor_user_id", actor.String())
		writeJSON(w, http.StatusOK, out)
	}
}

// checkModelRouterParameters judges p against the catalogue and the
// runtime's declaration at this binary's pin (§50.2): 422 and the first
// refused field when the checks refuse it, 0 when they pass. err is a
// read that failed.
func checkModelRouterParameters(ctx context.Context, deps ModelRouterDeps, p modelrouter.Parameters) (status int, message string, err error) {
	facts, err := appmodelrouter.Facts(ctx, deps.Resolver, deps.Added, p.Models())
	if err != nil {
		return 0, "", err
	}
	var fe *modelrouter.FieldError
	if verr := modelrouter.ValidateParameters(p, facts, deps.RaterProviders); errors.As(verr, &fe) {
		return http.StatusUnprocessableEntity, fe.Error(), nil
	} else if verr != nil {
		return 0, "", verr
	}
	return 0, "", nil
}

// modelRouterNote is a version's note as model_router_parameters stores
// it: trimmed, NULL for none (absent, null or blank), and the refusal of
// one longer than modelrouter.MaxNoteChars or holding a NUL.
func modelRouterNote(note *string) (*string, string) {
	if note == nil {
		return nil, ""
	}
	trimmed := strings.TrimSpace(*note)
	switch {
	case trimmed == "":
		return nil, ""
	case utf8.RuneCountInString(trimmed) > modelrouter.MaxNoteChars:
		return nil, fmt.Sprintf("note: must be at most %d characters", modelrouter.MaxNoteChars)
	case containsNULByte(trimmed):
		return nil, "note: must not contain a NUL character"
	}
	return &trimmed, ""
}

// modelRouterSource is what readModelRouter reads: the platform settings
// store, on the pool or inside a write's transaction.
type modelRouterSource interface {
	ModelRouter(ctx context.Context) (sqlcgen.GetModelRouterRow, error)
	ListModelRouterParameters(ctx context.Context) ([]sqlcgen.ListModelRouterParametersRow, error)
}

// readModelRouter reads the trigger and every version into
// restdtos.ModelRouter. A missing platform_settings row reads as the
// columns' defaults: shadow, never changed, no active version.
func readModelRouter(ctx context.Context, src modelRouterSource) (restdtos.ModelRouter, error) {
	row, err := src.ModelRouter(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		row = sqlcgen.GetModelRouterRow{ModelRouterMode: string(modelrouter.ModeShadow)}
	} else if err != nil {
		return restdtos.ModelRouter{}, fmt.Errorf("read the trigger: %w", err)
	}
	versions, err := src.ListModelRouterParameters(ctx)
	if err != nil {
		return restdtos.ModelRouter{}, fmt.Errorf("list the versions: %w", err)
	}
	out := restdtos.ModelRouter{
		Mode:     restdtos.ModelRouterMode(row.ModelRouterMode),
		Versions: make([]restdtos.ModelRouterVersion, 0, len(versions)),
	}
	if row.ModelRouterModeChangedAt.Valid {
		reason := ""
		if row.ModelRouterModeReason != nil {
			reason = *row.ModelRouterModeReason
		}
		out.ModeChange = &restdtos.ModelRouterModeChange{
			ChangedAt:            row.ModelRouterModeChangedAt.Time,
			ChangedByUserId:      uuidStringOrNil(row.ModelRouterModeChangedBy),
			ChangedByDisplayName: row.ModelRouterModeChangedByDisplayName,
			Reason:               reason,
		}
	}
	if row.ModelRouterParametersID.Valid {
		id := row.ModelRouterParametersID.String()
		out.ActiveVersionId = &id
	}
	for _, v := range versions {
		active := row.ModelRouterParametersID.Valid && v.ID == row.ModelRouterParametersID
		dto, err := modelRouterVersionDTO(v.ID, v.Version, v.Content, v.Note, v.CreatedBy, v.CreatedAt, v.CreatedByDisplayName, active)
		if err != nil {
			return restdtos.ModelRouter{}, err
		}
		out.Versions = append(out.Versions, dto)
	}
	return out, nil
}

// uuidStringOrNil is id as a string, nil when it is not set.
func uuidStringOrNil(id pgtype.UUID) *string {
	if !id.Valid {
		return nil
	}
	s := id.String()
	return &s
}

// modelRouterVersionDTO renders one stored version.
func modelRouterVersionDTO(id pgtype.UUID, version string, content []byte, note *string, createdBy pgtype.UUID, createdAt pgtype.Timestamptz, createdByName *string, active bool) (restdtos.ModelRouterVersion, error) {
	var p modelrouter.Parameters
	if err := json.Unmarshal(content, &p); err != nil {
		return restdtos.ModelRouterVersion{}, fmt.Errorf("decode version %s: %w", version, err)
	}
	return restdtos.ModelRouterVersion{
		Id:                   id.String(),
		Version:              version,
		Note:                 note,
		CreatedAt:            createdAt.Time,
		CreatedByUserId:      uuidStringOrNil(createdBy),
		CreatedByDisplayName: createdByName,
		Active:               active,
		Parameters:           modelRouterParametersDTO(p),
	}, nil
}

// modelRouterParametersDTO renders the domain's parameters on the wire: a
// null calibration for an uncalibrated rater, a level left out when it is
// unmapped, a null fallback for none.
func modelRouterParametersDTO(p modelrouter.Parameters) restdtos.ModelRouterParameters {
	out := restdtos.ModelRouterParameters{
		Rater: restdtos.ModelRouterRater{
			Model: p.Rater.Model, Instruction: p.Rater.Instruction, MaxInputChars: p.Rater.MaxInputChars,
		},
		Thresholds: restdtos.ModelRouterThresholds{
			XS: p.Thresholds[modelrouter.LevelXS], S: p.Thresholds[modelrouter.LevelS],
			M: p.Thresholds[modelrouter.LevelM], L: p.Thresholds[modelrouter.LevelL],
		},
		NoRatingLevel: restdtos.ModelRouterParametersNoRatingLevel(p.NoRatingLevel),
	}
	if p.Calibration != nil {
		out.Calibration = &restdtos.ModelRouterParametersCalibration{
			XS: p.Calibration[modelrouter.LevelXS], S: p.Calibration[modelrouter.LevelS], M: p.Calibration[modelrouter.LevelM],
			L: p.Calibration[modelrouter.LevelL], XL: p.Calibration[modelrouter.LevelXL],
		}
	}
	pick := func(l modelrouter.Level) *restdtos.ModelRouterLevelPick {
		lp, ok := p.Levels[l]
		if !ok {
			return nil
		}
		var fallback *string
		if lp.Fallback != "" {
			f := lp.Fallback
			fallback = &f
		}
		return &restdtos.ModelRouterLevelPick{Model: lp.Model, Effort: lp.Effort, EffortMin: lp.EffortMin, EffortMax: lp.EffortMax, Fallback: fallback}
	}
	out.Levels = restdtos.ModelRouterLevels{
		XS: pick(modelrouter.LevelXS), S: pick(modelrouter.LevelS), M: pick(modelrouter.LevelM),
		L: pick(modelrouter.LevelL), XL: pick(modelrouter.LevelXL),
	}
	return out
}

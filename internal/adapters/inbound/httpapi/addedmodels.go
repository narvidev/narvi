// This file (addedmodels.go) implements the routes of the models an
// administrator adds in Settings beside pi's generated catalogue
// (technical plan §45.3):
//
//   - GET  /api/models/added                                (list; every role)
//   - POST /api/models/added                                (add; admin)
//   - PUT  /api/models/added/{addedModelID}                 (edit; admin)
//   - POST /api/models/added/{addedModelID}/confirm-prices  (second admin)
//   - POST /api/models/added/{addedModelID}/default         (pick the default effort; admin)
//   - POST /api/models/added/{addedModelID}/probe           (ask for a probe; admin)
//   - POST /api/models/added/{addedModelID}/retire          (admin)
//   - POST /api/models/added/{addedModelID}/restore         (admin)
//
// A row is migrations/000200's added_models. Reading is open to every role
// (authz.ActionViewAnalytics, as GET /api/models): prices are not secret.
// Every write is authz.ActionManageAddedModels, admin only (the owner's
// answer, 2026-12-15), behind the cookie-only auth.Middleware; it locks
// the row, checks it, writes it and records one audit_log row
// (added_model.create, .update, .confirm_prices, .set_default, .probe,
// .retire, .restore; resource added_model/<id>) in one transaction, so an
// audit insert that fails changes nothing.
//
// What a row holds and how it is judged is internal/domain/addedmodel's:
// Validate (422 naming the field; 409 for an id the generated catalogue
// lists), Band and CanConfirm (a price outside the band takes a second
// administrator, never the one who set it), Revise (a price edit voids the
// confirmation) and Status. The generated catalogue is this binary's
// (modelcatalog.PiFloor), read once at wiring.
//
// Whether a model is active is Status's answer at this binary's pin, from
// the row and its current revision's probes (added_model_probes,
// migrations/000201): a write that needs a probe -- an add, an edit, a
// default picked, a restore, a confirmation, "Probe again" -- queues one
// in its own transaction, unless the model awaits a second
// administrator's confirmation, is retired, or the generated catalogue
// lists it; a write that moves the revision, or retires the model,
// supersedes its older open probes in the same transaction.
// internal/app/modelprobe runs them. A model active at a pin serves pi
// turns on that pin (internal/app/modelcatalog.Resolver, read by the
// dispatch gate, the entry checks and GET /api/models).

package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/narvidev/narvi/contracts/gen/go/restdtos"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/app/auditlog"
	"github.com/narvidev/narvi/internal/domain/addedmodel"
	"github.com/narvidev/narvi/internal/domain/authz"
	"github.com/narvidev/narvi/internal/platform"
)

// The audit_log names of an added model's writes, resource
// added_model/<id>.
const (
	auditResourceTypeAddedModel       = "added_model"
	auditActionAddedModelCreate       = "added_model.create"
	auditActionAddedModelUpdate       = "added_model.update"
	auditActionAddedModelConfirm      = "added_model.confirm_prices"
	auditActionAddedModelSetDefault   = "added_model.set_default"
	auditActionAddedModelProbe        = "added_model.probe"
	auditActionAddedModelRetire       = "added_model.retire"
	auditActionAddedModelRestore      = "added_model.restore"
	addedModelStatusActive            = "active"
	addedModelStatusInactive          = "inactive"
	addedModelRevisionConflictMessage = "the model changed since you read it: read it again"
)

// AddedModelsDeps is what the routes read and write.
type AddedModelsDeps struct {
	Pool     *pgxpool.Pool
	Store    *postgres.AddedModelStore
	AuditLog *postgres.AuditLogStore
	// Probes is the models' probes: read for Status and lastProbe, queued
	// and superseded by the writes.
	Probes *postgres.AddedModelProbeStore
	// Generated is this binary's generated catalogue
	// (modelcatalog.PiFloor): the floor no added id may shadow and the
	// source of the band.
	Generated addedmodel.Catalogue
	// Pin is the pi version this binary pins (piruntime.Pin): the pin
	// Status answers for, and the one a write queues its probe for.
	Pin string
	// MaxInconclusive is platform.Timeouts.AddedModelProbeMaxInconclusive.
	MaxInconclusive int
}

// ListAddedModels backs GET /api/models/added: 403 unless the caller
// passes authz.ActionViewAnalytics (every signed-in role); 200 with
// restdtos.AddedModelList otherwise, by provider then model id.
func ListAddedModels(deps AddedModelsDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !authorize(w, r, authz.ActionViewAnalytics, authz.Resource{}) {
			return
		}
		rows, err := deps.Store.List(ctx)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: list added models failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		probes, err := deps.Probes.ListCurrent(ctx)
		if err != nil {
			platform.Logger(ctx).Error("httpapi: list added models: read their probes failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		byModel := make(map[pgtype.UUID][]sqlcgen.AddedModelProbe, len(rows))
		for _, p := range probes {
			byModel[p.AddedModelID] = append(byModel[p.AddedModelID], p)
		}
		out := restdtos.AddedModelList{Models: make([]restdtos.AddedModel, 0, len(rows))}
		for _, row := range rows {
			dto, err := addedModelDTO(row, byModel[row.ID], deps)
			if err != nil {
				platform.Logger(ctx).Error("httpapi: list added models: read a row failed", "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
			out.Models = append(out.Models, dto)
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// addedModelRefusal is an answer a write gives instead of writing.
type addedModelRefusal struct {
	status  int
	message string
}

func refuse(status int, message string) *addedModelRefusal {
	return &addedModelRefusal{status: status, message: message}
}

// draftRefusal maps addedmodel.Validate's error onto its answer: 422
// naming the field, 409 for an id the generated catalogue lists.
func draftRefusal(err error) *addedModelRefusal {
	var fe *addedmodel.FieldError
	switch {
	case errors.As(err, &fe):
		return refuse(http.StatusUnprocessableEntity, fe.Error())
	case errors.Is(err, addedmodel.ErrListed):
		return refuse(http.StatusConflict, err.Error())
	default:
		return refuse(http.StatusUnprocessableEntity, err.Error())
	}
}

// addedModelPricesBody is AddedModelPrices as typed: json.Number keeps
// each price's literal, which addedmodel.ParseUSD reads exactly.
type addedModelPricesBody struct {
	Input      *json.Number `json:"input"`
	Output     *json.Number `json:"output"`
	CacheRead  *json.Number `json:"cacheRead"`
	CacheWrite *json.Number `json:"cacheWrite"`
}

// addedModelFields are the fields CreateAddedModelRequest and
// UpdateAddedModelRequest share: every field but the provider and the id.
type addedModelFields struct {
	Name            *string               `json:"name"`
	DeclaredEfforts *[]string             `json:"declaredEfforts"`
	DefaultEffort   *string               `json:"defaultEffort"`
	ContextWindow   *int64                `json:"contextWindow"`
	Prices          *addedModelPricesBody `json:"prices"`
	ProbeRepoURL    *string               `json:"probeRepoUrl"`
}

type createAddedModelBody struct {
	Provider *string `json:"provider"`
	ModelID  *string `json:"modelId"`
	addedModelFields
}

type updateAddedModelBody struct {
	Revision *int64 `json:"revision"`
	addedModelFields
}

type confirmAddedModelPricesBody struct {
	Revision *int64 `json:"revision"`
}

type setAddedModelDefaultBody struct {
	Revision      *int64  `json:"revision"`
	DefaultEffort *string `json:"defaultEffort"`
}

// decodeAddedModelBody decodes a request body into v, refusing a field the
// contract does not name: a field the form does not have never reaches a
// row. It answers 400 and returns false on a malformed body.
func decodeAddedModelBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = platform.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "malformed request body: "+err.Error())
		return false
	}
	return true
}

func required(field string) *addedModelRefusal {
	return refuse(http.StatusUnprocessableEntity, field+": is required")
}

// draftOf builds the domain's draft from f, for provider/modelID: 422
// naming the first required field missing or the first price that is not
// an exact number of micro-dollars.
func draftOf(provider, modelID string, f addedModelFields) (addedmodel.Draft, *addedModelRefusal) {
	d := addedmodel.Draft{Provider: provider, ModelID: modelID}
	if f.Name != nil {
		d.Name = *f.Name
	}
	switch {
	case f.DeclaredEfforts == nil:
		return d, required("declaredEfforts")
	case f.DefaultEffort == nil:
		return d, required("defaultEffort")
	case f.ContextWindow == nil:
		return d, required("contextWindow")
	case f.Prices == nil:
		return d, required("prices")
	case f.ProbeRepoURL == nil:
		return d, required("probeRepoUrl")
	}
	d.DeclaredEfforts, d.DefaultEffort, d.ContextWindow, d.ProbeRepoURL = *f.DeclaredEfforts, *f.DefaultEffort, *f.ContextWindow, *f.ProbeRepoURL
	for _, p := range []struct {
		kind addedmodel.PriceKind
		in   *json.Number
		out  *addedmodel.Micros
	}{
		{addedmodel.PriceInput, f.Prices.Input, &d.Prices.Input},
		{addedmodel.PriceOutput, f.Prices.Output, &d.Prices.Output},
		{addedmodel.PriceCacheRead, f.Prices.CacheRead, &d.Prices.CacheRead},
		{addedmodel.PriceCacheWrite, f.Prices.CacheWrite, &d.Prices.CacheWrite},
	} {
		field := "prices." + string(p.kind)
		if p.in == nil {
			return d, required(field)
		}
		v, err := addedmodel.ParseUSD(p.in.String())
		if err != nil {
			return d, refuse(http.StatusUnprocessableEntity, field+": "+err.Error())
		}
		*p.out = v
	}
	return d, nil
}

// CreateAddedModel backs POST /api/models/added: 403 unless the caller
// passes authz.ActionManageAddedModels (admin only); 400 for a malformed
// body; 422 naming a field the draft breaks; 409 for an id the generated
// catalogue lists or one already added under this provider; otherwise the
// row, at revision 1 and its prices set by the caller, and its
// added_model.create audit row commit together, and 201 answers the model.
func CreateAddedModel(deps AddedModelsDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)
		if !authorize(w, r, authz.ActionManageAddedModels, authz.Resource{}) {
			return
		}
		actor, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}
		var body createAddedModelBody
		if !decodeAddedModelBody(w, r, &body) {
			return
		}
		if body.Provider == nil {
			writeRefusal(w, required("provider"))
			return
		}
		if body.ModelID == nil {
			writeRefusal(w, required("modelId"))
			return
		}
		d, refusal := draftOf(*body.Provider, *body.ModelID, body.addedModelFields)
		if refusal != nil {
			writeRefusal(w, refusal)
			return
		}
		if err := addedmodel.Validate(d, deps.Generated); err != nil {
			writeRefusal(w, draftRefusal(err))
			return
		}

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: add a model: begin tx failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		row, err := deps.Store.WithTx(tx).Insert(ctx, sqlcgen.InsertAddedModelParams{
			Runtime:         addedmodel.Runtime,
			Provider:        d.Provider,
			ModelID:         d.ModelID,
			Name:            nameOrNil(d.Name),
			DeclaredEfforts: d.DeclaredEfforts,
			DefaultEffort:   d.DefaultEffort,
			ContextWindow:   int32(d.ContextWindow),
			PriceInput:      postgres.MicrosNumeric(d.Prices.Input),
			PriceOutput:     postgres.MicrosNumeric(d.Prices.Output),
			PriceCacheRead:  postgres.MicrosNumeric(d.Prices.CacheRead),
			PriceCacheWrite: postgres.MicrosNumeric(d.Prices.CacheWrite),
			ProbeRepoUrl:    d.ProbeRepoURL,
			CreatedBy:       actor,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusConflict, "this model is already added: edit it, or restore it if it is retired")
				return
			}
			logger.Error("httpapi: add a model: insert failed", "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		finishAddedModelWrite(w, r, deps, tx, actor, auditActionAddedModelCreate, row, nil, http.StatusCreated)
	}
}

// writeRefusal answers refusal.
func writeRefusal(w http.ResponseWriter, refusal *addedModelRefusal) {
	writeError(w, refusal.status, refusal.message)
}

// nameOrNil is a display name as added_models stores it: NULL for none.
func nameOrNil(name string) *string {
	if name == "" {
		return nil
	}
	return &name
}

// lockedAddedModelWrite is every write but the create: 403 unless the
// caller passes authz.ActionManageAddedModels; 400 for a malformed id or
// body (when decode is given); 404 for a row that does not exist; then,
// under the row's lock, decide either refuses or returns the row to write
// (nil to write nothing) and the audit detail, and the write and its
// audit row commit together. status is the success answer's.
func lockedAddedModelWrite(
	deps AddedModelsDeps,
	action string,
	status int,
	body any,
	decide func(cur sqlcgen.AddedModel, row addedmodel.Row, actor pgtype.UUID) (*sqlcgen.UpdateAddedModelParams, map[string]any, *addedModelRefusal),
) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		logger := platform.Logger(ctx)
		if !authorize(w, r, authz.ActionManageAddedModels, authz.Resource{}) {
			return
		}
		actor, ok := authenticatedUserID(w, r)
		if !ok {
			return
		}
		var id pgtype.UUID
		if err := id.Scan(chi.URLParam(r, "addedModelID")); err != nil {
			writeError(w, http.StatusBadRequest, "malformed added model id")
			return
		}
		if body != nil && !decodeAddedModelBody(w, r, body) {
			return
		}

		tx, err := deps.Pool.Begin(ctx)
		if err != nil {
			logger.Error("httpapi: added model write: begin tx failed", "action", action, "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()

		store := deps.Store.WithTx(tx)
		cur, err := store.GetForUpdate(ctx, id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				writeError(w, http.StatusNotFound, "no such added model")
				return
			}
			logger.Error("httpapi: added model write: lock failed", "action", action, "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		row, err := domainRow(cur)
		if err != nil {
			logger.Error("httpapi: added model write: read the row failed", "action", action, "error", err)
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		next, detail, refusal := decide(cur, row, actor)
		if refusal != nil {
			writeRefusal(w, refusal)
			return
		}
		written := cur
		if next != nil {
			if written, err = store.Update(ctx, *next); err != nil {
				logger.Error("httpapi: added model write: update failed", "action", action, "error", err)
				writeError(w, http.StatusInternalServerError, "internal error")
				return
			}
		}
		finishAddedModelWrite(w, r, deps, tx, actor, action, written, detail, status)
	}
}

// finishAddedModelWrite settles the model's probes in tx
// (settleAddedModelProbes), records the write's audit row in tx, with the
// model's provider, id, revision and status beside detail, commits, and
// answers the model at status.
func finishAddedModelWrite(w http.ResponseWriter, r *http.Request, deps AddedModelsDeps, tx pgx.Tx, actor pgtype.UUID, action string, written sqlcgen.AddedModel, detail map[string]any, status int) {
	ctx := r.Context()
	logger := platform.Logger(ctx)
	settled, err := settleAddedModelProbes(ctx, deps, tx, actor, action, written)
	if err != nil {
		logger.Error("httpapi: added model write: settle its probes failed", "action", action, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	probes, err := deps.Probes.WithTx(tx).ListAtRevision(ctx, written.ID, written.Revision)
	if err != nil {
		logger.Error("httpapi: added model write: read its probes failed", "action", action, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	dto, err := addedModelDTO(written, probes, deps)
	if err != nil {
		logger.Error("httpapi: added model write: read the written row failed", "action", action, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	full := map[string]any{
		"provider":        dto.Provider,
		"model_id":        dto.ModelId,
		"revision":        dto.Revision,
		"status":          dto.Status,
		"inactive_reason": dto.InactiveReason,
	}
	if action == auditActionAddedModelCreate || action == auditActionAddedModelUpdate {
		for k, v := range addedModelAuditFields(written) {
			full[k] = v
		}
	}
	for k, v := range detail {
		full[k] = v
	}
	if action != auditActionAddedModelRetire {
		full["probe_queued"] = settled.queued != nil
		if settled.queued != nil {
			full["probe_id"] = settled.queued.ID.String()
			full["probe_trigger"] = settled.queued.Trigger
		}
	}
	if len(settled.superseded) > 0 {
		full["probes_superseded"] = settled.superseded
	}
	if err := auditlog.Record(ctx, deps.AuditLog.WithTx(tx), actor, action, auditResourceTypeAddedModel, written.ID.String(), full); err != nil {
		logger.Error("httpapi: added model write: record audit log failed", "action", action, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if err := tx.Commit(ctx); err != nil {
		logger.Error("httpapi: added model write: commit failed", "action", action, "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	logger.Info("httpapi: added model written", "action", action, "added_model_id", written.ID.String(), "revision", written.Revision, "actor_user_id", actor.String())
	writeJSON(w, status, dto)
}

// addedModelAuditFields is what an add or an edit wrote: every field pi
// would read, and the probe repository, prices as exact decimals.
func addedModelAuditFields(m sqlcgen.AddedModel) map[string]any {
	out := map[string]any{
		"name":             m.Name,
		"declared_efforts": m.DeclaredEfforts,
		"default_effort":   m.DefaultEffort,
		"context_window":   m.ContextWindow,
		"probe_repo_url":   m.ProbeRepoUrl,
	}
	prices := map[string]string{}
	for k, n := range map[string]pgtype.Numeric{"input": m.PriceInput, "output": m.PriceOutput, "cache_read": m.PriceCacheRead, "cache_write": m.PriceCacheWrite} {
		if v, err := postgres.NumericMicros(n); err == nil {
			prices[k] = v.String()
		}
	}
	out["prices"] = prices
	return out
}

// requireRevision refuses a write whose revision is missing (422) or is
// not the row's (409), and one on a retired row (409).
func requireRevision(revision *int64, row addedmodel.Row) *addedModelRefusal {
	if revision == nil {
		return required("revision")
	}
	if *revision != int64(row.Revision) {
		return refuse(http.StatusConflict, addedModelRevisionConflictMessage)
	}
	if row.Retired {
		return refuse(http.StatusConflict, addedmodel.ErrRetired.Error())
	}
	return nil
}

// updateParams is cur as UpdateAddedModel writes it, unchanged: each write
// edits what it changes on a copy.
func updateParams(cur sqlcgen.AddedModel) sqlcgen.UpdateAddedModelParams {
	return sqlcgen.UpdateAddedModelParams{
		ID:                     cur.ID,
		Name:                   cur.Name,
		DeclaredEfforts:        cur.DeclaredEfforts,
		DefaultEffort:          cur.DefaultEffort,
		ContextWindow:          cur.ContextWindow,
		PriceInput:             cur.PriceInput,
		PriceOutput:            cur.PriceOutput,
		PriceCacheRead:         cur.PriceCacheRead,
		PriceCacheWrite:        cur.PriceCacheWrite,
		ProbeRepoUrl:           cur.ProbeRepoUrl,
		Revision:               cur.Revision,
		PricesSetBy:            cur.PricesSetBy,
		PriceConfirmedBy:       cur.PriceConfirmedBy,
		PriceConfirmedRevision: cur.PriceConfirmedRevision,
		Retired:                cur.RetiredAt.Valid,
	}
}

// applyRevision writes rev, addedmodel.Revise's outcome for cur by actor,
// onto p: its revision, its prices, their setter (cur's, or actor when
// Revise changed it) and the confirmation it carried, if any.
func applyRevision(p *sqlcgen.UpdateAddedModelParams, rev addedmodel.Row, actor pgtype.UUID, cur sqlcgen.AddedModel) {
	p.Revision = rev.Revision
	p.PriceInput = postgres.MicrosNumeric(rev.Prices.Input)
	p.PriceOutput = postgres.MicrosNumeric(rev.Prices.Output)
	p.PriceCacheRead = postgres.MicrosNumeric(rev.Prices.CacheRead)
	p.PriceCacheWrite = postgres.MicrosNumeric(rev.Prices.CacheWrite)
	p.PricesSetBy = cur.PricesSetBy
	if rev.PricesSetBy != cur.PricesSetBy.String() {
		p.PricesSetBy = actor
	}
	p.PriceConfirmedBy, p.PriceConfirmedRevision = pgtype.UUID{}, nil
	if rev.PriceConfirmedBy != "" {
		r := rev.PriceConfirmedRevision
		p.PriceConfirmedBy, p.PriceConfirmedRevision = cur.PriceConfirmedBy, &r
	}
}

// UpdateAddedModel backs PUT /api/models/added/{addedModelID}: every
// field but the provider and the id, as a new revision.
// lockedAddedModelWrite's refusals; 422 when revision is missing; 409 when
// it is not the row's or the model is retired; then the draft's (422
// naming a field, 409 when the generated catalogue now lists the model).
// A changed price makes the caller the prices' setter and voids the
// confirmation; any other change carries it. 200 answers the model.
func UpdateAddedModel(deps AddedModelsDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body updateAddedModelBody
		lockedAddedModelWrite(deps, auditActionAddedModelUpdate, http.StatusOK, &body,
			func(cur sqlcgen.AddedModel, row addedmodel.Row, actor pgtype.UUID) (*sqlcgen.UpdateAddedModelParams, map[string]any, *addedModelRefusal) {
				if refusal := requireRevision(body.Revision, row); refusal != nil {
					return nil, nil, refusal
				}
				d, refusal := draftOf(cur.Provider, cur.ModelID, body.addedModelFields)
				if refusal != nil {
					return nil, nil, refusal
				}
				if err := addedmodel.Validate(d, deps.Generated); err != nil {
					return nil, nil, draftRefusal(err)
				}
				rev := addedmodel.Revise(row, d.Prices, actor.String())
				p := updateParams(cur)
				applyRevision(&p, rev, actor, cur)
				p.Name, p.DeclaredEfforts, p.DefaultEffort = nameOrNil(d.Name), d.DeclaredEfforts, d.DefaultEffort
				p.ContextWindow, p.ProbeRepoUrl = int32(d.ContextWindow), d.ProbeRepoURL
				return &p, map[string]any{
					"previous_revision":   row.Revision,
					"prices_changed":      d.Prices != row.Prices,
					"confirmation_voided": row.Confirmed() && rev.PriceConfirmedBy == "",
				}, nil
			})(w, r)
	}
}

// ConfirmAddedModelPrices backs POST
// /api/models/added/{addedModelID}/confirm-prices: a second
// administrator confirms the prices of the revision they read.
// lockedAddedModelWrite's refusals; 422 when revision is missing; then
// addedmodel.CanConfirm's, under the row's lock: 409 when the revision
// moved, the model is retired or the prices are already confirmed; 403
// when the caller set these prices (added_models' CHECK backs it); 422
// when every price is in band. 200 answers the model.
func ConfirmAddedModelPrices(deps AddedModelsDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body confirmAddedModelPricesBody
		lockedAddedModelWrite(deps, auditActionAddedModelConfirm, http.StatusOK, &body,
			func(cur sqlcgen.AddedModel, row addedmodel.Row, actor pgtype.UUID) (*sqlcgen.UpdateAddedModelParams, map[string]any, *addedModelRefusal) {
				if body.Revision == nil {
					return nil, nil, required("revision")
				}
				expected := int32(*body.Revision)
				if int64(expected) != *body.Revision {
					return nil, nil, refuse(http.StatusConflict, addedModelRevisionConflictMessage)
				}
				err := addedmodel.CanConfirm(row, expected, actor.String(), deps.Generated)
				switch {
				case errors.Is(err, addedmodel.ErrSameAdministrator):
					return nil, nil, refuse(http.StatusForbidden, err.Error())
				case errors.Is(err, addedmodel.ErrNothingToConfirm):
					return nil, nil, refuse(http.StatusUnprocessableEntity, err.Error())
				case err != nil:
					return nil, nil, refuse(http.StatusConflict, err.Error())
				}
				p := updateParams(cur)
				p.PriceConfirmedBy, p.PriceConfirmedRevision = actor, &expected
				outside := make([]string, 0, 4)
				for _, k := range addedmodel.Band(row.Provider, deps.Generated).Outside(row.Prices) {
					outside = append(outside, string(k))
				}
				return &p, map[string]any{
					"prices_set_by":       cur.PricesSetBy.String(),
					"prices_outside_band": outside,
				}, nil
			})(w, r)
	}
}

// SetAddedModelDefault backs POST
// /api/models/added/{addedModelID}/default: the level a turn runs at when
// it names none, as a new revision. lockedAddedModelWrite's refusals; 422
// when revision or defaultEffort is missing; 409 when revision is not the
// row's or the model is retired; 422 when defaultEffort is not declared.
// The prices are unchanged, so a confirmation carries. 200 answers the
// model.
func SetAddedModelDefault(deps AddedModelsDeps) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body setAddedModelDefaultBody
		lockedAddedModelWrite(deps, auditActionAddedModelSetDefault, http.StatusOK, &body,
			func(cur sqlcgen.AddedModel, row addedmodel.Row, actor pgtype.UUID) (*sqlcgen.UpdateAddedModelParams, map[string]any, *addedModelRefusal) {
				if refusal := requireRevision(body.Revision, row); refusal != nil {
					return nil, nil, refusal
				}
				if body.DefaultEffort == nil {
					return nil, nil, required("defaultEffort")
				}
				d := addedmodel.Draft{
					Provider: cur.Provider, ModelID: cur.ModelID, DeclaredEfforts: cur.DeclaredEfforts,
					DefaultEffort: *body.DefaultEffort, ContextWindow: int64(cur.ContextWindow), Prices: row.Prices, ProbeRepoURL: cur.ProbeRepoUrl,
				}
				if cur.Name != nil {
					d.Name = *cur.Name
				}
				if err := addedmodel.Validate(d, deps.Generated); err != nil {
					return nil, nil, draftRefusal(err)
				}
				p := updateParams(cur)
				applyRevision(&p, addedmodel.Revise(row, row.Prices, actor.String()), actor, cur)
				p.DefaultEffort = d.DefaultEffort
				return &p, map[string]any{
					"previous_revision":       row.Revision,
					"default_effort":          d.DefaultEffort,
					"previous_default_effort": cur.DefaultEffort,
				}, nil
			})(w, r)
	}
}

// ProbeAddedModel backs POST /api/models/added/{addedModelID}/probe, the
// screen's "Probe again" (no body). lockedAddedModelWrite's refusals; 409
// for a model that is retired, superseded by the generated catalogue, or
// awaiting a second administrator's confirmation (never probed
// meanwhile); otherwise a probe is queued at the row's revision for this
// binary's pin, requested by the caller -- none when one is already queued
// or running there, which then answers for it -- its added_model.probe
// audit row commits with it (probe_queued), and 202 answers the model. The
// row is unchanged. A person's probe is never held by the autonomy
// freeze.
func ProbeAddedModel(deps AddedModelsDeps) http.HandlerFunc {
	return lockedAddedModelWrite(deps, auditActionAddedModelProbe, http.StatusAccepted, nil,
		func(_ sqlcgen.AddedModel, row addedmodel.Row, _ pgtype.UUID) (*sqlcgen.UpdateAddedModelParams, map[string]any, *addedModelRefusal) {
			switch _, reason := addedmodel.Status(addedmodel.StatusInput{Row: row, Generated: deps.Generated}); reason {
			case addedmodel.ReasonRetired:
				return nil, nil, refuse(http.StatusConflict, addedmodel.ErrRetired.Error())
			case addedmodel.ReasonSuperseded:
				return nil, nil, refuse(http.StatusConflict, "the generated catalogue now lists this model: it serves as generated, and is never probed")
			case addedmodel.ReasonUnpriced:
				return nil, nil, refuse(http.StatusConflict, "a model with no input or output price is never probed")
			case addedmodel.ReasonAwaitingConfirmation:
				return nil, nil, refuse(http.StatusConflict, "another administrator must confirm these prices before the model is probed")
			}
			return nil, nil, nil
		})
}

// RetireAddedModel backs POST /api/models/added/{addedModelID}/retire (no
// body): lockedAddedModelWrite's refusals; 409 when already retired;
// otherwise the row is kept, retired, at its revision, and 200 answers the
// model. A retired model never serves; turns keep naming its id.
func RetireAddedModel(deps AddedModelsDeps) http.HandlerFunc {
	return lockedAddedModelWrite(deps, auditActionAddedModelRetire, http.StatusOK, nil,
		func(cur sqlcgen.AddedModel, row addedmodel.Row, _ pgtype.UUID) (*sqlcgen.UpdateAddedModelParams, map[string]any, *addedModelRefusal) {
			if row.Retired {
				return nil, nil, refuse(http.StatusConflict, "this model is already retired")
			}
			p := updateParams(cur)
			p.Retired = true
			return &p, nil, nil
		})
}

// RestoreAddedModel backs POST /api/models/added/{addedModelID}/restore
// (no body): lockedAddedModelWrite's refusals; 409 when not retired;
// otherwise the model comes back as a new revision, which needs a probe
// before it serves, and 200 answers it. Its prices are unchanged, so a
// confirmation carries.
func RestoreAddedModel(deps AddedModelsDeps) http.HandlerFunc {
	return lockedAddedModelWrite(deps, auditActionAddedModelRestore, http.StatusOK, nil,
		func(cur sqlcgen.AddedModel, row addedmodel.Row, actor pgtype.UUID) (*sqlcgen.UpdateAddedModelParams, map[string]any, *addedModelRefusal) {
			if !row.Retired {
				return nil, nil, refuse(http.StatusConflict, "this model is not retired")
			}
			p := updateParams(cur)
			applyRevision(&p, addedmodel.Revise(row, row.Prices, actor.String()), actor, cur)
			p.Retired = false
			return &p, map[string]any{"previous_revision": row.Revision}, nil
		})
}

// domainRow is what internal/domain/addedmodel reads of m.
func domainRow(m sqlcgen.AddedModel) (addedmodel.Row, error) { return postgres.AddedModelRow(m) }

// addedModelDTO maps a row onto restdtos.AddedModel: its status at
// deps.Pin from probes -- its current revision's, not superseded, oldest
// first -- its last probe, and the prices outside the band computed from
// deps.Generated.
func addedModelDTO(m sqlcgen.AddedModel, probes []sqlcgen.AddedModelProbe, deps AddedModelsDeps) (restdtos.AddedModel, error) {
	generated := deps.Generated
	row, err := domainRow(m)
	if err != nil {
		return restdtos.AddedModel{}, err
	}
	active, reason := addedmodel.Status(addedModelStatusInput(row, probes, deps))
	dto := restdtos.AddedModel{
		Id:              m.ID.String(),
		Runtime:         m.Runtime,
		Provider:        restdtos.AddedModelProvider(m.Provider),
		ModelId:         m.ModelID,
		Name:            m.Name,
		DeclaredEfforts: make([]restdtos.AddedModelDeclaredEffortsElem, 0, len(m.DeclaredEfforts)),
		DefaultEffort:   restdtos.AddedModelDefaultEffort(m.DefaultEffort),
		ContextWindow:   int(m.ContextWindow),
		Prices: restdtos.AddedModelPrices{
			Input: row.Prices.Input.USD(), Output: row.Prices.Output.USD(),
			CacheRead: row.Prices.CacheRead.USD(), CacheWrite: row.Prices.CacheWrite.USD(),
		},
		ProbeRepoUrl:      m.ProbeRepoUrl,
		Revision:          int(m.Revision),
		Status:            addedModelStatusInactive,
		PricesOutsideBand: make([]restdtos.AddedModelPriceOutsideBand, 0),
		PricesSetByUserId: m.PricesSetBy.String(),
		CreatedByUserId:   m.CreatedBy.String(),
		CreatedAt:         m.CreatedAt.Time,
		UpdatedAt:         m.UpdatedAt.Time,
	}
	if active {
		dto.Status = addedModelStatusActive
	} else {
		r := string(reason)
		dto.InactiveReason = &r
	}
	for _, e := range m.DeclaredEfforts {
		dto.DeclaredEfforts = append(dto.DeclaredEfforts, restdtos.AddedModelDeclaredEffortsElem(e))
	}
	bands := addedmodel.Band(row.Provider, generated)
	for _, k := range bands.Outside(row.Prices) {
		out := restdtos.AddedModelPriceOutsideBand{Kind: restdtos.AddedModelPriceOutsideBandKind(k), Price: row.Prices.Of(k).USD()}
		if kb, ok := bands[k]; ok {
			lo, hi := kb.MinUSD(), kb.MaxUSD()
			out.BandMin, out.BandMax = &lo, &hi
		}
		dto.PricesOutsideBand = append(dto.PricesOutsideBand, out)
	}
	if row.Confirmed() {
		by := row.PriceConfirmedBy
		dto.PriceConfirmedByUserId = &by
	}
	if m.RetiredAt.Valid {
		at := m.RetiredAt.Time
		dto.RetiredAt = &at
	}
	if len(probes) > 0 {
		last, err := addedModelProbeDTO(probes[len(probes)-1])
		if err != nil {
			return restdtos.AddedModel{}, err
		}
		dto.LastProbe = &last
	}
	return dto, nil
}

// addedModelStatusInput is what Status reads of row at deps.Pin, probes
// being its current revision's, not superseded, oldest first.
func addedModelStatusInput(row addedmodel.Row, probes []sqlcgen.AddedModelProbe, deps AddedModelsDeps) addedmodel.StatusInput {
	in := addedmodel.StatusInput{Row: row, Generated: deps.Generated, Pin: deps.Pin, MaxInconclusive: deps.MaxInconclusive}
	for _, p := range probes {
		in.Probes = append(in.Probes, postgres.ProbeOf(p))
	}
	return in
}

// addedModelProbeDTO maps a probe onto restdtos.AddedModelProbe.
func addedModelProbeDTO(p sqlcgen.AddedModelProbe) (restdtos.AddedModelProbe, error) {
	out := restdtos.AddedModelProbe{
		Status:         restdtos.AddedModelProbeStatus(p.Status),
		Trigger:        restdtos.AddedModelProbeTrigger(p.Trigger),
		Revision:       int(p.Revision),
		Reason:         p.Reason,
		RuntimeName:    p.RuntimeName,
		RuntimeVersion: p.RuntimeVersion,
		KeptEfforts:    p.KeptEfforts,
		QueuedAt:       p.CreatedAt.Time,
	}
	if len(p.RemovedEfforts) > 0 {
		removed := map[string]string{}
		if err := json.Unmarshal(p.RemovedEfforts, &removed); err != nil {
			return restdtos.AddedModelProbe{}, err
		}
		out.RemovedEfforts = removed
	}
	if p.SessionID.Valid {
		id := p.SessionID.String()
		out.SessionId = &id
	}
	if p.FinishedAt.Valid {
		at := p.FinishedAt.Time
		out.FinishedAt = &at
	}
	return out, nil
}

// settledProbes is what settleAddedModelProbes did: the probe it queued,
// nil for none, and the ids of the open probes it superseded.
type settledProbes struct {
	queued     *sqlcgen.AddedModelProbe
	superseded []string
}

// settleAddedModelProbes brings written's probes in line with the write
// action just made of it, in tx, under the row's lock the write holds:
// every queued or running probe of an older revision -- all of them when
// the model is retired -- is superseded (the probe machine's supersede
// edge); then a probe is queued at the row's revision for deps.Pin when
// the write needs one and the model may be probed -- not retired, not
// listed by the generated catalogue, priced, its prices in band or
// confirmed -- requested by actor, caused by "Probe again" (requested) or
// by the revision (added or edited) for every other write. A retire
// queues none. The probe's credentials are never actor's: its session has
// no creator.
// A probe already queued or running at the revision and pin stands, and
// none is queued beside it.
func settleAddedModelProbes(ctx context.Context, deps AddedModelsDeps, tx pgx.Tx, actor pgtype.UUID, action string, written sqlcgen.AddedModel) (settledProbes, error) {
	var out settledProbes
	store := deps.Probes.WithTx(tx)
	open, err := store.ListOpenForUpdate(ctx, written.ID)
	if err != nil {
		return out, fmt.Errorf("lock the open probes: %w", err)
	}
	for _, p := range open {
		if !written.RetiredAt.Valid && p.Revision == written.Revision {
			continue
		}
		from := addedmodel.ProbeState(p.Status)
		to, err := addedmodel.ProbeTransition(from, addedmodel.ProbeSupersede)
		if err != nil {
			return out, err
		}
		if _, err := store.Finish(ctx, sqlcgen.FinishAddedModelProbeParams{ID: p.ID, FromStatus: string(from), Status: string(to), Reason: p.Reason}); err != nil {
			return out, fmt.Errorf("supersede probe %s: %w", p.ID.String(), err)
		}
		out.superseded = append(out.superseded, p.ID.String())
	}
	if action == auditActionAddedModelRetire {
		return out, nil
	}
	row, err := domainRow(written)
	if err != nil {
		return out, err
	}
	if _, reason := addedmodel.Status(addedmodel.StatusInput{Row: row, Generated: deps.Generated}); reason != addedmodel.ReasonProbePending {
		return out, nil
	}
	cause := addedmodel.CauseForRevision(written.Revision)
	if action == auditActionAddedModelProbe {
		cause = addedmodel.CauseRequested
	}
	queued, ok, err := store.Queue(ctx, sqlcgen.InsertAddedModelProbeParams{
		AddedModelID: written.ID, Revision: written.Revision, QueuedForVersion: deps.Pin,
		Trigger: string(cause), RequestedBy: actor,
	})
	if err != nil {
		return out, fmt.Errorf("queue a probe: %w", err)
	}
	if ok {
		out.queued = &queued
	}
	return out, nil
}
